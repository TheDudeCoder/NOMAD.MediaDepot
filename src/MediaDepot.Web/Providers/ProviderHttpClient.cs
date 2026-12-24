using System.Net;
using System.Net.Http.Headers;
using System.Net.Sockets;

namespace MediaDepot.Web.Providers;

/// <summary>The upstream refused permanently; retrying will not help.</summary>
public sealed class ProviderRefusedException(string message) : Exception(message);

/// <summary>
/// The only way the app talks to the internet. Enforces HTTPS, the provider's domain allowlist on every
/// redirect hop, public destination addresses, bounded bodies and bounded retries.
/// </summary>
public sealed class ProviderHttpClient(IHttpClientFactory factory, ILogger<ProviderHttpClient> logger)
{
    public const string CLIENT_NAME = "providers";
    private const int MAX_REDIRECTS = 5;
    private const int MAX_ATTEMPTS = 3;
    private const int MAX_METADATA_BYTES = 32 * 1024 * 1024;
    private static readonly TimeSpan MAX_RETRY_WAIT = TimeSpan.FromSeconds(30);

    /// <summary>Base delay for exponential backoff. Tests shorten it.</summary>
    public static TimeSpan RetryBaseDelay { get; set; } = TimeSpan.FromSeconds(1);

    public static bool IsAllowed(Uri uri, IReadOnlyList<string> domains) =>
        uri.IsAbsoluteUri && uri.Scheme == Uri.UriSchemeHttps && uri.IsDefaultPort && uri.UserInfo.Length == 0
        && domains.Any(d => uri.Host.Equals(d, StringComparison.OrdinalIgnoreCase)
            || uri.Host.EndsWith("." + d, StringComparison.OrdinalIgnoreCase));

    public static bool IsTransient(HttpStatusCode status) =>
        status is HttpStatusCode.RequestTimeout or HttpStatusCode.TooManyRequests || (int)status >= 500;

    public static TimeSpan Backoff(int attempt, RetryConditionHeaderValue? retryAfter = null)
    {
        TimeSpan? requested = retryAfter?.Delta ?? (retryAfter?.Date - DateTimeOffset.UtcNow);
        TimeSpan delay = requested > TimeSpan.Zero
            ? requested.Value
            : RetryBaseDelay * Math.Pow(2, attempt - 1) * (1 + Random.Shared.NextDouble() / 2);
        return delay < MAX_RETRY_WAIT ? delay : MAX_RETRY_WAIT;
    }

    /// <summary>Sends a GET, following only approved redirects. The caller owns the response.</summary>
    public async Task<HttpResponseMessage> GetAsync(
        Uri uri, IReadOnlyList<string> domains, Action<HttpRequestMessage>? configure, CancellationToken cancellationToken)
    {
        HttpClient client = factory.CreateClient(CLIENT_NAME);
        for (int hop = 0; hop <= MAX_REDIRECTS; hop++)
        {
            if (!IsAllowed(uri, domains))
            {
                throw new ProviderRefusedException($"Blocked a request to an unapproved address ({uri.Host}).");
            }

            using HttpRequestMessage request = new(HttpMethod.Get, uri);
            configure?.Invoke(request);
            HttpResponseMessage response = await client.SendAsync(request, HttpCompletionOption.ResponseHeadersRead, cancellationToken);
            if ((int)response.StatusCode is not (301 or 302 or 303 or 307 or 308))
            {
                return response;
            }

            Uri? location = response.Headers.Location;
            response.Dispose();
            if (location is null)
            {
                throw new ProviderRefusedException("The source sent a redirect without a destination.");
            }

            uri = new Uri(uri, location);
        }

        throw new ProviderRefusedException("The source redirected too many times.");
    }

