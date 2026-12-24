using System.Security.Claims;
using System.Security.Cryptography;
using System.Text;
using MediaDepot.Web.Persistence;
using Microsoft.AspNetCore.Authentication;
using Microsoft.AspNetCore.Authentication.Cookies;
using Microsoft.AspNetCore.Identity;
using Microsoft.EntityFrameworkCore;

namespace MediaDepot.Web.Security;

/// <summary>The single administrator account: first-run setup, sign-in and password changes.</summary>
public sealed class AdminService(IDbContextFactory<AppDbContext> dbFactory, AppOptions options, ILogger<AdminService> logger)
{
    public const int MIN_PASSWORD_LENGTH = 10;
    public const int MIN_SECRET_LENGTH = 12;
    private const string STAMP_CLAIM = "stamp";

    private static readonly PasswordHasher<AdminAccount> HASHER = new();

    // Verified against when the user name is wrong, so timing does not reveal which names exist.
    private static readonly string DUMMY_HASH = HASHER.HashPassword(null!, Guid.NewGuid().ToString());

    private readonly string _setupSecret = options.SetupSecret is { Length: >= MIN_SECRET_LENGTH } s ? s : RandomNumberGenerator.GetHexString(24, lowercase: true);
    private volatile bool _exists;

    public async Task<bool> ExistsAsync()
    {
        if (!_exists)
        {
            await using AppDbContext db = await dbFactory.CreateDbContextAsync();
            _exists = await db.Admins.AnyAsync();
        }

        return _exists;
    }

    /// <summary>Without a usable configured secret, a one-time secret goes to the log, which only the host's owner can read.</summary>
    public async Task AnnounceSetupAsync()
    {
        if (!await ExistsAsync() && options.SetupSecret != _setupSecret)
        {
            logger.LogWarning("No MEDIA_DEPOT_SETUP_SECRET of at least {Length} characters is set. One-time setup secret: {Secret}", MIN_SECRET_LENGTH, _setupSecret);
        }
    }

    public async Task<ClaimsPrincipal?> CreateAsync(string secret, string userName, string password)
    {
        if (await ExistsAsync() || !CryptographicOperations.FixedTimeEquals(
            SHA256.HashData(Encoding.UTF8.GetBytes(secret)), SHA256.HashData(Encoding.UTF8.GetBytes(_setupSecret))))
        {
            return null;
        }

        AdminAccount admin = new() { UserName = userName.Trim(), PasswordHash = "", SecurityStamp = NewStamp() };
        admin.PasswordHash = HASHER.HashPassword(admin, password);
        await using AppDbContext db = await dbFactory.CreateDbContextAsync();
        db.Admins.Add(admin);
        try
        {
            await db.SaveChangesAsync();
        }
        catch (DbUpdateException)
        {
            // The fixed primary key lets only one of two simultaneous setups win.
            return null;
        }

        _exists = true;
        logger.LogInformation("Administrator account created");
        return Principal(admin);
    }

    public async Task<ClaimsPrincipal?> VerifyAsync(string userName, string password)
    {
        await using AppDbContext db = await dbFactory.CreateDbContextAsync();
        AdminAccount? admin = await db.Admins.SingleOrDefaultAsync();
        bool nameMatches = admin is not null && admin.UserName.Equals(userName.Trim(), StringComparison.OrdinalIgnoreCase);
        bool valid = HASHER.VerifyHashedPassword(null!, nameMatches ? admin!.PasswordHash : DUMMY_HASH, password) != PasswordVerificationResult.Failed;
        return nameMatches && valid ? Principal(admin!) : null;
    }

    public async Task<ClaimsPrincipal?> ChangePasswordAsync(string userName, string current, string replacement)
    {
        if (await VerifyAsync(userName, current) is null)
        {
            return null;
        }

        await using AppDbContext db = await dbFactory.CreateDbContextAsync();
        AdminAccount admin = await db.Admins.SingleAsync();
        admin.PasswordHash = HASHER.HashPassword(admin, replacement);
        admin.SecurityStamp = NewStamp();
        await db.SaveChangesAsync();
        return Principal(admin);
    }

    public async Task ValidateSessionAsync(CookieValidatePrincipalContext context)
    {
        await using AppDbContext db = await dbFactory.CreateDbContextAsync();
        string? stamp = await db.Admins.Select(a => a.SecurityStamp).SingleOrDefaultAsync();
        if (stamp is null || context.Principal?.FindFirstValue(STAMP_CLAIM) != stamp)
        {
            context.RejectPrincipal();
            await context.HttpContext.SignOutAsync();
        }
    }

    private static string NewStamp() => RandomNumberGenerator.GetHexString(32);

    private static ClaimsPrincipal Principal(AdminAccount admin) => new(new ClaimsIdentity(
        [new Claim(ClaimTypes.Name, admin.UserName), new Claim(STAMP_CLAIM, admin.SecurityStamp)], CookieAuthenticationDefaults.AuthenticationScheme));
}
