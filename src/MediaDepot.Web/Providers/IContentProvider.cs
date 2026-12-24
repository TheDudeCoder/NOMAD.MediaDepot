namespace MediaDepot.Web.Providers;

public enum MediaKind { Video, Audio }

public enum SortOrder { Relevance, Rating, Newest, Oldest, Popularity }

/// <summary>
/// A media source. To add one, implement this interface and register it in Program.cs.
/// Search, queueing, downloading, storage and the UI only ever talk to this interface.
/// </summary>
public interface IContentProvider
{
    /// <summary>Stable identifier, stored with every download. Never change it after release.</summary>
    string Id { get; }

    string DisplayName { get; }

    ProviderCapabilities Capabilities { get; }

    /// <summary>Domains (including their subdomains) this provider may be contacted on.</summary>
    IReadOnlyList<string> AllowedDomains { get; }

    /// <summary>Metadata-only search. Items have no files; call GetDetailsAsync for those.</summary>
    Task<SearchPage> SearchAsync(SearchCriteria criteria, CancellationToken cancellationToken);

    /// <summary>
    /// Always fetches fresh metadata. Returns current rights and only files that are safe candidates
    /// for download, or null when the item does not exist.
    /// </summary>
    Task<MediaItem?> GetDetailsAsync(string itemId, CancellationToken cancellationToken);
}

public sealed record ProviderCapabilities(
    bool Genre,
    bool Year,
    bool Rating,
    bool ReviewCount,
    string RatingDescription,
    string YearDescription);

public sealed record SearchCriteria
{
    public string Keywords { get; init; } = "";
    public MediaKind? Kind { get; init; }
    public string? Genre { get; init; }
    public int? YearFrom { get; init; }
    public int? YearTo { get; init; }
    public double? MinRating { get; init; }
    public int? MinReviews { get; init; }
    public bool IncludeUnrated { get; init; }
    public bool DownloadableOnly { get; init; } = true;
    public SortOrder Sort { get; init; }
    public int PageSize { get; init; } = 24;

    /// <summary>Opaque continuation token from the same provider's previous page.</summary>
    public string? Cursor { get; init; }
}

public sealed record SearchPage(IReadOnlyList<MediaItem> Items, string? NextCursor, long? ReportedTotal);

public sealed record RightsAssessment(bool IsEligible, string Label, string Reason, string? LicenseUrl, string? Statement)
{
    /// <summary>An extra warning for claims that deserve particular scrutiny.</summary>
    public string? Caution { get; init; }
}

public sealed record MediaItem
{
    public required string ProviderId { get; init; }
    public required string ItemId { get; init; }
    public required string Title { get; init; }
    public required MediaKind Kind { get; init; }
    public string? Description { get; init; }
    public int? Year { get; init; }
    public string? Creator { get; init; }
    public string? Director { get; init; }
    public IReadOnlyList<string> Subjects { get; init; } = [];
    public required string SourceUrl { get; init; }
    public string? ThumbnailUrl { get; init; }
    public double? Rating { get; init; }
    public int? ReviewCount { get; init; }
    public required RightsAssessment Rights { get; init; }
    public IReadOnlyList<MediaFile> Files { get; init; } = [];
}

public sealed record MediaFile
{
    /// <summary>Provider's stable identity for the file within its item.</summary>
    public required string FileId { get; init; }

    /// <summary>Files sharing a group are the same recording in different formats.</summary>
    public required string GroupId { get; init; }

    public required string Title { get; init; }

    /// <summary>Lower-case file extension including the dot.</summary>
    public required string Extension { get; init; }

    public string? FormatLabel { get; init; }
    public long? Size { get; init; }
    public string? Sha1 { get; init; }
    public double? DurationSeconds { get; init; }
    public int? Height { get; init; }
    public int? Track { get; init; }
    public required Uri DownloadUri { get; init; }
}
