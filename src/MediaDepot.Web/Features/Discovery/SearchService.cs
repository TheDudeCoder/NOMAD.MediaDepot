using MediaDepot.Web.Persistence;
using MediaDepot.Web.Providers;
using Microsoft.Extensions.Caching.Memory;

namespace MediaDepot.Web.Features.Discovery;

public sealed record ProviderResult(
    string ProviderId, string ProviderName, IReadOnlyList<MediaItem> Items, string? NextCursor, long? ReportedTotal, string? Warning);

/// <summary>Searches providers independently, so one failing never hides another's results.</summary>
public sealed class SearchService(IEnumerable<IContentProvider> providers, IMemoryCache cache, ILogger<SearchService> logger)
{
    private static readonly TimeSpan PROVIDER_TIMEOUT = TimeSpan.FromSeconds(25);
    private static readonly TimeSpan CACHE_TIME = TimeSpan.FromMinutes(5);

    /// <param name="cursors">Null for a first page. Otherwise only providers with a cursor are asked for more.</param>
    public async Task<IReadOnlyList<ProviderResult>> SearchAsync(
        SearchCriteria criteria, IReadOnlyCollection<string> providerIds, IReadOnlyDictionary<string, string>? cursors,
        AppSettings settings, CancellationToken cancellationToken)
    {
        IEnumerable<Task<ProviderResult>> searches = providers
            .Where(p => settings.IsProviderEnabled(p.Id) && providerIds.Contains(p.Id) && (cursors is null || cursors.ContainsKey(p.Id)))
            .Select(p => SearchOneAsync(p, criteria with { Cursor = cursors?[p.Id] }, cancellationToken));
        return await Task.WhenAll(searches);
    }

    private async Task<ProviderResult> SearchOneAsync(IContentProvider provider, SearchCriteria criteria, CancellationToken cancellationToken)
    {
        if (cache.TryGetValue((provider.Id, criteria), out ProviderResult? cached))
        {
            return cached!;
        }

        using CancellationTokenSource timeout = CancellationTokenSource.CreateLinkedTokenSource(cancellationToken);
        timeout.CancelAfter(PROVIDER_TIMEOUT);
        try
        {
            SearchPage page = await provider.SearchAsync(criteria, timeout.Token);
            ProviderResult result = new(provider.Id, provider.DisplayName, page.Items, page.NextCursor, page.ReportedTotal, null);
            return cache.Set((provider.Id, criteria), result, new MemoryCacheEntryOptions { AbsoluteExpirationRelativeToNow = CACHE_TIME, Size = 1 });
        }
        catch (Exception ex) when (ex is HttpRequestException or IOException or ProviderRefusedException
            || (ex is OperationCanceledException && !cancellationToken.IsCancellationRequested))
        {
            logger.LogWarning("Search on {Provider} failed: {Error}", provider.Id, ex.Message);
            string warning = ex is ProviderRefusedException ? ex.Message : "Could not be reached. Check the internet connection, then try again.";
            return new(provider.Id, provider.DisplayName, [], null, null, warning);
        }
    }
}
