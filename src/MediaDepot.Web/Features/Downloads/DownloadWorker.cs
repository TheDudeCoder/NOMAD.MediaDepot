using MediaDepot.Web.Persistence;
using MediaDepot.Web.Storage;
using Microsoft.EntityFrameworkCore;

namespace MediaDepot.Web.Features.Downloads;

/// <summary>Claims queued jobs and runs up to the configured number at once.</summary>
public sealed class DownloadWorker(
    IDbContextFactory<AppDbContext> dbFactory,
    DownloadRunner runner,
    DownloadTracker tracker,
    MediaStorage storage,
    ILogger<DownloadWorker> logger) : BackgroundService
{
    private static readonly TimeSpan IDLE_POLL = TimeSpan.FromSeconds(5);

    protected override async Task ExecuteAsync(CancellationToken stoppingToken)
    {
        await RecoverAsync(stoppingToken);
        List<Task> running = [];
        try
        {
            while (!stoppingToken.IsCancellationRequested)
            {
                running.RemoveAll(t => t.IsCompleted);
                try
                {
                    await StartQueuedAsync(running, stoppingToken);
                }
                catch (Exception ex) when (ex is not OperationCanceledException)
                {
                    logger.LogError(ex, "The download queue could not be read. Trying again shortly");
                }

                await tracker.WaitAsync(IDLE_POLL, stoppingToken);
            }
        }
        catch (OperationCanceledException)
        {
            // Normal shutdown. Running jobs see the same token and save themselves as paused.
        }

        await Task.WhenAll(running);
    }

    /// <summary>
    /// Jobs still marked active were cut off by a crash. If the file was already published, resuming
    /// recognizes it by checksum and completes the job without downloading again.
    /// </summary>
    private async Task RecoverAsync(CancellationToken cancellationToken)
    {
        await using AppDbContext db = await dbFactory.CreateDbContextAsync(cancellationToken);
        int count = await db.Jobs.Where(j => j.State == JobState.Active).ExecuteUpdateAsync(
            s => s.SetProperty(j => j.State, JobState.Paused).SetProperty(j => j.Message, "Interrupted by a restart. Resume when ready."), cancellationToken);
        if (count > 0)
        {
            logger.LogWarning("Paused {Count} interrupted download(s)", count);
        }
    }

    private async Task StartQueuedAsync(List<Task> running, CancellationToken stoppingToken)
    {
        await using AppDbContext db = await dbFactory.CreateDbContextAsync(stoppingToken);
        int limit = Math.Clamp(await db.Settings.Select(s => s.ConcurrentDownloads).SingleAsync(stoppingToken), 1, 4);
        while (running.Count < limit)
        {
            Guid id = await db.Jobs.Where(j => j.State == JobState.Queued).OrderBy(j => j.CreatedUtc).Select(j => j.Id).FirstOrDefaultAsync(stoppingToken);

            // With the drive missing, queued jobs wait here and start by themselves when it returns.
            if (id == Guid.Empty || storage.GetProblem() is not null)
            {
                return;
            }

            CancellationToken jobToken = tracker.Start(id, stoppingToken);
            int claimed = await db.Jobs.Where(j => j.Id == id && j.State == JobState.Queued).ExecuteUpdateAsync(
                s => s.SetProperty(j => j.State, JobState.Active).SetProperty(j => j.Message, (string?)null), stoppingToken);
            if (claimed == 0)
            {
                tracker.Finish(id);
                continue;
            }

            running.Add(RunAsync(id, jobToken));
        }
    }

    private async Task RunAsync(Guid id, CancellationToken cancellationToken)
    {
        try
        {
            await Task.Yield();
            await runner.RunAsync(id, cancellationToken);
        }
        catch (Exception ex)
        {
            logger.LogError(ex, "The result of job {JobId} could not be saved. It will be recovered at the next start", id);
        }
        finally
        {
            tracker.Finish(id);
            tracker.Wake();
        }
    }
}
