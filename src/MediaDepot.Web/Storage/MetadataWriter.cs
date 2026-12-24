using System.Text;
using System.Text.Encodings.Web;
using System.Text.Json;
using System.Text.Json.Nodes;
using System.Xml;
using System.Xml.Linq;
using MediaDepot.Web.Providers;

namespace MediaDepot.Web.Storage;

/// <summary>Writes source.json, attribution.txt and (for films) movie.nfo beside a download.</summary>
public sealed class MetadataWriter(MediaStorage storage)
{
    private const string GENERATOR = "Media Depot";
    private static readonly JsonSerializerOptions JSON = new() { WriteIndented = true, Encoder = JavaScriptEncoder.UnsafeRelaxedJsonEscaping };
    private readonly SemaphoreSlim _gate = new(1, 1);

    public async Task WriteAsync(MediaItem item, MediaFile file, string relativePath, CancellationToken cancellationToken)
    {
        string folder = Path.GetDirectoryName(relativePath)!;
        await _gate.WaitAsync(cancellationToken);
        try
        {
            await WriteSourceAsync(item, file, folder, Path.GetFileName(relativePath), cancellationToken);
            await WriteIfMissingAsync($"{folder}/attribution.txt", Attribution(item), cancellationToken);
            if (item.Kind == MediaKind.Video && storage.FindExisting($"{folder}/movie.nfo") is null)
            {
                await ReplaceAsync($"{folder}/movie.nfo", MovieNfo(item, file), cancellationToken);
            }
        }
        finally
        {
            _gate.Release();
        }
    }

    internal static string MovieNfo(MediaItem item, MediaFile file)
    {
        XElement movie = new("movie", new XElement("title", Clean(LibraryLayout.MovieTitle(item, file))));
        Add("plot", item.Description);
        Add("year", item.Year?.ToString());
        foreach (string subject in item.Subjects)
        {
            Add("genre", subject);
        }

        Add("director", item.Director);
        return new XDeclaration("1.0", "utf-8", "yes") + "\n" + movie + "\n";

        void Add(string name, string? value)
        {
            if (!string.IsNullOrWhiteSpace(value))
            {
                movie.Add(new XElement(name, Clean(value)));
            }
        }

        // XML 1.0 cannot represent most control characters, even escaped.
        static string Clean(string value) => string.Concat(value.EnumerateRunes().Where(r => r.Value > 0xFFFF || XmlConvert.IsXmlChar((char)r.Value)));
    }

    private static string Attribution(MediaItem item)
    {
        StringBuilder text = new();
        text.AppendLine($"Title: {item.Title}");
        text.AppendLine($"Creator: {item.Creator ?? "Not stated by the source"}");
        text.AppendLine($"Source: {item.SourceUrl}");
        text.AppendLine($"License label: {item.Rights.Label}");
        text.AppendLine($"License: {item.Rights.LicenseUrl}");
        if (item.Rights.Statement is not null)
        {
            text.AppendLine($"Rights statement: {item.Rights.Statement}");
        }

        text.AppendLine();
        text.AppendLine($"Saved by {GENERATOR}. Rights information was supplied with the item and is not guaranteed to be accurate.");
        return text.ToString();
    }

    private async Task WriteSourceAsync(MediaItem item, MediaFile file, string folder, string savedAs, CancellationToken cancellationToken)
    {
        string path = $"{folder}/source.json";
        JsonArray files = [];
        if (storage.FindExisting(path) is { } existing)
        {
            JsonObject? old = null;
            try
            {
                old = JsonNode.Parse(await File.ReadAllTextAsync(existing, cancellationToken)) as JsonObject;
            }
            catch (JsonException)
            {
                // Not ours, or damaged. Handled below by leaving it alone.
            }

            if ((string?)old?["generator"] != GENERATOR)
            {
                return;
            }

            foreach (JsonNode? entry in old["files"] as JsonArray ?? [])
            {
                if (entry is not null && (string?)entry["fileId"] != file.FileId)
                {
                    files.Add(entry.DeepClone());
                }
            }
        }

        files.Add(new JsonObject
        {
            ["fileId"] = file.FileId,
            ["savedAs"] = savedAs,
            ["title"] = file.Title,
            ["format"] = file.FormatLabel,
            ["size"] = file.Size,
            ["sha1"] = file.Sha1,
            ["downloadUrl"] = file.DownloadUri.AbsoluteUri,
            ["savedUtc"] = DateTime.UtcNow,
        });

        JsonObject source = new()
        {
            ["generator"] = GENERATOR,
            ["provider"] = item.ProviderId,
            ["itemId"] = item.ItemId,
            ["sourceUrl"] = item.SourceUrl,
            ["title"] = item.Title,
            ["creator"] = item.Creator,
            ["director"] = item.Director,
            ["year"] = item.Year,
            ["description"] = item.Description,
            ["subjects"] = new JsonArray(item.Subjects.Select(s => (JsonNode?)s).ToArray()),
            ["rights"] = new JsonObject
            {
                ["label"] = item.Rights.Label,
                ["licenseUrl"] = item.Rights.LicenseUrl,
                ["statement"] = item.Rights.Statement,
                ["caution"] = item.Rights.Caution,
            },
            ["files"] = files,
        };
        await ReplaceAsync(path, source.ToJsonString(JSON), cancellationToken);
    }

    private async Task WriteIfMissingAsync(string path, string text, CancellationToken cancellationToken)
    {
        if (storage.FindExisting(path) is null)
        {
            await ReplaceAsync(path, text, cancellationToken);
        }
    }

    private async Task ReplaceAsync(string relativePath, string text, CancellationToken cancellationToken)
    {
        string target = storage.Resolve(relativePath);
        string temporary = storage.PartialPath(Guid.NewGuid());
        await File.WriteAllTextAsync(temporary, text, cancellationToken);
        File.Move(temporary, target, overwrite: true);
    }
}
