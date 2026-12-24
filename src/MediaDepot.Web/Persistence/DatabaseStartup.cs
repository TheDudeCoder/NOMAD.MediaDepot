using Microsoft.Data.Sqlite;
using Microsoft.EntityFrameworkCore;

namespace MediaDepot.Web.Persistence;

public static class DatabaseStartup
{
    /// <summary>Applies pending migrations, first taking a consistent copy of any existing database.</summary>
    public static async Task MigrateAsync(IServiceProvider services)
    {
        await using AppDbContext db = await services.GetRequiredService<IDbContextFactory<AppDbContext>>().CreateDbContextAsync();
        AppOptions options = services.GetRequiredService<AppOptions>();
        ILogger logger = services.GetRequiredService<ILoggerFactory>().CreateLogger(typeof(DatabaseStartup));

        List<string> pending = (await db.Database.GetPendingMigrationsAsync()).ToList();
        if (pending.Count > 0 && File.Exists(options.DatabasePath) && (await db.Database.GetAppliedMigrationsAsync()).Any())
        {
            string folder = Path.Combine(options.ConfigRoot, "backups");
            Directory.CreateDirectory(folder);
            string backup = Path.Combine(folder, $"mediadepot-{DateTime.UtcNow:yyyyMMdd-HHmmss}.db");

            // VACUUM INTO includes committed changes still in the write-ahead log.
            await db.Database.ExecuteSqlAsync($"VACUUM INTO {backup}");
            logger.LogInformation("Backed up the database to {Backup} before {Count} migration(s)", backup, pending.Count);
        }

        await db.Database.MigrateAsync();
        await db.Database.ExecuteSqlRawAsync("PRAGMA journal_mode=WAL;");
        if (!await db.Settings.AnyAsync())
        {
            db.Settings.Add(new AppSettings());
            await db.SaveChangesAsync();
        }
    }

    public static string ConnectionString(AppOptions options) =>
        new SqliteConnectionStringBuilder { DataSource = options.DatabasePath, DefaultTimeout = 30 }.ToString();
}
