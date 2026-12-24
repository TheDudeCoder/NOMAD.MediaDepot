using System.Collections.Concurrent;
using MediaDepot.Web.Persistence;

namespace MediaDepot.Web.Features.Downloads;

/// <summary>In-memory view of running transfers: live progress, and pause/cancel requests.</summary>
public sealed class DownloadTracker
{
    public sealed record Progress(long Received, long? Total, double BytesPerSecond);

    private sealed class Running(CancellationTokenSource cancellation)
    {
        public CancellationTokenSource Cancellation { get; } = cancellation;
        public JobState? Requested { get; set; }
        public Progress Progress { get; set; } = new(0, null, 0);
    }

    private readonly ConcurrentDictionary<Guid, Running> _running = new();
    private readonly SemaphoreSlim _wake = new(0, 1);

    public CancellationToken Start(Guid jobId, CancellationToken stopping)
    {
        CancellationTokenSource cancellation = CancellationTokenSource.CreateLinkedTokenSource(stopping);
        _running[jobId] = new Running(cancellation);
        return cancellation.Token;
    }

    public void Finish(Guid jobId) => _running.TryRemove(jobId, out _);

    /// <summary>Asks a running job to stop in the given state. Returns false if it is not running.</summary>
    public bool RequestStop(Guid jobId, JobState state)
    {
        if (!_running.TryGetValue(jobId, out Running? running))
        {
            return false;
        }

        running.Requested = state;
        running.Cancellation.Cancel();
        return true;
    }

    public JobState? GetRequestedState(Guid jobId) => _running.TryGetValue(jobId, out Running? r) ? r.Requested : null;

    public void Report(Guid jobId, long received, long? total, double speed)
    {
        if (_running.TryGetValue(jobId, out Running? running))
        {
            running.Progress = new(received, total, speed);
        }
    }

    public Progress? GetProgress(Guid jobId) => _running.TryGetValue(jobId, out Running? r) && (r.Progress.Total is not null || r.Progress.Received > 0) ? r.Progress : null;

    /// <summary>Bytes that other running downloads still have to write.</summary>
    public long ReservedBytes(Guid exceptJobId) =>
        _running.Where(r => r.Key != exceptJobId).Sum(r => Math.Max(0, (r.Value.Progress.Total ?? 0) - r.Value.Progress.Received));

    /// <summary>Tells the worker that the queue changed.</summary>
    public void Wake()
    {
        try
        {
            _wake.Release();
        }
        catch (SemaphoreFullException)
        {
            // A wake-up is already pending.
        }
    }

    public Task WaitAsync(TimeSpan maximum, CancellationToken cancellationToken) => _wake.WaitAsync(maximum, cancellationToken);
}
