namespace MediaDepot.Web;

/// <summary>Deployment settings, read once from environment variables (see .env.example).</summary>
public sealed record AppOptions
{
    public required string ConfigRoot { get; init; }
    public required string MediaRoot { get; init; }

    /// <summary>Must match the contents of the marker file on the media drive.</summary>
    public string? DestinationId { get; init; }

    public string? SetupSecret { get; init; }
    public IReadOnlyList<string> TrustedProxies { get; init; } = [];

    public string DatabasePath => Path.Combine(ConfigRoot, "mediadepot.db");

    public static AppOptions From(IConfiguration c) => new()
    {
        ConfigRoot = Path.GetFullPath(c["MEDIA_DEPOT_CONFIG_ROOT"] ?? "/config"),
        MediaRoot = Path.GetFullPath(c["MEDIA_DEPOT_MEDIA_ROOT"] ?? "/media"),
        DestinationId = c["MEDIA_DEPOT_DESTINATION_ID"]?.Trim(),
        SetupSecret = c["MEDIA_DEPOT_SETUP_SECRET"]?.Trim(),
        TrustedProxies = (c["MEDIA_DEPOT_TRUSTED_PROXIES"] ?? "")
            .Split(',', StringSplitOptions.TrimEntries | StringSplitOptions.RemoveEmptyEntries),
    };
}
