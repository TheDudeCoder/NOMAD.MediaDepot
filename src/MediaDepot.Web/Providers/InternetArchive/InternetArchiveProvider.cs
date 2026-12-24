using System.Globalization;
using System.Net;
using System.Text.Json;
using System.Text.RegularExpressions;

namespace MediaDepot.Web.Providers.InternetArchive;

/// <summary>archive.org adapter: advancedsearch.php for discovery, /metadata/{id} for rights and files.</summary>
public sealed partial class InternetArchiveProvider(ProviderHttpClient http) : IContentProvider
{
    // advancedsearch.php refuses to page past 10,000 results.
    private const int MAX_RESULT_WINDOW = 10_000;
    private const int MAX_FILES = 5_000;

    private static readonly Uri BASE = new("https://archive.org/");
    private static readonly string[] VIDEO_EXTENSIONS = [".mp4", ".m4v", ".webm"];
    private static readonly string[] AUDIO_EXTENSIONS = [".mp3", ".ogg", ".opus", ".m4a", ".flac", ".wav"];

    private static readonly HashSet<string> RESTRICTED_COLLECTIONS = new(StringComparer.OrdinalIgnoreCase)
    {
        "stream_only", "inlibrary", "printdisabled", "loggedin", "nodownload",
    };

    // Music needs both composition and recording cleared, which the Archive's single license field cannot show.
    private static readonly HashSet<string> MUSIC_COLLECTIONS = new(StringComparer.OrdinalIgnoreCase)
    {
        "audio_music", "etree", "netlabels", "78rpm", "georgeblood", "opensource_music", "music_videos", "album_recordings", "cylindertransfer",
    };

    [GeneratedRegex(@"\b(music|songs?|albums?|soundtracks?|concerts?|symphony|singles|jazz|hip[- ]?hop|rock and roll|opera)\b", RegexOptions.IgnoreCase)]
    private static partial Regex MusicSubject();

    [GeneratedRegex(@"^[A-Za-z0-9][A-Za-z0-9._-]{0,199}$")]
    private static partial Regex ValidIdentifier();

    [GeneratedRegex("<[^>]*>")]
    private static partial Regex HtmlTag();

    [GeneratedRegex(@"<\s*(br|/p|/div|/li)\b[^>]*>", RegexOptions.IgnoreCase)]
    private static partial Regex HtmlBreak();

    [GeneratedRegex(@"\b(1[89]\d\d|20\d\d)\b")]
    private static partial Regex FourDigitYear();

    [GeneratedRegex(@"[^\p{L}\p{N}'’-]+")]
    private static partial Regex NonWord();

    public string Id => "internet-archive";

    public string DisplayName => "Internet Archive";

    public IReadOnlyList<string> AllowedDomains { get; } = ["archive.org"];

    public ProviderCapabilities Capabilities { get; } = new(
        Genre: true, Year: true, Rating: true, ReviewCount: true,
        RatingDescription: "Average of archive.org visitor reviews, 0 to 5 stars. Most items have no reviews.",
        YearDescription: "Supplied by the uploader. It may be the upload year rather than the release year, and is often missing.");

    public async Task<SearchPage> SearchAsync(SearchCriteria criteria, CancellationToken cancellationToken)
    {
        int page = int.TryParse(criteria.Cursor, NumberStyles.None, CultureInfo.InvariantCulture, out int parsed) && parsed > 0 ? parsed : 1;
        if ((long)page * criteria.PageSize > MAX_RESULT_WINDOW)
        {
            return new([], null, null);
        }

        using JsonDocument json = Parse(await http.GetMetadataAsync(BuildSearchUri(criteria, page), AllowedDomains, cancellationToken));
        if (json.RootElement.ValueKind != JsonValueKind.Object
            || !json.RootElement.TryGetProperty("response", out JsonElement response)
            || !response.TryGetProperty("docs", out JsonElement docs) || docs.ValueKind != JsonValueKind.Array)
        {
            throw new ProviderRefusedException("The Internet Archive sent a response that could not be understood.");
        }

        long total = response.TryGetProperty("numFound", out JsonElement found) && found.TryGetInt64(out long n) ? n : 0;
        List<MediaItem> items = docs.EnumerateArray().Select(MapItem).OfType<MediaItem>().ToList();
        bool hasMore = (long)page * criteria.PageSize < Math.Min(total, MAX_RESULT_WINDOW - criteria.PageSize + 1);
        return new(items, hasMore ? (page + 1).ToString(CultureInfo.InvariantCulture) : null, total);
    }

