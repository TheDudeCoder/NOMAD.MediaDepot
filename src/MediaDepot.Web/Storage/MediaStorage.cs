using System.Globalization;
using System.Text;

namespace MediaDepot.Web.Storage;

/// <summary>The media destination is missing, wrong, unwritable or too full. Downloads pause on this.</summary>
public sealed class StorageUnavailableException(string message) : Exception(message);

/// <summary>Guards every access to the media drive.</summary>
public sealed class MediaStorage(AppOptions options)
{
    public const string MARKER_FILE = ".media-depot-destination";
    private const string PARTIAL_FOLDER = ".media-depot-partial";
    private const int MAX_NAME_BYTES = 180;

    private static readonly HashSet<string> RESERVED_NAMES = new(StringComparer.OrdinalIgnoreCase)
    {
        "CON", "PRN", "AUX", "NUL",
        "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
        "LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9",
    };

    /// <summary>Free space as reported by the destination volume. Replaceable in tests.</summary>
    public Func<string, long> FreeSpace { get; set; } = root => new DriveInfo(root).AvailableFreeSpace;

    /// <summary>Explains why the destination cannot be used, or returns null when it is ready.</summary>
    public string? GetProblem()
    {
        if (string.IsNullOrEmpty(options.DestinationId))
        {
            return "MEDIA_DEPOT_DESTINATION_ID is not set, so the media drive cannot be recognized.";
        }

        try
        {
            FileInfo marker = new(Path.Combine(options.MediaRoot, MARKER_FILE));
            if (!marker.Exists)
            {
                return $"The marker file {MARKER_FILE} was not found. The media drive may be disconnected.";
            }

            if (marker.LinkTarget is not null || marker.Length > 1024 || File.ReadAllText(marker.FullName).Trim() != options.DestinationId)
            {
                return $"The marker file {MARKER_FILE} does not match MEDIA_DEPOT_DESTINATION_ID. This may be the wrong drive.";
            }

            string probe = Path.Combine(EnsureFolder(PARTIAL_FOLDER), $"probe-{Guid.NewGuid():N}");
            using (new FileStream(probe, FileMode.CreateNew, FileAccess.Write, FileShare.None, 1, FileOptions.DeleteOnClose))
            {
            }

            return null;
        }
        catch (Exception ex) when (ex is IOException or UnauthorizedAccessException)
        {
            return "The media folder is not readable and writable by Media Depot. Check its ownership and permissions.";
        }
    }

    public void EnsureReady(long minimumFreeBytes)
    {
        string? problem = GetProblem();
        if (problem is not null)
        {
            throw new StorageUnavailableException(problem);
        }

        if (GetFreeBytes() < minimumFreeBytes)
        {
            throw new StorageUnavailableException("Not enough free space on the media drive, after the reserve set in Settings.");
        }
    }

    public long GetFreeBytes()
    {
        try
        {
            return FreeSpace(options.MediaRoot);
        }
        catch (Exception ex) when (ex is IOException or UnauthorizedAccessException or ArgumentException)
        {
            throw new StorageUnavailableException("The free space on the media drive could not be read.");
        }
    }

    public string PartialPath(Guid jobId) => Path.Combine(EnsureFolder(PARTIAL_FOLDER), $"{jobId:N}.part");

    /// <summary>Maps an app-generated relative path to an absolute one, refusing escapes and links.</summary>
    public string Resolve(string relativePath)
    {
        string root = Path.GetFullPath(options.MediaRoot);
        string full = Path.GetFullPath(Path.Combine(root, relativePath));
        if (!full.StartsWith(Path.TrimEndingDirectorySeparator(root) + Path.DirectorySeparatorChar, StringComparison.Ordinal))
        {
            throw new InvalidOperationException("Refused a path outside the media folder.");
        }

        string current = root;
        foreach (string part in Path.GetRelativePath(root, full).Split(Path.DirectorySeparatorChar))
        {
            current = Path.Combine(current, part);
            FileSystemInfo info = Directory.Exists(current) ? new DirectoryInfo(current) : new FileInfo(current);
            if (info.LinkTarget is not null || (info.Exists && info.Attributes.HasFlag(FileAttributes.ReparsePoint)))
            {
                throw new StorageUnavailableException($"Refused to follow a link inside the media folder ({part}).");
            }
        }

        return full;
    }

    public string EnsureFolder(string relativePath)
    {
        string path = Resolve(relativePath);
        Directory.CreateDirectory(path);
        return path;
    }

    /// <summary>Moves a finished partial file into place on the same volume. Never overwrites.</summary>
    public void Publish(string partialPath, string relativePath)
    {
        EnsureReady(0);
        string target = Resolve(relativePath);
        EnsureFolder(Path.GetDirectoryName(relativePath)!);
        if (FindExisting(relativePath) is not null)
        {
            throw new IOException("A file with this name already exists.");
        }

        File.Move(partialPath, target, overwrite: false);
    }

    /// <summary>Finds a file by name, ignoring case because many external drives do.</summary>
    public string? FindExisting(string relativePath)
    {
        string target = Resolve(relativePath);
        string folder = Path.GetDirectoryName(target)!;
        return Directory.Exists(folder)
            ? Directory.EnumerateFileSystemEntries(folder).FirstOrDefault(e =>
                Path.GetFileName(e).Equals(Path.GetFileName(target), StringComparison.OrdinalIgnoreCase))
            : null;
    }

    /// <summary>Turns untrusted text into one path segment that is valid on Linux, NTFS and exFAT.</summary>
    public static string SafeName(string text, string fallback, int maxBytes = MAX_NAME_BYTES)
    {
        StringBuilder name = new();
        int bytes = 0;
        foreach (Rune rune in text.Normalize(NormalizationForm.FormC).EnumerateRunes())
        {
            bool unsafeRune = Rune.GetUnicodeCategory(rune) is UnicodeCategory.Control or UnicodeCategory.Format
                or UnicodeCategory.LineSeparator or UnicodeCategory.ParagraphSeparator or UnicodeCategory.PrivateUse
                || "<>:\"/\\|?*".Contains(rune.ToString(), StringComparison.Ordinal);
            Rune next = unsafeRune ? new Rune(' ') : rune;
            if (Rune.IsWhiteSpace(next) && (name.Length == 0 || name[^1] == ' '))
            {
                continue;
            }

            bytes += next.Utf8SequenceLength;
            if (bytes > maxBytes)
            {
                break;
            }

            name.Append(next.ToString());
        }

        string result = name.ToString().Trim(' ', '.');
        if (result.Length == 0)
        {
            return fallback;
        }

        return RESERVED_NAMES.Contains(result.Split('.')[0].TrimEnd()) ? "_" + result : result;
    }
}
