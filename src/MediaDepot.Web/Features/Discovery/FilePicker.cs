using MediaDepot.Web.Persistence;
using MediaDepot.Web.Providers;

namespace MediaDepot.Web.Features.Discovery;

public static class FilePicker
{
    /// <summary>
    /// One sensible format per recording: the main film of a video item, or every track of an audio item.
    /// </summary>
    public static IReadOnlyList<string> Recommend(MediaItem item, AppSettings settings)
    {
        string preferred = item.Kind == MediaKind.Video ? settings.PreferredVideoExtension : settings.PreferredAudioExtension;
        IEnumerable<MediaFile> best = item.Files.GroupBy(f => f.GroupId).Select(g => g
            .OrderByDescending(f => f.Extension == preferred)
            .ThenByDescending(f => f.Height ?? 0)
            .ThenByDescending(f => f.Size ?? 0)
            .First());
        if (item.Kind == MediaKind.Video)
        {
            best = best.OrderByDescending(f => f.DurationSeconds ?? 0).ThenByDescending(f => f.Size ?? 0).Take(1);
        }

        return best.Select(f => f.FileId).ToList();
    }
}