    public async Task<MediaItem?> GetDetailsAsync(string itemId, CancellationToken cancellationToken)
    {
        if (!ValidIdentifier().IsMatch(itemId))
        {
            return null;
        }

        using JsonDocument json = Parse(await http.GetMetadataAsync(new Uri(BASE, $"metadata/{itemId}"), AllowedDomains, cancellationToken));
        JsonElement root = json.RootElement;
        if (root.ValueKind != JsonValueKind.Object || !root.TryGetProperty("metadata", out JsonElement metadata)
            || MapItem(metadata) is not { } item || item.ItemId != itemId)
        {
            return null;
        }

        if (IsTrue(root, "is_dark") || IsTrue(root, "nodownload"))
        {
            return item with { Rights = Block("Access restricted", "The Internet Archive does not offer this item for download.", item.Rights) };
        }

        return item with { Files = item.Rights.IsEligible ? MapFiles(root, item) : [] };
    }

    internal static Uri BuildSearchUri(SearchCriteria c, int page)
    {
        List<string> clauses =
        [
            c.Kind switch
            {
                MediaKind.Video => "mediatype:(movies)",
                MediaKind.Audio => "mediatype:(audio)",
                _ => "mediatype:(movies OR audio)",
            },
        ];

        AddTerms(clauses, "", c.Keywords);
        AddTerms(clauses, "subject:", c.Genre);
        if (c.YearFrom is not null || c.YearTo is not null)
        {
            clauses.Add(string.Create(CultureInfo.InvariantCulture, $"year:[{c.YearFrom ?? 1000} TO {c.YearTo ?? 9999}]"));
        }

        AddMinimum(clauses, "avg_rating", c.MinRating?.ToString("0.##", CultureInfo.InvariantCulture), c.IncludeUnrated);
        AddMinimum(clauses, "num_reviews", c.MinReviews?.ToString(CultureInfo.InvariantCulture), c.IncludeUnrated);
        clauses.Add("NOT access-restricted-item:true");
        if (c.DownloadableOnly)
        {
            // A coarse server-side prefilter. LicensePolicy still makes the real decision on every item.
            clauses.Add(@"licenseurl:(*publicdomain* OR *licenses\/by\/* OR *licenses\/by-sa\/*)");
        }

        List<string> sorts = c.Sort switch
        {
            SortOrder.Rating => ["avg_rating desc", "num_reviews desc"],
            SortOrder.Newest => ["year desc"],
            SortOrder.Oldest => ["year asc"],
            SortOrder.Popularity => ["downloads desc"],
            _ => [],
        };
        if (sorts.Count > 0)
        {
            sorts.Add("identifier asc");
        }

        string[] fields =
        [
            "identifier", "title", "description", "year", "date", "creator", "mediatype", "licenseurl", "rights",
            "possible-copyright-status", "avg_rating", "num_reviews", "subject", "collection", "access-restricted-item",
        ];
        string query = $"q={Uri.EscapeDataString(string.Join(" AND ", clauses))}"
            + string.Concat(fields.Select(f => $"&fl[]={f}"))
            + string.Concat(sorts.Select(s => $"&sort[]={Uri.EscapeDataString(s)}"))
            + $"&rows={c.PageSize}&page={page}&output=json";
        return new Uri(BASE, "advancedsearch.php?" + query);
    }

