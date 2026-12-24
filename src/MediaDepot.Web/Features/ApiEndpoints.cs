using MediaDepot.Web.Features.Discovery;
using MediaDepot.Web.Features.Downloads;
using MediaDepot.Web.Persistence;
using MediaDepot.Web.Providers;
using MediaDepot.Web.Storage;
using Microsoft.AspNetCore.Antiforgery;
using Microsoft.EntityFrameworkCore;

namespace MediaDepot.Web.Features;

public sealed record SearchRequest(SearchCriteria Criteria, string[] Providers, Dictionary<string, string>? Cursors);

public sealed record ItemReference(string ProviderId, string ItemId);

public static class ApiEndpoints
{
    private const int MAX_TEXT = 200;
    private const int MAX_ITEMS = 100;

    public static void MapApi(this WebApplication app)
    {
        RouteGroupBuilder api = app.MapGroup("/api").RequireAuthorization().AddEndpointFilter(RequireAntiforgery);
        api.MapPost("/search", SearchAsync);
        api.MapPost("/details", DetailsAsync);
        api.MapGet("/downloads", ListDownloadsAsync);
        api.MapPost("/downloads", EnqueueAsync);
        api.MapPost("/downloads/{id:guid}/pause", (Guid id, DownloadService s, CancellationToken ct) => s.PauseAsync(id, ct));
        api.MapPost("/downloads/{id:guid}/resume", (Guid id, DownloadService s, CancellationToken ct) => s.ResumeAsync(id, ct));
        api.MapPost("/downloads/{id:guid}/cancel", (Guid id, DownloadService s, CancellationToken ct) => s.CancelAsync(id, ct));
        api.MapPost("/downloads/clear", (DownloadService s, CancellationToken ct) => s.ClearFinishedAsync(ct));
    }

    private static async ValueTask<object?> RequireAntiforgery(EndpointFilterInvocationContext context, EndpointFilterDelegate next)
    {
        HttpContext http = context.HttpContext;
        if (!HttpMethods.IsGet(http.Request.Method) && !await http.RequestServices.GetRequiredService<IAntiforgery>().IsRequestValidAsync(http))
        {
            return Problem("Your session changed. Reload the page and try again.", StatusCodes.Status400BadRequest);
        }

        return await next(context);
    }

    private static async Task<IResult> SearchAsync(
        SearchRequest request, SearchService search, IDbContextFactory<AppDbContext> dbFactory, CancellationToken cancellationToken)
    {
        SearchCriteria c = request.Criteria;
        bool valid = c.Keywords.Length <= MAX_TEXT && (c.Genre?.Length ?? 0) <= MAX_TEXT
            && (c.Keywords.Trim().Length > 0 || !string.IsNullOrWhiteSpace(c.Genre))
            && c.YearFrom is null or (>= 1000 and <= 9999) && c.YearTo is null or (>= 1000 and <= 9999)
            && c.MinRating is null or (>= 0 and <= 5) && c.MinReviews is null or (>= 0 and <= 1_000_000)
            && request.Providers.Length is > 0 and <= 20;
        if (!valid)
        {
            return Problem("Enter some keywords or a genre, and check the filter values.", StatusCodes.Status400BadRequest);
        }

        AppSettings settings = await LoadSettingsAsync(dbFactory, cancellationToken);
        return Results.Ok(await search.SearchAsync(
            c with { PageSize = settings.ResultsPerPage, Cursor = null }, request.Providers, request.Cursors, settings, cancellationToken));
    }

    private static async Task<IResult> DetailsAsync(
        ItemReference[] request, IEnumerable<IContentProvider> providers, IDbContextFactory<AppDbContext> dbFactory, CancellationToken cancellationToken)
    {
        if (request.Length is 0 or > MAX_ITEMS)
        {
            return Problem($"Choose between 1 and {MAX_ITEMS} titles.", StatusCodes.Status400BadRequest);
        }

        AppSettings settings = await LoadSettingsAsync(dbFactory, cancellationToken);
        using SemaphoreSlim parallel = new(4);
        return Results.Ok(await Task.WhenAll(request.Select(async reference =>
        {
            await parallel.WaitAsync(cancellationToken);
            try
            {
                IContentProvider? provider = providers.FirstOrDefault(p => p.Id == reference.ProviderId && settings.IsProviderEnabled(p.Id));
                MediaItem? item = provider is null ? null : await provider.GetDetailsAsync(reference.ItemId, cancellationToken);
                return new
                {
                    reference.ProviderId,
                    reference.ItemId,
                    Item = item,
                    Recommended = item is null ? [] : FilePicker.Recommend(item, settings),
                    Error = item is null ? "This title could not be found at the source." : null,
                };
            }
            catch (Exception ex) when (ex is HttpRequestException or IOException or ProviderRefusedException)
            {
                return new
                {
                    reference.ProviderId,
                    reference.ItemId,
                    Item = (MediaItem?)null,
                    Recommended = (IReadOnlyList<string>)[],
                    Error = (string?)"The source could not be reached for this title.",
                };
            }
            finally
            {
                parallel.Release();
            }
        })));
    }

    private static async Task<IResult> EnqueueAsync(EnqueueItem[] request, DownloadService downloads, CancellationToken cancellationToken)
    {
        if (request.Length > MAX_ITEMS)
        {
            return Problem($"Choose at most {MAX_ITEMS} titles.", StatusCodes.Status400BadRequest);
        }

        try
        {
            return Results.Ok(await downloads.EnqueueAsync(request, cancellationToken));
        }
        catch (StorageUnavailableException ex)
        {
            return Problem(ex.Message, StatusCodes.Status409Conflict);
        }
        catch (Exception ex) when (ex is HttpRequestException or IOException or ProviderRefusedException)
        {
            return Problem("The source could not be reached, so nothing was queued. Try again.", StatusCodes.Status502BadGateway);
        }
    }

    private static async Task<IResult> ListDownloadsAsync(DownloadService downloads, DownloadTracker tracker, MediaStorage storage, CancellationToken cancellationToken)
    {
        IReadOnlyList<DownloadJob> jobs = await downloads.ListAsync(cancellationToken);
        string? problem = storage.GetProblem();
        return Results.Ok(new
        {
            StorageProblem = problem,
            FreeBytes = problem is null ? storage.GetFreeBytes() : (long?)null,
            Jobs = jobs.Select(j =>
            {
                DownloadTracker.Progress? live = j.State == JobState.Active ? tracker.GetProgress(j.Id) : null;
                return new
                {
                    j.Id, j.Title, j.FileTitle, j.Kind, j.State, j.Message, j.SourceUrl, j.RightsLabel, j.LicenseUrl, j.RelativePath, j.CompletedUtc,
                    ReceivedBytes = live?.Received ?? j.ReceivedBytes,
                    TotalBytes = live?.Total ?? j.ExpectedBytes,
                    live?.BytesPerSecond,
                };
            }),
        });
    }

    private static async Task<AppSettings> LoadSettingsAsync(IDbContextFactory<AppDbContext> dbFactory, CancellationToken cancellationToken)
    {
        await using AppDbContext db = await dbFactory.CreateDbContextAsync(cancellationToken);
        return await db.Settings.AsNoTracking().SingleAsync(cancellationToken);
    }

    private static IResult Problem(string message, int status) => Results.Json(new { message }, statusCode: status);
}
