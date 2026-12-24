using MediaDepot.Web.Providers;
using Microsoft.EntityFrameworkCore;
using Microsoft.EntityFrameworkCore.Storage.ValueConversion;

namespace MediaDepot.Web.Persistence;

public enum JobState { Queued, Active, Paused, Completed, Failed, Canceled }

public sealed class DownloadJob
{
    public Guid Id { get; set; } = Guid.NewGuid();
    public required string ProviderId { get; set; }
    public required string ItemId { get; set; }
    public required string FileId { get; set; }
    public required string Title { get; set; }
    public required string FileTitle { get; set; }
    public MediaKind Kind { get; set; }
    public required string SourceUrl { get; set; }
    public required string RightsLabel { get; set; }
    public string? LicenseUrl { get; set; }

    /// <summary>Destination relative to the media root, with forward slashes.</summary>
    public required string RelativePath { get; set; }

    public JobState State { get; set; }
    public string? Message { get; set; }
    public long? ExpectedBytes { get; set; }
    public long ReceivedBytes { get; set; }
    public string? Sha1 { get; set; }

    /// <summary>HTTP validators of the partial file, needed to resume it safely.</summary>
    public string? ETag { get; set; }
    public DateTime? LastModifiedUtc { get; set; }

    public DateTime CreatedUtc { get; set; } = DateTime.UtcNow;
    public DateTime? CompletedUtc { get; set; }
}

public sealed class AdminAccount
{
    public int Id { get; set; } = 1;
    public required string UserName { get; set; }
    public required string PasswordHash { get; set; }

    /// <summary>Changes with the password, which signs out existing sessions.</summary>
    public required string SecurityStamp { get; set; }
}

public sealed class AppSettings
{
    public int Id { get; set; } = 1;
    public int MaxFilesPerBatch { get; set; } = 25;
    public int MaxBatchGigabytes { get; set; } = 50;
    public int MaxFileGigabytes { get; set; } = 20;
    public int MinFreeGigabytes { get; set; } = 10;
    public int ConcurrentDownloads { get; set; } = 2;
    public int ResultsPerPage { get; set; } = 24;
    public string PreferredVideoExtension { get; set; } = ".mp4";
    public string PreferredAudioExtension { get; set; } = ".mp3";

    /// <summary>Comma-separated provider IDs. New providers are therefore enabled by default.</summary>
    public string DisabledProviders { get; set; } = "";

    public bool IsProviderEnabled(string id) => !DisabledProviders.Split(',').Contains(id);
}

public sealed class AppDbContext(DbContextOptions<AppDbContext> options) : DbContext(options)
{
    public DbSet<DownloadJob> Jobs => Set<DownloadJob>();
    public DbSet<AdminAccount> Admins => Set<AdminAccount>();
    public DbSet<AppSettings> Settings => Set<AppSettings>();

    protected override void ConfigureConventions(ModelConfigurationBuilder builder)
    {
        builder.Properties<DateTime>().HaveConversion<UtcConverter>();
        builder.Properties<JobState>().HaveConversion<string>();
        builder.Properties<MediaKind>().HaveConversion<string>();
    }

    protected override void OnModelCreating(ModelBuilder builder)
    {
        builder.Entity<DownloadJob>(job =>
        {
            job.HasIndex(j => new { j.ProviderId, j.ItemId, j.FileId }).IsUnique();
            job.Property(j => j.RelativePath).UseCollation("NOCASE");
            job.HasIndex(j => j.RelativePath).IsUnique();
            job.HasIndex(j => new { j.State, j.CreatedUtc });
        });
        builder.Entity<AdminAccount>().Property(a => a.Id).ValueGeneratedNever();
        builder.Entity<AppSettings>().Property(s => s.Id).ValueGeneratedNever();
    }

    private sealed class UtcConverter() : ValueConverter<DateTime, DateTime>(
        v => v.ToUniversalTime(), v => DateTime.SpecifyKind(v, DateTimeKind.Utc));
}
