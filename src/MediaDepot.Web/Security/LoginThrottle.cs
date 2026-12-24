using System.Net;

namespace MediaDepot.Web.Security;

/// <summary>Blocks an address for a while after repeated wrong passwords or setup secrets.</summary>
public sealed class LoginThrottle(TimeProvider time)
{
    private const int MAX_FAILURES = 5;
    private const int MAX_TRACKED = 10_000;
    private static readonly TimeSpan WINDOW = TimeSpan.FromMinutes(5);
    private readonly Dictionary<IPAddress, (int Count, DateTimeOffset Until)> _failures = [];
    private readonly Lock _lock = new();

    public bool IsBlocked(IPAddress? address)
    {
        lock (_lock)
        {
            return _failures.TryGetValue(address ?? IPAddress.None, out var entry) && entry.Until > time.GetUtcNow() && entry.Count >= MAX_FAILURES;
        }
    }

    public void RecordFailure(IPAddress? address)
    {
        DateTimeOffset now = time.GetUtcNow();
        lock (_lock)
        {
            if (_failures.Count >= MAX_TRACKED)
            {
                foreach (IPAddress expired in _failures.Where(f => f.Value.Until <= now).Select(f => f.Key).ToList())
                {
                    _failures.Remove(expired);
                }
            }

            IPAddress key = address ?? IPAddress.None;
            int count = _failures.TryGetValue(key, out var entry) && entry.Until > now ? entry.Count + 1 : 1;
            _failures[key] = (count, now + WINDOW);
        }
    }

    public void Reset(IPAddress? address)
    {
        lock (_lock)
        {
            _failures.Remove(address ?? IPAddress.None);
        }
    }
}
