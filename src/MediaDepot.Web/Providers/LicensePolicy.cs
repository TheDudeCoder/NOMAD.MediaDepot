using System.Text.RegularExpressions;

namespace MediaDepot.Web.Providers;

/// <summary>
/// Shared eligibility rules. Only an exact, canonically parsed allowlist of licenses permits a download;
/// anything missing, unknown or contradictory is refused.
/// </summary>
public static partial class LicensePolicy
{
    // US works published from 1964 on had their copyright renewed automatically.
    private const int FIRST_AUTO_RENEWED_YEAR = 1964;

    private static readonly string[] CONTRADICTIONS =
    [
        "all rights reserved", "in copyright", "under copyright", "not in public domain", "not in the public domain",
        "noncommercial", "non-commercial", "no derivatives", "noderivatives", "no-derivatives",
        "streaming only", "stream only", "not for download", "do not download", "do not redistribute", "personal use only",
        "educational use only", "educational purposes only", "used with permission",
    ];

    [GeneratedRegex(@"^/(?:publicdomain/(?<pd>zero|mark)/1\.0|licenses/(?<old>publicdomain)|licenses/(?<by>by|by-sa)/(?<v>1\.0|2\.0|2\.5|3\.0|4\.0)(?:/[a-z]{2,5})?)/?(?:deed(?:\.[a-zA-Z_-]{2,7})?|legalcode)?$")]
    private static partial Regex CreativeCommonsPath();

    public static RightsAssessment Assess(IReadOnlyList<string> licenseUrls, IReadOnlyList<string> statements, int? year)
    {
        string? statement = statements.Count == 0 ? null : string.Join("\n", statements);

        if (licenseUrls.Count == 0)
        {
            return new(false, "Rights unknown", "The source gives no license for this item.", null, statement);
        }

        List<string?> labels = licenseUrls.Select(Recognize).Distinct().ToList();
        if (labels.Contains(null))
        {
            return new(false, "Not permitted", "The license is not on the approved list.", null, statement);
        }

        if (labels.Count > 1)
        {
            return new(false, "Conflicting rights", "The source lists more than one license.", null, statement);
        }

        string? conflict = CONTRADICTIONS.FirstOrDefault(c => statement?.Contains(c, StringComparison.OrdinalIgnoreCase) == true);
        if (conflict is not null)
        {
            return new(false, "Conflicting rights", $"The rights text says \"{conflict}\", which contradicts the license.", licenseUrls[0], statement);
        }

        string label = labels[0]!;
        bool claimsPublicDomain = !label.StartsWith("CC BY", StringComparison.Ordinal);
        return new(true, label, "Labelled with an approved license. The label was supplied with the item and is not verified.", licenseUrls[0], statement)
        {
            Caution = claimsPublicDomain && year >= FIRST_AUTO_RENEWED_YEAR
                ? $"This item is dated {year}. Few works this recent are in the public domain, so check this claim carefully."
                : null,
        };
    }

    /// <summary>Returns the license's display name, or null if it is not an exact approved license URI.</summary>
    public static string? Recognize(string? licenseUrl)
    {
        if (!Uri.TryCreate(licenseUrl?.Trim(), UriKind.Absolute, out Uri? uri)
            || (uri.Scheme != Uri.UriSchemeHttp && uri.Scheme != Uri.UriSchemeHttps)
            || !uri.IsDefaultPort || uri.UserInfo.Length > 0 || uri.Query.Length > 0 || uri.Fragment.Length > 0
            || (uri.Host != "creativecommons.org" && uri.Host != "www.creativecommons.org"))
        {
            return null;
        }

        Match match = CreativeCommonsPath().Match(uri.AbsolutePath);
        if (!match.Success)
        {
            return null;
        }

        if (match.Groups["by"].Success)
        {
            return $"CC {match.Groups["by"].Value.ToUpperInvariant()} {match.Groups["v"].Value}";
        }

        return match.Groups["pd"].Value == "zero" ? "CC0" : "Public domain (claimed)";
    }
}