    private static void AddTerms(List<string> clauses, string field, string? text)
    {
        // Every term is reduced to word characters and quoted, so user input can never act as query syntax.
        string[] terms = NonWord().Split(text ?? "").Select(t => t.Trim('-', '\'', '’')).Where(t => t.Length > 0).Take(20).ToArray();
        if (terms.Length > 0)
        {
            clauses.Add($"{field}({string.Join(" AND ", terms.Select(t => $"\"{t}\""))})");
        }
    }

    private static void AddMinimum(List<string> clauses, string field, string? minimum, bool includeMissing)
    {
        if (minimum is not null)
        {
            string range = $"{field}:[{minimum} TO *]";
            clauses.Add(includeMissing ? $"({range} OR (*:* AND NOT {field}:[* TO *]))" : range);
        }
    }

    private MediaItem? MapItem(JsonElement e)
    {
        string? id = First(e, "identifier");
        string? mediaType = First(e, "mediatype");
        if (id is null || !ValidIdentifier().IsMatch(id) || mediaType is not ("movies" or "audio"))
        {
            return null;
        }

        MediaKind kind = mediaType == "movies" ? MediaKind.Video : MediaKind.Audio;
        IReadOnlyList<string> subjects = All(e, "subject").SelectMany(s => s.Split(';', StringSplitOptions.TrimEntries | StringSplitOptions.RemoveEmptyEntries))
            .Distinct(StringComparer.OrdinalIgnoreCase).Take(20).ToList();
        int? year = ParseYear(First(e, "year")) ?? ParseYear(First(e, "date"));
        IReadOnlyList<string> statements = [.. All(e, "rights"), .. All(e, "possible-copyright-status")];
        RightsAssessment rights = LicensePolicy.Assess(All(e, "licenseurl"), statements.Select(PlainText).ToList(), year);

        IReadOnlyList<string> collections = All(e, "collection");
        if (IsTrue(e, "access-restricted-item") || collections.Any(RESTRICTED_COLLECTIONS.Contains))
        {
            rights = Block("Access restricted", "The Internet Archive restricts access to this item.", rights);
        }
        else if (rights.IsEligible && (collections.Any(MUSIC_COLLECTIONS.Contains) || (kind == MediaKind.Audio && subjects.Any(s => MusicSubject().IsMatch(s)))))
        {
            rights = Block("Music not supported", "Music needs clear rights for both the composition and the recording, which cannot be confirmed here.", rights);
        }

        return new MediaItem
        {
            ProviderId = Id,
            ItemId = id,
            Title = Truncate(PlainText(First(e, "title") ?? id), 300),
            Kind = kind,
            Description = All(e, "description") is { Count: > 0 } d ? Truncate(PlainText(string.Join("\n", d)), 5000) : null,
            Year = year,
            Creator = All(e, "creator") is { Count: > 0 } c ? Truncate(PlainText(string.Join("; ", c)), 300) : null,
            Director = All(e, "director") is { Count: > 0 } r ? Truncate(PlainText(string.Join("; ", r)), 300) : null,
            Subjects = subjects,
            SourceUrl = $"https://archive.org/details/{id}",
            ThumbnailUrl = $"https://archive.org/services/img/{id}",
            Rating = double.TryParse(First(e, "avg_rating"), NumberStyles.Float, CultureInfo.InvariantCulture, out double rating) ? rating : null,
            ReviewCount = int.TryParse(First(e, "num_reviews"), NumberStyles.None, CultureInfo.InvariantCulture, out int reviews) ? reviews : null,
            Rights = rights,
        };
    }

    private static List<MediaFile> MapFiles(JsonElement root, MediaItem item)
    {
        if (!root.TryGetProperty("files", out JsonElement files) || files.ValueKind != JsonValueKind.Array)
        {
            return [];
        }

        Dictionary<string, string> originals = [];
        foreach (JsonElement f in files.EnumerateArray())
        {
            if (First(f, "name") is { } name && First(f, "original") is { } original)
            {
                originals[name] = original;
            }
        }

        string[] extensions = item.Kind == MediaKind.Video ? VIDEO_EXTENSIONS : AUDIO_EXTENSIONS;
        List<MediaFile> result = [];
        foreach (JsonElement f in files.EnumerateArray().Take(MAX_FILES))
        {
            string? name = First(f, "name");
            string extension = Path.GetExtension(name ?? "").ToLowerInvariant();
            if (name is null || !extensions.Contains(extension) || IsTrue(f, "private") || First(f, "source") == "metadata"
                || name.Split('/').Any(s => s is "" or "." or ".."))
            {
                continue;
            }

            // A file may carry its own rights. If it does, those must pass on their own.
            IReadOnlyList<string> fileLicenses = All(f, "licenseurl");
            IReadOnlyList<string> fileStatements = All(f, "rights");
            if ((fileLicenses.Count > 0 || fileStatements.Count > 0)
                && !LicensePolicy.Assess(fileLicenses.Count > 0 ? fileLicenses : [item.Rights.LicenseUrl!], fileStatements, item.Year).IsEligible)
            {
                continue;
            }

            string group = name;
            for (int depth = 0; depth < 5 && originals.TryGetValue(group, out string? parent) && parent != group; depth++)
            {
                group = parent;
            }

            string escaped = string.Join('/', name.Split('/').Select(Uri.EscapeDataString));
            result.Add(new MediaFile
            {
                FileId = name,
                GroupId = group,
                Title = Truncate(PlainText(First(f, "title") ?? Path.GetFileNameWithoutExtension(group)), 200),
                Extension = extension,
                FormatLabel = First(f, "format"),
                Size = long.TryParse(First(f, "size"), NumberStyles.None, CultureInfo.InvariantCulture, out long size) ? size : null,
                Sha1 = First(f, "sha1") is { Length: 40 } sha1 ? sha1.ToLowerInvariant() : null,
                DurationSeconds = ParseDuration(First(f, "length")),
                Height = int.TryParse(First(f, "height"), NumberStyles.None, CultureInfo.InvariantCulture, out int height) && height > 0 ? height : null,
                Track = int.TryParse(First(f, "track")?.Split('/')[0], NumberStyles.None, CultureInfo.InvariantCulture, out int track) ? track : null,
                DownloadUri = new Uri(BASE, $"download/{item.ItemId}/{escaped}"),
            });
        }

        return result;
    }

    private static RightsAssessment Block(string label, string reason, RightsAssessment original) =>
        new(false, label, reason, original.LicenseUrl, original.Statement);

    private static double? ParseDuration(string? text)
    {
        // Either seconds ("1837.39") or a clock value ("27:50", "1:02:03").
        double total = 0;
        foreach (string part in (text ?? "").Split(':'))
        {
            if (!double.TryParse(part, NumberStyles.AllowDecimalPoint, CultureInfo.InvariantCulture, out double value))
            {
                return null;
            }

            total = total * 60 + value;
        }

        return total;
    }

    private static int? ParseYear(string? text) =>
        text is not null && FourDigitYear().Match(text) is { Success: true } m ? int.Parse(m.Value, CultureInfo.InvariantCulture) : null;

    private static string PlainText(string html) =>
        WebUtility.HtmlDecode(HtmlTag().Replace(HtmlBreak().Replace(html, "\n"), "")).Trim();

    private static string Truncate(string text, int length) => text.Length <= length ? text : text[..(length - 1)] + "…";

    private static JsonDocument Parse(byte[] body)
    {
        try
        {
            return JsonDocument.Parse(body);
        }
        catch (JsonException)
        {
            throw new ProviderRefusedException("The Internet Archive sent a response that could not be understood.");
        }
    }

    private static bool IsTrue(JsonElement e, string name) => First(e, name) is "true" or "True" or "1";

    private static string? First(JsonElement e, string name) => All(e, name).FirstOrDefault();

    // Archive metadata fields may be absent, a scalar, or an array of scalars.
    private static IReadOnlyList<string> All(JsonElement e, string name)
    {
        if (e.ValueKind != JsonValueKind.Object || !e.TryGetProperty(name, out JsonElement value))
        {
            return [];
        }

        IEnumerable<JsonElement> values = value.ValueKind == JsonValueKind.Array ? value.EnumerateArray() : [value];
        return values.Select(v => v.ValueKind switch
        {
            JsonValueKind.String => v.GetString()!,
            JsonValueKind.Number or JsonValueKind.True or JsonValueKind.False => v.GetRawText(),
            _ => "",
        }).Where(s => !string.IsNullOrWhiteSpace(s)).ToList();
    }
}