    /// <summary>Fetches a bounded metadata document, retrying transient failures.</summary>
    public async Task<byte[]> GetMetadataAsync(Uri uri, IReadOnlyList<string> domains, CancellationToken cancellationToken)
    {
        for (int attempt = 1; ; attempt++)
        {
            RetryConditionHeaderValue? retryAfter = null;
            try
            {
                using HttpResponseMessage response = await GetAsync(uri, domains, null, cancellationToken);
                if (response.IsSuccessStatusCode)
                {
                    return await ReadBoundedAsync(response.Content, cancellationToken);
                }

                if (!IsTransient(response.StatusCode))
                {
                    throw new ProviderRefusedException($"The source answered {(int)response.StatusCode}.");
                }

                retryAfter = response.Headers.RetryAfter;
                throw new HttpRequestException($"The source answered {(int)response.StatusCode}.");
            }
            catch (Exception ex) when (ex is HttpRequestException or IOException && attempt < MAX_ATTEMPTS)
            {
                logger.LogWarning("Metadata request to {Host} failed on attempt {Attempt}: {Error}", uri.Host, attempt, ex.Message);
                await Task.Delay(Backoff(attempt, retryAfter), cancellationToken);
            }
        }
    }

    private static async Task<byte[]> ReadBoundedAsync(HttpContent content, CancellationToken cancellationToken)
    {
        using MemoryStream buffer = new();
        await using Stream stream = await content.ReadAsStreamAsync(cancellationToken);
        byte[] chunk = new byte[81920];
        int read;
        while ((read = await stream.ReadAsync(chunk, cancellationToken)) > 0)
        {
            if (buffer.Length + read > MAX_METADATA_BYTES)
            {
                throw new ProviderRefusedException("The source sent an unexpectedly large response.");
            }

            buffer.Write(chunk, 0, read);
        }

        return buffer.ToArray();
    }

    /// <summary>Connects only to public addresses, using the exact address that was checked (no DNS rebinding).</summary>
    public static SocketsHttpHandler CreateHandler() => new()
    {
        AllowAutoRedirect = false,
        UseProxy = false,
        UseCookies = false,
        ConnectTimeout = TimeSpan.FromSeconds(15),
        PooledConnectionLifetime = TimeSpan.FromMinutes(5),
        ConnectCallback = async (context, cancellationToken) =>
        {
            IPAddress[] addresses = await Dns.GetHostAddressesAsync(context.DnsEndPoint.Host, cancellationToken);
            IPAddress[] allowed = addresses.Where(IsPublic).ToArray();
            if (allowed.Length == 0)
            {
                throw new HttpRequestException($"No public address found for {context.DnsEndPoint.Host}.");
            }

            Socket socket = new(SocketType.Stream, ProtocolType.Tcp) { NoDelay = true };
            try
            {
                await socket.ConnectAsync(allowed, context.DnsEndPoint.Port, cancellationToken);
                return new NetworkStream(socket, ownsSocket: true);
            }
            catch
            {
                socket.Dispose();
                throw;
            }
        },
    };

    public static bool IsPublic(IPAddress address)
    {
        if (address.IsIPv4MappedToIPv6)
        {
            address = address.MapToIPv4();
        }

        byte[] b = address.GetAddressBytes();
        if (address.AddressFamily == AddressFamily.InterNetwork)
        {
            return !(b[0] is 0 or 10 or 127 || b[0] >= 224
                || (b[0] == 100 && b[1] is >= 64 and <= 127)
                || (b[0] == 169 && b[1] == 254)
                || (b[0] == 172 && b[1] is >= 16 and <= 31)
                || (b[0] == 192 && b[1] == 168)
                || (b[0] == 192 && b[1] == 0 && b[2] == 0)
                || (b[0] == 198 && b[1] is (18 or 19)));
        }

        // Only global unicast (2000::/3), minus 6to4 and Teredo/documentation tunnels that can embed private IPv4.
        return (b[0] & 0xE0) == 0x20 && !(b[0] == 0x20 && b[1] == 0x02) && !(b[0] == 0x20 && b[1] == 0x01 && b[2] < 0x02);
    }
}
