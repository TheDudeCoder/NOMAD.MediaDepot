using System.Diagnostics;
using System.Net;
using System.Net.Http.Headers;
using System.Security.Cryptography;
using MediaDepot.Web.Persistence;
using MediaDepot.Web.Providers;
using MediaDepot.Web.Storage;
using Microsoft.EntityFrameworkCore;

namespace MediaDepot.Web.Features.Downloads;

/// <summary>Carries one claimed job through rights recheck, transfer, verification and publishing.</summary>
public sealed class DownloadRunner(
    IDbContextFactory<AppDbContext> dbFactory,
    IEnumerable<IContentProvider> providers,
    ProviderHttpClient http,
    MediaStorage storage,
    MetadataWriter metadata,
    DownloadTracker tracker,
    ILogger<DownloadRunner> logger)
{
    private const long GIGABYTE = 1024L * 1024 * 1024;
    private const int MAX_ATTEMPTS = 4;
    private static readonly TimeSpan RESPONSE_TIMEOUT = TimeSpan.FromSeconds(60);
    private static readonly TimeSpan STALL_TIMEOUT = TimeSpan.FromSeconds(60);
    private static readonly TimeSpan MAX_DURATION = TimeSpan.FromHours(24);

    /// <summary>How often a running transfer saves progress and rechecks the drive. Tests shorten it.</summary>
    public static TimeSpan CheckInterval { get; set; } = TimeSpan.FromSeconds(3);

    private sealed class DownloadRejectedException(string message) : Exception(message);

    public async Task RunAsync(Guid jobId, CancellationToken cancellationToken)
    {
        await using AppDbContext db = await dbFactory.CreateDbContextAsync(CancellationToken.None);
        DownloadJob job = await db.Jobs.SingleAsync(j => j.Id == jobId, CancellationToken.None);
        using IDisposable? scope = logger.BeginScope(new Dictionary<string, object> { ["JobId"] = job.Id, ["Provider"] = job.ProviderId });
        using CancellationTokenSource limit = CancellationTokenSource.CreateLinkedTokenSource(cancellationToken);
        limit.CancelAfter(MAX_DURATION);
        try
        {
            AppSettings settings = await db.Settings.AsNoTracking().SingleAsync(CancellationToken.None);
            await DownloadAsync(db, job, settings, limit.Token);
            job.State = JobState.Completed;
            job.Message = null;
            job.CompletedUtc = DateTime.UtcNow;
            logger.LogInformation("Completed {Path} ({Bytes} bytes)", job.RelativePath, job.ReceivedBytes);
        }
        catch (OperationCanceledException) when (cancellationToken.IsCancellationRequested)
        {
            job.State = tracker.GetRequestedState(jobId) ?? JobState.Paused;
            job.Message = job.State == JobState.Paused && tracker.GetRequestedState(jobId) is null ? "Interrupted by a restart. Resume when ready." : null;
        }
        catch (OperationCanceledException)
        {
            Fail("The download took longer than 24 hours.");
        }
        catch (StorageUnavailableException ex)
        {
            job.State = JobState.Paused;
            job.Message = ex.Message;
            logger.LogWarning("Paused: {Reason}", ex.Message);
        }
        catch (Exception ex) when (ex is IOException or UnauthorizedAccessException)
        {
            job.State = JobState.Paused;
            job.Message = "The media drive reported an error. Check it, then resume.";
            logger.LogWarning(ex, "Paused after a drive error");
        }
        catch (Exception ex) when (ex is DownloadRejectedException or ProviderRefusedException)
        {
            Fail(ex.Message);
        }
        catch (Exception ex) when (ex is HttpRequestException or TimeoutException)
        {
            Fail("The source could not be reached. Check the internet connection, then retry.");
            logger.LogWarning("Last network error: {Error}", ex.Message);
        }
        catch (Exception ex)
        {
            Fail("Something unexpected went wrong. See the application log for details.");
            logger.LogError(ex, "Unexpected download failure");
        }

        if (job.State == JobState.Canceled)
        {
            DiscardPartial(job);
        }

        await db.SaveChangesAsync(CancellationToken.None);

        void Fail(string reason)
        {
            job.State = JobState.Failed;
            job.Message = reason;
            logger.LogWarning("Failed: {Reason}", reason);
        }
    }

    /// <summary>Deletes a job's own partial file. Finished media is never touched.</summary>
    public void DiscardPartial(DownloadJob job)
    {
        try
        {
            if (storage.GetProblem() is null)
            {
                File.Delete(storage.PartialPath(job.Id));
            }
        }
        catch (Exception ex) when (ex is IOException or UnauthorizedAccessException or StorageUnavailableException)
        {
            logger.LogWarning("Could not delete the partial file of {JobId}: {Error}", job.Id, ex.Message);
        }

        job.ReceivedBytes = 0;
        job.ETag = null;
        job.LastModifiedUtc = null;
    }

    private async Task DownloadAsync(AppDbContext db, DownloadJob job, AppSettings settings, CancellationToken cancellationToken)
    {
        long reserve = settings.MinFreeGigabytes * GIGABYTE;
        storage.EnsureReady(reserve);

        IContentProvider provider = providers.FirstOrDefault(p => p.Id == job.ProviderId)
            ?? throw new DownloadRejectedException("This source is no longer supported.");
        MediaItem item = await provider.GetDetailsAsync(job.ItemId, cancellationToken)
            ?? throw new DownloadRejectedException("The source no longer has this item.");
        if (!item.Rights.IsEligible)
        {
            throw new DownloadRejectedException($"{item.Rights.Label}: {item.Rights.Reason}");
        }

        MediaFile file = item.Files.FirstOrDefault(f => f.FileId == job.FileId)
            ?? throw new DownloadRejectedException("The source no longer offers this file for download.");

        string partial = storage.PartialPath(job.Id);
        if (job.Sha1 != file.Sha1 || job.ExpectedBytes != file.Size)
        {
            // The source replaced the file, so an earlier partial belongs to different content.
            DiscardPartial(job);
            job.Sha1 = file.Sha1;
            job.ExpectedBytes = file.Size;
        }

        long maximum = settings.MaxFileGigabytes * GIGABYTE;
        if (file.Size > maximum)
        {
            throw new DownloadRejectedException($"The file is larger than the {settings.MaxFileGigabytes} GB limit in Settings.");
        }

        if (!await AlreadyPublishedAsync(db, job, file, cancellationToken))
        {
            await TransferWithRetriesAsync(db, job, provider, file, partial, maximum, reserve, cancellationToken);
            await VerifyAsync(job, partial, cancellationToken);
            storage.Publish(partial, job.RelativePath);
        }

        await metadata.WriteAsync(item, file, job.RelativePath, cancellationToken);
    }

    /// <summary>Recognizes a file finished before a crash or an earlier install, and avoids foreign files.</summary>
    private async Task<bool> AlreadyPublishedAsync(AppDbContext db, DownloadJob job, MediaFile file, CancellationToken cancellationToken)
    {
        if (storage.FindExisting(job.RelativePath) is not { } existing)
        {
            return false;
        }

        long length = new FileInfo(existing).Length;
        if (file.Sha1 is not null && length == file.Size && await HashAsync(existing, cancellationToken) == file.Sha1)
        {
            job.ReceivedBytes = length;
            return true;
        }

        string alternative = LibraryLayout.Alternative(job.RelativePath, job.FileId);
        if (alternative == job.RelativePath || storage.FindExisting(alternative) is not null
            || await db.Jobs.AnyAsync(j => j.RelativePath == alternative, cancellationToken))
        {
            throw new DownloadRejectedException("Different files with this name already exist. Nothing was overwritten.");
        }

        job.RelativePath = alternative;
        await db.SaveChangesAsync(cancellationToken);
        return false;
    }

    private async Task TransferWithRetriesAsync(
        AppDbContext db, DownloadJob job, IContentProvider provider, MediaFile file, string partial, long maximum, long reserve, CancellationToken cancellationToken)
    {
        int attempt = 1;
        while (true)
        {
            long before = job.ReceivedBytes;
            RetryConditionHeaderValue? retryAfter = null;
            try
            {
                retryAfter = await TransferAsync(db, job, provider, file, partial, maximum, reserve, cancellationToken);
                if (retryAfter is null)
                {
                    return;
                }
            }
            catch (Exception ex) when (ex is HttpRequestException or TimeoutException)
            {
                attempt = job.ReceivedBytes > before ? 1 : attempt;
                if (attempt >= MAX_ATTEMPTS)
                {
                    throw;
                }

                logger.LogWarning("Transfer attempt {Attempt} failed: {Error}", attempt, ex.Message);
            }

            if (attempt >= MAX_ATTEMPTS)
            {
                throw new HttpRequestException("The source is busy.");
            }

            await Task.Delay(ProviderHttpClient.Backoff(attempt, retryAfter), cancellationToken);
            attempt++;
        }
    }

    /// <summary>Runs one HTTP transfer. Returns null when done, or how long the source asked us to wait.</summary>
    private async Task<RetryConditionHeaderValue?> TransferAsync(
        AppDbContext db, DownloadJob job, IContentProvider provider, MediaFile file, string partial, long maximum, long reserve, CancellationToken cancellationToken)
    {
        long offset = File.Exists(partial) ? new FileInfo(partial).Length : 0;
        bool canResume = offset > 0 && (job.ETag is not null || job.LastModifiedUtc is not null) && (file.Size is null || offset <= file.Size);
        if (offset > 0 && offset == file.Size)
        {
            job.ReceivedBytes = offset;
            return null;
        }

        using CancellationTokenSource headerTimeout = CancellationTokenSource.CreateLinkedTokenSource(cancellationToken);
        headerTimeout.CancelAfter(RESPONSE_TIMEOUT);
        using HttpResponseMessage response = await WithTimeout(http.GetAsync(file.DownloadUri, provider.AllowedDomains, request =>
        {
            request.Headers.AcceptEncoding.ParseAdd("identity");
            if (canResume)
            {
                request.Headers.Range = new RangeHeaderValue(offset, null);
                request.Headers.IfRange = job.ETag is not null
                    ? new RangeConditionHeaderValue(EntityTagHeaderValue.Parse(job.ETag))
                    : new RangeConditionHeaderValue(new DateTimeOffset(job.LastModifiedUtc!.Value));
            }
        }, headerTimeout.Token), cancellationToken);

        if (ProviderHttpClient.IsTransient(response.StatusCode))
        {
            return response.Headers.RetryAfter ?? new RetryConditionHeaderValue(TimeSpan.Zero);
        }

        if (response.StatusCode == HttpStatusCode.RequestedRangeNotSatisfiable && canResume)
        {
            DiscardPartial(job);
            return new RetryConditionHeaderValue(TimeSpan.Zero);
        }

        if (response.StatusCode is not (HttpStatusCode.OK or HttpStatusCode.PartialContent))
        {
            throw new DownloadRejectedException($"The source refused the download ({(int)response.StatusCode}).");
        }

        string type = response.Content.Headers.ContentType?.MediaType ?? "application/octet-stream";
        if (!type.StartsWith("video/", StringComparison.OrdinalIgnoreCase) && !type.StartsWith("audio/", StringComparison.OrdinalIgnoreCase)
            && type is not ("application/octet-stream" or "application/ogg" or "application/mp4"))
        {
            throw new DownloadRejectedException($"The source sent \"{type}\" instead of audio or video.");
        }

        if (response.StatusCode == HttpStatusCode.PartialContent)
        {
            ContentRangeHeaderValue? range = response.Content.Headers.ContentRange;
            bool sameVersion = job.ETag is null || response.Headers.ETag is null || response.Headers.ETag.ToString() == job.ETag;
            if (!canResume || range?.From != offset || (file.Size is not null && range.Length != file.Size) || !sameVersion)
            {
                DiscardPartial(job);
                return new RetryConditionHeaderValue(TimeSpan.Zero);
            }
        }
        else
        {
            offset = 0;
        }

        long? total = file.Size ?? (response.Content.Headers.ContentLength + offset);
        if (total > maximum)
        {
            throw new DownloadRejectedException("The file is larger than the per-file limit in Settings.");
        }

        storage.EnsureReady(reserve + tracker.ReservedBytes(job.Id) + Math.Max(0, (total ?? 0) - offset));
        job.ExpectedBytes = file.Size;
        job.ETag = response.Headers.ETag is { IsWeak: false } tag ? tag.ToString() : null;
        job.LastModifiedUtc = response.Content.Headers.LastModified?.UtcDateTime;
        job.ReceivedBytes = offset;
        tracker.Report(job.Id, offset, total, 0);
        await db.SaveChangesAsync(cancellationToken);

        try
        {
            await CopyAsync(db, job, response, partial, offset, total, maximum, reserve, cancellationToken);
        }
        catch (Exception ex) when (ex is IOException or UnauthorizedAccessException)
        {
            // Network errors are translated in CopyAsync, so this came from the drive.
            throw new StorageUnavailableException("The media drive stopped accepting data. Check that it is connected and not full.");
        }

        if (total is not null && job.ReceivedBytes < total)
        {
            throw new HttpRequestException("The connection closed before the file was complete.");
        }

        return null;
    }

    private async Task CopyAsync(
        AppDbContext db, DownloadJob job, HttpResponseMessage response, string partial, long offset, long? total, long maximum, long reserve, CancellationToken cancellationToken)
    {
        await using FileStream output = new(partial, offset > 0 ? FileMode.Append : FileMode.Create, FileAccess.Write, FileShare.Read, 1 << 17, useAsync: true);
        await using Stream input = await response.Content.ReadAsStreamAsync(cancellationToken);
        byte[] buffer = new byte[1 << 17];
        Stopwatch sinceCheck = Stopwatch.StartNew();
        long atLastCheck = offset;
        using CancellationTokenSource stall = CancellationTokenSource.CreateLinkedTokenSource(cancellationToken);
        while (true)
        {
            stall.CancelAfter(STALL_TIMEOUT);
            int read;
            try
            {
                read = await WithTimeout(input.ReadAsync(buffer, stall.Token).AsTask(), cancellationToken);
            }
            catch (IOException ex)
            {
                await output.FlushAsync(CancellationToken.None);
                throw new HttpRequestException("The connection was lost.", ex);
            }

            if (read == 0)
            {
                break;
            }

            if (job.ReceivedBytes + read > Math.Min(maximum, total ?? maximum))
            {
                throw new DownloadRejectedException("The source sent more data than expected, or the file passed the size limit.");
            }

            await output.WriteAsync(buffer.AsMemory(0, read), cancellationToken);
            job.ReceivedBytes += read;
            if (sinceCheck.Elapsed >= CheckInterval)
            {
                double speed = (job.ReceivedBytes - atLastCheck) / sinceCheck.Elapsed.TotalSeconds;
                tracker.Report(job.Id, job.ReceivedBytes, total, speed);
                atLastCheck = job.ReceivedBytes;
                storage.EnsureReady(reserve);
                await db.SaveChangesAsync(cancellationToken);
                sinceCheck.Restart();
            }
        }

        await output.FlushAsync(cancellationToken);
        output.Flush(flushToDisk: true);
    }

    private async Task VerifyAsync(DownloadJob job, string partial, CancellationToken cancellationToken)
    {
        long length = new FileInfo(partial).Length;
        bool valid = length > 0 && (job.ExpectedBytes is null || length == job.ExpectedBytes)
            && (job.Sha1 is null || await HashAsync(partial, cancellationToken) == job.Sha1);
        if (!valid)
        {
            DiscardPartial(job);
            throw new DownloadRejectedException("The downloaded file did not match the source's size or checksum, so it was discarded. Retry to download it again.");
        }
    }

    private static async Task<string> HashAsync(string path, CancellationToken cancellationToken)
    {
        await using FileStream stream = File.OpenRead(path);
        return Convert.ToHexStringLower(await SHA1.HashDataAsync(stream, cancellationToken));
    }

    /// <summary>Tells our own timeouts apart from the user pausing or the app stopping.</summary>
    private static async Task<T> WithTimeout<T>(Task<T> task, CancellationToken userToken)
    {
        try
        {
            return await task;
        }
        catch (OperationCanceledException) when (!userToken.IsCancellationRequested)
        {
            throw new TimeoutException("The source stopped responding.");
        }
    }
}
