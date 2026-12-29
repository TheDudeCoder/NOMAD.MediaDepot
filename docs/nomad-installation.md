# Install on Project NOMAD

You need NOMAD v1.33 or newer (v1.36.1 or newer recommended) and internet access. **Only a test version, 1.0.0-rc.17, is available so far.**

Installing, setup, downloads and updates work on NOMAD v1.35.3; other parts are still being tested. See [NOMAD_INTEGRATION.md](NOMAD_INTEGRATION.md). NOMAD's own help is in its **Docs**, under Supply Depot: "Bringing your own app".

## 1. Add the app

In NOMAD, open **Supply Depot** and choose **Add Custom App**.

| Field | Value |
|---|---|
| Docker Image | `ghcr.io/thedudecoder/media-depot:1.0.0-rc.17` |
| Display Name | `Media Depot` |
| Category | Media |
| Port Mappings | Container port `8080`, host port as suggested, for example `8600` |
| Volume Mounts | `/opt/project-nomad/storage/media-depot` → `/config` |
| | `/opt/project-nomad/storage/media/media-depot` → `/media` |
| Memory (MB) | `256` |
| CPUs | `1` |

The folders are created for you. If you moved NOMAD's storage, use your new location instead of `/opt/project-nomad/storage`. To save on an external drive, see [below](#use-an-external-drive).

Optional environment variables: `TZ=America/Chicago` sets your time zone, and `MEDIA_DEPOT_AUTH=none` turns the login off.

## 2. Set it up

1. Choose **Open**, or go to `http://` followed by your NOMAD's address and the host port.
2. Create your account right away: until then, anyone on your network could create it. With the login turned off, go to **Settings** instead.
3. Check the free space shown under **Media folder**, then choose **Use this folder**.

Media Depot marks the folder with a small file, `.media-depot-destination`. If the folder is ever missing or replaced, for example because a drive is disconnected, Media Depot notices and writes nothing.

## 3. Connect Jellyfin (optional)

The **Library** tab of **My Media** plays saved files in your browser. For TVs and phones, use Jellyfin. Download something first, so that the folders exist. Then, in Jellyfin, go to **Dashboard → Libraries**:

- For movies, add the folder `/media/media-depot/Movies` to your **Movies** library, or create one with it.
- For audio, add a **Music** library (or **Books** for audiobooks) with the folder `/media/media-depot/Audio`.

Choose these folders, not `/media` or `/media/media-depot` as a whole. Overlapping libraries make Jellyfin hide files. Scan the libraries after each batch of downloads, or let Jellyfin do it on its schedule. Album names come from the audio files, so they can differ from the titles in Media Depot.

## Use an external drive

This needs a terminal, because Linux must connect the drive at the same place after every restart. Add it to `/etc/fstab` by its UUID (shown by `lsblk -f`) with the `nofail` option. For exFAT and NTFS drives, also add `uid=1000,gid=1000`.

Then use a folder on the drive, such as `/mnt/media-drive/media-depot`, for `/media`. NOMAD will warn that it is outside its storage; that is expected. Before you choose **Use this folder**, make sure that the free space fits the drive.

For Jellyfin, open its **Manage → Edit** in NOMAD and add a volume mount from the same folder to `/media-depot`. Its folders are then `/media-depot/Movies` and `/media-depot/Audio`.

## Update, back up, remove

- **Update:** choose **Manage → Edit** and change the version at the end of the Docker Image field. (**Update (pull latest)** only downloads the same version again.) Your account, history and media stay.
- **Back up:** see [operations.md](operations.md#back-up-and-restore).
- **Remove:** **Manage → Delete** leaves the config and media folders in place. Delete the config folder yourself if you no longer want it.

## Problems

| What you see | What to do |
|---|---|
| "The marker file … was not found" | Check that the drive is mounted. If you connected it after the app started, restart the app. |
| "… does not match" | Another drive is connected. If you want to use it from now on, choose it in **Settings**. |
| "… is not writable" or "… not allowed to write to the Movies folder" | The folder belongs to another user. In a terminal, run `sudo chown 1000:1000` followed by its path on the NOMAD computer. |
| A message ends with a code such as (MD3002) | Look it up in [Troubleshooting](troubleshooting.md), which also explains how to get the log and report a problem. |
| You forgot the password | See [operations.md](operations.md#forgotten-password). Reinstalling does not help, because the account is in the config folder. |
| The app keeps restarting | Open **Logs**. Usually the config folder belongs to a user other than root or 1000; use the same command for it. |
| "While the login is off, open Media Depot by its IP address…" | Use the IP address or a name like `nomad.local`, or turn the login back on. |
