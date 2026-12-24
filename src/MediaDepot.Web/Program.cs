using System.Net;
using System.Text.Json.Serialization;
using MediaDepot.Web;
using MediaDepot.Web.Features;
using MediaDepot.Web.Features.Discovery;
using MediaDepot.Web.Features.Downloads;
using MediaDepot.Web.Persistence;
using MediaDepot.Web.Providers;
using MediaDepot.Web.Providers.InternetArchive;
using MediaDepot.Web.Security;
using MediaDepot.Web.Storage;
using Microsoft.AspNetCore.Authentication.Cookies;
using Microsoft.AspNetCore.DataProtection;
using Microsoft.AspNetCore.HttpOverrides;
using Microsoft.EntityFrameworkCore;

WebApplicationBuilder builder = WebApplication.CreateBuilder(args);
AppOptions options = AppOptions.From(builder.Configuration);
Directory.CreateDirectory(options.ConfigRoot);

builder.WebHost.ConfigureKestrel(k => k.Limits.MaxRequestBodySize = 1024 * 1024);
builder.Services.AddSingleton(options);
builder.Services.AddSingleton(TimeProvider.System);
builder.Services.AddDbContextFactory<AppDbContext>(o => o.UseSqlite(DatabaseStartup.ConnectionString(options)));
builder.Services.AddDataProtection().SetApplicationName("media-depot")
    .PersistKeysToFileSystem(Directory.CreateDirectory(Path.Combine(options.ConfigRoot, "keys")));

// Content providers. Add new sources here.
builder.Services.AddSingleton<IContentProvider, InternetArchiveProvider>();

builder.Services.AddHttpClient(ProviderHttpClient.CLIENT_NAME, client =>
{
    client.Timeout = Timeout.InfiniteTimeSpan; // Each caller sets its own limits.
    client.DefaultRequestHeaders.UserAgent.ParseAdd("MediaDepot/0.1 (self-hosted; +https://github.com/TheDudeCoder/NOMAD.MediaDepot)");
}).ConfigurePrimaryHttpMessageHandler(ProviderHttpClient.CreateHandler).SetHandlerLifetime(Timeout.InfiniteTimeSpan);
builder.Services.AddSingleton<ProviderHttpClient>();
builder.Services.AddMemoryCache(o => o.SizeLimit = 200);
builder.Services.AddSingleton<SearchService>();

builder.Services.AddSingleton<MediaStorage>();
builder.Services.AddSingleton<MetadataWriter>();
builder.Services.AddSingleton<DownloadTracker>();
builder.Services.AddSingleton<DownloadRunner>();
builder.Services.AddSingleton<DownloadService>();
builder.Services.AddHostedService<DownloadWorker>();

builder.Services.AddSingleton<AdminService>();
builder.Services.AddSingleton<LoginThrottle>();
builder.Services.AddAuthentication(CookieAuthenticationDefaults.AuthenticationScheme).AddCookie(o =>
{
    o.LoginPath = "/Login";
    o.Cookie.Name = "media-depot";
    o.Cookie.HttpOnly = true;
    o.Cookie.SameSite = SameSiteMode.Strict;
    o.Cookie.SecurePolicy = CookieSecurePolicy.SameAsRequest;
    o.ExpireTimeSpan = TimeSpan.FromDays(7);
    o.Events.OnValidatePrincipal = c => c.HttpContext.RequestServices.GetRequiredService<AdminService>().ValidateSessionAsync(c);
    o.Events.OnRedirectToLogin = c =>
    {
        if (c.Request.Path.StartsWithSegments("/api"))
        {
            c.Response.StatusCode = StatusCodes.Status401Unauthorized;
        }
        else
        {
            c.Response.Redirect(c.RedirectUri);
        }

        return Task.CompletedTask;
    };
});
builder.Services.AddAuthorization();
builder.Services.AddAntiforgery(o => o.HeaderName = "X-CSRF-TOKEN");
builder.Services.ConfigureHttpJsonOptions(o => o.SerializerOptions.Converters.Add(new JsonStringEnumConverter()));
builder.Services.AddRazorPages(o =>
{
    o.Conventions.AuthorizeFolder("/");
    o.Conventions.AllowAnonymousToPage("/Login");
    o.Conventions.AllowAnonymousToPage("/Setup");
    o.Conventions.AllowAnonymousToPage("/Error");
});

WebApplication app = builder.Build();
await DatabaseStartup.MigrateAsync(app.Services);
await app.Services.GetRequiredService<AdminService>().AnnounceSetupAsync();

if (options.TrustedProxies.Count > 0)
{
    ForwardedHeadersOptions forwarded = new() { ForwardedHeaders = ForwardedHeaders.XForwardedFor | ForwardedHeaders.XForwardedProto };
    forwarded.KnownIPNetworks.Clear();
    forwarded.KnownProxies.Clear();
    foreach (string proxy in options.TrustedProxies)
    {
        forwarded.KnownProxies.Add(IPAddress.Parse(proxy));
    }

    app.UseForwardedHeaders(forwarded);
}

string imageHosts = string.Join(' ', app.Services.GetServices<IContentProvider>().SelectMany(p => p.AllowedDomains).Distinct()
    .Select(d => $"https://{d} https://*.{d}"));
app.Use((context, next) =>
{
    IHeaderDictionary headers = context.Response.Headers;
    headers.ContentSecurityPolicy = $"default-src 'self'; img-src 'self' {imageHosts}; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'";
    headers.XContentTypeOptions = "nosniff";
    headers["Referrer-Policy"] = "no-referrer";
    return next();
});

app.UseExceptionHandler("/Error");
app.UseStaticFiles();

// Liveness: the process answers. Used by the container health check, so a missing drive or an
// internet outage never causes a restart loop or a failed NOMAD update.
app.MapGet("/health/live", () => Results.Text("ok"));
app.MapGet("/health/ready", async (IDbContextFactory<AppDbContext> dbFactory, MediaStorage storage, CancellationToken cancellationToken) =>
{
    await using AppDbContext db = await dbFactory.CreateDbContextAsync(cancellationToken);
    bool ready = await db.Database.CanConnectAsync(cancellationToken) && storage.GetProblem() is null;
    return Results.Text(ready ? "ready" : "not ready", statusCode: ready ? 200 : 503);
});

app.UseRouting();
app.Use(async (context, next) =>
{
    PathString path = context.Request.Path;
    if (!path.StartsWithSegments("/health") && !path.StartsWithSegments("/Setup") && !path.StartsWithSegments("/api")
        && !await context.RequestServices.GetRequiredService<AdminService>().ExistsAsync())
    {
        context.Response.Redirect("/Setup");
        return;
    }

    await next();
});
app.UseAuthentication();
app.UseAuthorization();
app.MapRazorPages();
app.MapApi();

app.Run();

public partial class Program;
