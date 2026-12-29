# Operations

## Back up and restore

Everything except your media is in the config folder: `mediadepot.db` and its `-wal` and `-shm` companions. To copy the database safely while the app runs:

```bash
docker exec media-depot /media-depot backup /config/backups/manual.db
```

Under NOMAD the container is called `nomad_custom_media_depot`. The command does not overwrite an existing file. Copy the result somewhere else, since a backup on the same drive does not help if the drive fails.

To restore, stop the app, then:

```bash
cd /path/to/config
rm -f mediadepot.db-wal mediadepot.db-shm
cp backups/manual.db mediadepot.db
```

## Upgrade and roll back

Upgrades change the database only when needed, and first save a copy as `backups/schema-….db`. An older version refuses to open a newer database. To go back, install the old image version and restore that copy.

## Forgotten password

1. Turn the login off: add the environment variable `MEDIA_DEPOT_AUTH=none` (in NOMAD: **Manage → Edit**) and restart the app.
2. In **Settings**, set a new user name and password.
3. Remove the variable to turn the login back on.

Media, settings and history are kept. Do this without a long break: while the login is off, everyone on your network can use the app and set the password.

## Interrupted downloads

| Event | Result |
|---|---|
| Connection lost | Tried up to four times in a row, continuing where it stopped, then marked failed. The count starts over whenever more data arrives. |
| Restart or power cut | Paused; choose **Resume all** |
| Drive missing or full | Running downloads pause. Waiting ones start when the drive is back. |
| Source changed the file | Starts over |
| Wrong size or checksum | Discarded and marked failed |

If you reconnect a drive while the container runs, restart the container. Docker does not pass new mounts to running containers by default.

Media Depot never overwrites finished media and deletes it only when you choose **Delete** in the **Library**, a tab of **My Media**. That is permanent. It covers only files listed in the folder's `source.json`, plus the information files (`source.json`, `attribution.txt`, `movie.nfo`) when the last media file goes. While the login is off, deleting is not available. **Cancel** deletes only that download's unfinished file. Unfinished files are in `.media-depot-partial` on the media drive.

## Health and logs

- `/health/live` says whether the app runs. Docker's health check uses it.
- `/health/ready` returns 503 when the database or media drive is unavailable. Use it for monitoring.
- Logs are JSON on standard output, with an `event` code on every line and a `job` ID on download messages. [Troubleshooting](troubleshooting.md) explains the codes. If the app cannot start, the reason is plain text on standard error. The Compose file limits them to 30 MB; elsewhere, set limits in Docker's `daemon.json`.

## Resource use

Measured on 24 December 2026 in a Linux container on a desktop PC, limited to 256 MB and 1 CPU:

| | Target | Measured |
|---|---|---|
| Memory, idle | under 50 MB | 8 MB |
| Memory, two downloads | under 100 MB | 12 MB |
| Highest memory seen, during searches and downloads | under 100 MB | 15 MB |
| Processor, idle | near zero | 0.00% |
| Start until ready | under 2 s | 0.43 s |
| Image size, amd64 | under 50 MB | 15.4 MB |
| Image size, arm64 | under 50 MB | 14.5 MB |

A benchmark on Windows moved and verified a 64 MB file at 319 MB/s using 0.4 MB of memory allocations. In practice your connection or drive is the limit. Low-powered hardware has not been measured. To repeat the benchmark: `go test ./internal/download -run '^$' -bench . -benchtime 5x`.

## Releases

1. Update `CHANGELOG.md` and the versions in `compose.yaml` and `docs/nomad-installation.md`.
2. Push a tag: `git tag v1.0.0 && git push origin v1.0.0`. For a test version, use a tag like `v1.0.0-rc.1`; it is not marked as `latest`.
3. The Release workflow tests, builds for amd64 and arm64, and publishes to GHCR with an SBOM. It refuses to replace an existing version.
4. Set `VERSION` in the `Dockerfile` to the next version with `-dev`, such as `1.1.0-dev`. Local builds show it in the footer; releases show the version from their tag.
5. In a fork, open the package on GitHub after the first release and set **Package settings → Change visibility** to public. NOMAD cannot pull a private image. This repository's package is public already.

Dependabot proposes updates weekly. The image contains no operating system packages, so `govulncheck`, which runs on every change, covers its program code. After a Go security release, update the Go version and publish a new patch version.
