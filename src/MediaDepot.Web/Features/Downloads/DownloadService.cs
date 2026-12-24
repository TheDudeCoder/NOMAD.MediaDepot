using MediaDepot.Web.Persistence;
using MediaDepot.Web.Providers;
using MediaDepot.Web.Storage;
using Microsoft.EntityFrameworkCore;

namespace MediaDepot.Web.Features.Downloads;

public sealed record EnqueueItem(string ProviderId, string ItemId, string[] FileIds);

public sealed record EnqueueResult(int Added, int Skipped, IReadOnlyList<string> Problems);

/// <summary>Everything the user can do to the download queue.</summary>
public sealed class DownloadService(
    IDbContextFactory<AppDbContext> dbFactory,
    IEnumerable<IContentProvider> providers,
    MediaStorage storage,
    DownloadTracker tracker,
    DownloadRunner runner)
{
    private const long GIGABYTE = 1024L * 1024 * 1024;
    private readonly SemaphoreSlim _enqueueGate = new(1, 1);

    /// <summary>
    /// Refetches every item, applies limits to the whole batch, then queues it. Either the batch is
    /// within limits and all eligible files are queued, or nothing is.
    /// </summary>
    public async Task<EnqueueResult> EnqueueAsync(IReadOnlyList<EnqueueItem> request, CancellationToken cancellationToken)
    {
        await using AppDbContext db = await dbFactory.CreateDbContextAsync(cancellationToken);
        AppSettings settings = await db.Settings.AsNoTracking().SingleAsync(cancellationToken);
        int requested = request.Sum(r => r.FileIds.Length);
        if (requested == 0 || requested > settings.MaxFilesPerBatch)
        {
            return Rejected(requested == 0 ? "Choose at least one file."
                : $"You chose {requested} files, but the limit is {settings.MaxFilesPerBatch} per batch. You can change it in Settings.");
        }

        if (storage.GetProblem() is { } problem)
        {
            return Rejected(problem);
        }

        List<string> problems = [];
        List<(MediaItem Item, MediaFile File)> files = [];
        foreach (EnqueueItem entry in request)
        {
            IContentProvider? provider = providers.FirstOrDefault(p => p.Id == entry.ProviderId && settings.IsProviderEnabled(p.Id));
            MediaItem? item = provider is null ? null : await provider.GetDetailsAsync(entry.ItemId, cancellationToken);
            if (item is null || !item.Rights.IsEligible)
            {
                problems.Add($"{item?.Title ?? entry.ItemId}: {item?.Rights.Reason ?? "not found at the source."}");
                continue;
            }

            foreach (string fileId in entry.FileIds.Distinct())
            {
                if (item.Files.FirstOrDefault(f => f.FileId == fileId) is { } file)
                {
                    files.Add((item, file));
                }
                else
                {
                    problems.Add($"{item.Title}: a chosen file is no longer available.");
                }
            }
        }

        if (files.Exists(f => f.File.Size > settings.MaxFileGigabytes * GIGABYTE))
        {
            return Rejected($"A chosen file is larger than the {settings.MaxFileGigabytes} GB per-file limit in Settings.");
        }

        long total = files.Sum(f => f.File.Size ?? 0);
        if (total > settings.MaxBatchGigabytes * GIGABYTE)
        {
            return Rejected($"This batch is larger than the {settings.MaxBatchGigabytes} GB limit in Settings.");
        }

        await _enqueueGate.WaitAsync(cancellationToken);
        try
        {
            List<DownloadJob> unfinished = await db.Jobs.AsNoTracking()
                .Where(j => j.State == JobState.Queued || j.State == JobState.Active || j.State == JobState.Paused).ToListAsync(cancellationToken);
            long committed = unfinished.Sum(j => Math.Max(0, (j.ExpectedBytes ?? 0) - j.ReceivedBytes));
            if (total + committed + settings.MinFreeGigabytes * GIGABYTE > storage.GetFreeBytes())
            {
                return Rejected("There is not enough free space for this batch, the downloads already waiting and your free-space reserve.");
            }

            int added = 0;
            foreach ((MediaItem item, MediaFile file) in files)
            {
                added += await AddAsync(db, item, file, cancellationToken) ? 1 : 0;
            }

            tracker.Wake();
            return new(added, files.Count - added, problems);
        }
        finally
        {
            _enqueueGate.Release();
        }

        static EnqueueResult Rejected(string reason) => new(0, 0, [reason]);
    }

    public async Task PauseAsync(Guid id, CancellationToken cancellationToken)
    {
        if (!tracker.RequestStop(id, JobState.Paused))
        {
            await TransitionAsync(id, JobState.Paused, [JobState.Queued], cancellationToken);
        }
    }

    /// <summary>Resumes a paused job or retries a failed one.</summary>
    public async Task ResumeAsync(Guid id, CancellationToken cancellationToken)
    {
        await TransitionAsync(id, JobState.Queued, [JobState.Paused, JobState.Failed, JobState.Canceled], cancellationToken);
        tracker.Wake();
    }

    /// <summary>Cancels a job and deletes its partial file.</summary>
    public async Task CancelAsync(Guid id, CancellationToken cancellationToken)
    {
        if (tracker.RequestStop(id, JobState.Canceled)
            || !await TransitionAsync(id, JobState.Canceled, [JobState.Queued, JobState.Paused, JobState.Failed], cancellationToken))
        {
            return;
        }

        await using AppDbContext db = await dbFactory.CreateDbContextAsync(cancellationToken);
        if (await db.Jobs.FindAsync([id], cancellationToken) is { } job)
        {
            runner.DiscardPartial(job);
            await db.SaveChangesAsync(cancellationToken);
        }
    }

    /// <summary>Removes finished entries from the list. Media files stay where they are.</summary>
    public async Task ClearFinishedAsync(CancellationToken cancellationToken)
    {
        await using AppDbContext db = await dbFactory.CreateDbContextAsync(cancellationToken);
        await db.Jobs.Where(j => j.State == JobState.Completed || j.State == JobState.Canceled).ExecuteDeleteAsync(cancellationToken);
    }

    public async Task<IReadOnlyList<DownloadJob>> ListAsync(CancellationToken cancellationToken)
    {
        await using AppDbContext db = await dbFactory.CreateDbContextAsync(cancellationToken);
        return await db.Jobs.AsNoTracking().OrderByDescending(j => j.CreatedUtc).Take(500).ToListAsync(cancellationToken);
    }

    private async Task<bool> AddAsync(AppDbContext db, MediaItem item, MediaFile file, CancellationToken cancellationToken)
    {
        DownloadJob? job = await db.Jobs.FirstOrDefaultAsync(
            j => j.ProviderId == item.ProviderId && j.ItemId == item.ItemId && j.FileId == file.FileId, cancellationToken);
        if (job is not null)
        {
            bool fileIsGone = job.State == JobState.Completed && storage.FindExisting(job.RelativePath) is null;
            if (job.State is not (JobState.Canceled or JobState.Failed) && !fileIsGone)
            {
                return false;
            }

            job.State = JobState.Queued;
            job.Message = null;
            job.CompletedUtc = null;
            job.ReceivedBytes = fileIsGone ? 0 : job.ReceivedBytes;
        }
        else
        {
            string path = LibraryLayout.PathFor(item, file);
            if (await db.Jobs.AnyAsync(j => j.RelativePath == path, cancellationToken))
            {
                path = LibraryLayout.Alternative(path, file.FileId);
            }

            db.Jobs.Add(new DownloadJob
            {
                ProviderId = item.ProviderId,
                ItemId = item.ItemId,
                FileId = file.FileId,
                Title = item.Title,
                FileTitle = file.Title,
                Kind = item.Kind,
                SourceUrl = item.SourceUrl,
                RightsLabel = item.Rights.Label,
                LicenseUrl = item.Rights.LicenseUrl,
                RelativePath = path,
                ExpectedBytes = file.Size,
                Sha1 = file.Sha1,
            });
        }

        await db.SaveChangesAsync(cancellationToken);
        return true;
    }

    private async Task<bool> TransitionAsync(Guid id, JobState to, JobState[] from, CancellationToken cancellationToken)
    {
        await using AppDbContext db = await dbFactory.CreateDbContextAsync(cancellationToken);
        return await db.Jobs.Where(j => j.Id == id && from.Contains(j.State)).ExecuteUpdateAsync(
            s => s.SetProperty(j => j.State, to).SetProperty(j => j.Message, (string?)null), cancellationToken) > 0;
    }
}
