using System.Security.Cryptography;
using System.Text;
using MediaDepot.Web.Providers;

namespace MediaDepot.Web.Storage;

/// <summary>Decides folder and file names that Jellyfin understands.</summary>
public static class LibraryLayout
{
    private const int TITLE_BYTES = 90;

    public static string PathFor(MediaItem item, MediaFile file)
    {
        string id = SafeName(item.ItemId, 60);
        if (item.Kind == MediaKind.Audio)
        {
            string track = file.Track is > 0 ? $"{file.Track:00} - " : "";
            string title = StripTrackPrefix(file.Title, file.Track);
            return $"Audio/{SafeName(item.Title, TITLE_BYTES)} [{id}]/{track}{SafeName(title, TITLE_BYTES)}{file.Extension}";
        }

        // Unrelated films in one source item each get their own Jellyfin movie folder.
        string name = SafeName(MovieTitle(item, file), TITLE_BYTES);
        if (item.Year is not null)
        {
            name += $" ({item.Year})";
        }

        string suffix = HasSeveralFilms(item) ? $"{id}-{ShortHash(file.GroupId)}" : id;
        return $"Movies/{name} [{suffix}]/{name}{file.Extension}";
    }

    /// <summary>A different name for a file whose first choice is taken.</summary>
    public static string Alternative(string path, string fileId)
    {
        string extension = Path.GetExtension(path);
        return $"{path[..^extension.Length]} - {ShortHash(fileId)}{extension}";
    }

    public static string MovieTitle(MediaItem item, MediaFile file) => HasSeveralFilms(item) ? file.Title : item.Title;

    private static bool HasSeveralFilms(MediaItem item) => item.Files.Select(f => f.GroupId).Distinct().Skip(1).Any();

    private static string StripTrackPrefix(string title, int? track)
    {
        // Chapter titles often already begin with their number ("01 - A Scandal in Bohemia").
        string digits = new(title.TakeWhile(char.IsAsciiDigit).ToArray());
        string rest = title[digits.Length..].TrimStart(' ', '-', '.', '_', ':');
        return track is not null && int.TryParse(digits, out int number) && number == track && rest.Length > 0 ? rest : title;
    }

    private static string SafeName(string text, int maxBytes) => MediaStorage.SafeName(text, "Untitled", maxBytes);

    private static string ShortHash(string text) => Convert.ToHexStringLower(SHA256.HashData(Encoding.UTF8.GetBytes(text)))[..8];
}
