# Install on Project NOMAD

You need NOMAD v1.33 or newer (v1.36.1 or newer recommended), a terminal on the NOMAD computer, and the published Media Depot image. **The image is not published yet**, so step 3 will work only after the first release.

These steps follow NOMAD's source code but have not been tried on a real NOMAD yet. See [NOMAD_INTEGRATION.md](NOMAD_INTEGRATION.md).

## 1. Choose the media folder

Media Depot gets a folder of its own. Inside it, films go to `Movies` and everything else to `Audio`.

**Simplest: inside NOMAD's media folder.** NOMAD's Jellyfin can already read it, and NOMAD shows no warning.

```bash
MEDIA=/opt/project-nomad/storage/media/media-depot
```

If you moved NOMAD's storage, use your new location here and below.

**Or on an external drive**, for example `/mnt/media-drive/media-depot`. The drive must be mounted at the same place after every restart, so add it to `/etc/fstab` by its UUID (shown by `lsblk -f`) with the `nofail` option. NOMAD will warn that the folder is outside its storage; that is expected.

```bash
MEDIA=/mnt/media-drive/media-depot
```

## 2. Prepare the folders

For an external drive, first make sure that it is connected: `findmnt /mnt/media-drive` must show it. Media Depot runs as user 1000 and needs to write to both folders.

```bash
CONFIG=/opt/project-nomad/storage/media-depot
sudo mkdir -p "$CONFIG" "$MEDIA"
sudo chown 1000:1000 "$CONFIG" "$MEDIA"
echo "my-media-drive" | sudo tee "$MEDIA/.media-depot-destination"
```

exFAT and NTFS drives ignore `chown`. Mount them with `uid=1000,gid=1000` instead.

The marker file lets Media Depot recognize the drive. If the drive is missing, the file is too, and nothing gets written to your boot drive by mistake.

## 3. Add the app

In NOMAD, open **Supply Depot** and choose **Add Custom App**.

| Field | Value |
|---|---|
| Docker Image | `ghcr.io/thedudecoder/media-depot:1.0.0` |
| Display Name | `Media Depot` |
| Category | Media |
| Port Mappings | Container port `8080`, host port as suggested, for example `8600` |
| Volume Mounts | `/opt/project-nomad/storage/media-depot` → `/config` |
| | your media folder from step 1, such as `/opt/project-nomad/storage/media/media-depot` → `/media` |
| Environment Variables | `MEDIA_DEPOT_DESTINATION_ID=my-media-drive` |
| | `TZ=America/Chicago` (optional, your time zone) |
| | `MEDIA_DEPOT_AUTH=none` (optional, turns the login off) |
| Memory (MB) | `256` |
| CPUs | `1` |

Install it, then choose **Open**. Create your account right away: until then, anyone on your network could create it. With the login turned off, there is no account and the app opens directly.

From another device, open `http://` followed by your NOMAD's address and the host port.

## 4. Connect Jellyfin

Download something first, so that the folders exist. Then, in Jellyfin, go to **Dashboard → Libraries**:

- For films, add the folder `/media/media-depot/Movies` to your **Movies** library, or create one with it.
- For audio, add a **Music** library (or **Books** for audiobooks) with the folder `/media/media-depot/Audio`.

Choose these folders, not `/media` or `/media/media-depot` as a whole. Overlapping libraries make Jellyfin hide files.

For an external drive, first open Jellyfin's **Manage → Edit** in NOMAD and add a volume mount from your media folder to `/media-depot`. The folders are then `/media-depot/Movies` and `/media-depot/Audio`.

Scan the libraries after each batch of downloads, or let Jellyfin do it on its schedule.

## Update, back up, remove

- **Update:** choose **Manage → Edit** and change the version at the end of the Docker Image field. (**Update (pull latest)** only downloads the same version again.) Your account, history and media stay.
- **Back up:** see [operations.md](operations.md#back-up-and-restore).
- **Remove:** **Manage → Delete** leaves the config and media folders in place. Delete the config folder yourself if you no longer want it.

## Problems

| What you see | What to do |
|---|---|
| "The marker file … was not found" | Check that the drive is mounted. If you connected it after the app started, restart the app. |
| "… does not match" | The text in the file and `MEDIA_DEPOT_DESTINATION_ID` must be the same. |
| "… is not writable" or "… not allowed to write to the Movies folder" | Repeat the `chown` command from step 2. |
| The app keeps restarting | Open **Logs**. Usually the config folder is not writable by user 1000. |
| "While the login is off, open Media Depot by its IP address…" | Use the IP address or a name like `nomad.local`, or turn the login back on. |
