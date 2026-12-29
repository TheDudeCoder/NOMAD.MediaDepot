# Media Depot

*Discover. Download. Enjoy offline.*

Media Depot is a small self-hosted web app that finds video and audio you may legally keep, and saves them in folders that Jellyfin understands. It runs as one container, by itself or as a custom app in [Project NOMAD](https://github.com/Crosstalk-Solutions/project-nomad). It is an independent project, not affiliated with Project NOMAD or Jellyfin.

- Searches the **Internet Archive**, **LibriVox** and the **Library of Congress** by keywords, title, genre, year or rating. No API keys or accounts.
- Marks what you already have in the search results, and never downloads a saved file twice.
- Only offers files whose metadata shows an approved license or a US government publisher, and saves that evidence next to each file.
- Plays what you saved in the browser, or through Jellyfin.
- Pauses, resumes and verifies downloads, also after a power cut.
- Refuses to write anything unless it recognizes your media drive.
- Has NOMAD's Day Ops (light) and Night Ops (dark) themes. Switch at the bottom of any page; each browser remembers its own choice.

> **Check the rights yourself.** Sources often let uploaders choose the license label, and some labels are wrong. Media Depot shows these claims; it does not verify them or give legal advice.

## Install

| | |
|---|---|
| Project NOMAD | [docs/nomad-installation.md](docs/nomad-installation.md) |
| Docker Compose | below |

You need Docker on Linux (amd64 or arm64). Until version 1.0.0 is published, Compose builds the image from this repository.

```bash
# 1. A config folder and a media folder. If they belong to root, Media Depot makes user 1000 their owner.
sudo mkdir -p /srv/media-depot/config /mnt/your-drive/media

# 2. Settings: enter these folders
cp .env.example .env

# 3. Start
docker compose up -d --build
```

Open `http://your-server:8600`, and create your account. Do this right after starting: until then, anyone on your network could create it. Then check the free space it shows and choose **Use this folder**.

## Settings

| Variable | Purpose |
|---|---|
| `MEDIA_DEPOT_DESTINATION_ID` | Optional. Fixes which folder is accepted, instead of choosing it in the app: the file `.media-depot-destination` in it must contain this text. |
| `MEDIA_DEPOT_AUTH` | Optional. `login` (default) or `none`, which lets everyone on your network use the app without signing in. |
| `MEDIA_DEPOT_SETUP_SECRET` | Optional. At least 12 characters. If set, creating the account requires it. |
| `MEDIA_DEPOT_TRUSTED_PROXIES` | Optional. IP addresses or ranges of your HTTPS reverse proxy. |
| `TZ` | Optional. Time zone for dates in the interface, such as `America/Chicago`. |

Batch size, file size, free space to keep, simultaneous downloads, formats and sources are set in the app under **Settings**.

## Where files are saved

The container can reach only the folder you give it as `/media`, so the location is chosen when you install Media Depot, not in the app. To move it, stop Media Depot, move the whole folder including the hidden file `.media-depot-destination`, set the new folder in `.env` (or NOMAD's **Manage → Edit**), and start it again. Video goes to `Movies` and audio to `Audio`.

## Jellyfin

Give Jellyfin the same host folder, then add two libraries and scan them:

- `Movies` as content type **Movies**
- `Audio` as content type **Music**, or **Books** if you mainly save audiobooks

**My Media** has three tabs. **Downloads** shows what is running, waiting, paused or failed, and **History** what was completed or canceled. **Library** lists, searches, filters, sorts and plays saved files in your browser, shows their descriptions and rights, and can delete them. It can also save a copy to the device you are using, with collections as one ZIP file, for example for files your browser cannot play; Media Depot does not convert formats. Use Jellyfin for TVs, phones, playlists and resuming where you stopped.

Internet access is needed only to search and download; saved files and the download history work offline.

## What you will and won't find

- For a movie you know by name, use **More filters → Title contains**. Keywords also search descriptions and tags, which suits subjects like "film noir".
- Many Internet Archive items have no license field. They are visible when you turn off "Only show downloadable titles", but stay blocked.
- Music is blocked, because sources do not state the rights to both composition and recording.
- Few Library of Congress items qualify, because its usual rights statement is not specific to an item. See [docs/provider-capabilities.md](docs/provider-capabilities.md).

## Security

Use Media Depot on a trusted home network, and do not expose it to the internet. Plain HTTP does not encrypt your password; for that, put an HTTPS reverse proxy in front, keep the original `Host` header, and set `MEDIA_DEPOT_TRUSTED_PROXIES`. See [SECURITY.md](SECURITY.md).

## Development

Go 1.27 or newer. There is no other build step.

```bash
go test ./...
docker build -t media-depot:dev . && scripts/smoke-test.sh media-depot:dev
```

To add a source, implement the `Provider` interface in [internal/provider/provider.go](internal/provider/provider.go) and add it to the list in [cmd/media-depot/main.go](cmd/media-depot/main.go).

More: [troubleshooting](docs/troubleshooting.md) · [operations](docs/operations.md) · [status and test results](docs/implementation-status.md) · [NOMAD compatibility](docs/NOMAD_INTEGRATION.md) · [changelog](CHANGELOG.md)

## License

[MIT](LICENSE). The bundled [htmx](https://htmx.org) 2.0.11 is under the Zero-Clause BSD license. The container image has the licenses of all included Go modules in `/licenses`.
