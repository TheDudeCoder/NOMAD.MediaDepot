# NOMAD compatibility

This page records what was verified. For installation steps, see [nomad-installation.md](nomad-installation.md).

**Status: installing, setup, downloads, updates and logs work on NOMAD v1.35.3; the checks marked "Pending" below remain.** Findings come from reading NOMAD's source code. The container was tested with the same options NOMAD sets.

## Versions reviewed

| Release | Commit |
|---|---|
| v1.35.3, the original target | `2d2b6be2167567d8d931dae649bba68723450f2a` |
| v1.36.1, latest stable on 24 December 2026 | `c66fe39048891b07641f2389e5a863dc3fe8f01f` |

Use v1.36.1 or newer. It blocks more system folders and symbolic-link tricks when mounting folders. The container options and form checks Media Depot depends on are the same in both versions.

## Confirmed in the source

| Topic | Behavior | Where (`admin/app/…`, v1.36.1) |
|---|---|---|
| Image | GHCR is trusted. A fixed version avoids the "moving tag" warning. | `services/custom_app_guard.ts`, `evaluateImageReference` |
| Name | "Media Depot" becomes the container `nomad_custom_media_depot`. Names must be unique. | `controllers/system_controller.ts`, `createCustomApp` |
| Host port | 1024 to 65535; suggestions start at 8600 in steps of 10 | `validators/system.ts`; `services/system_service.ts`, `getNextSuggestedCustomPort` |
| Allowed mounts | Absolute paths without a colon. Paths outside NOMAD's storage give a warning that you can override. | `custom_app_guard.ts`, `evaluateBindMounts` |
| Blocked mounts | `/`, system folders such as `/etc`, `/run`, `/usr` and `/root`, the Docker socket, NOMAD's own folder and databases, and links that leave the storage folder | same |
| Environment | `KEY=value` lines, stored as plain text in NOMAD's database | `validators/system.ts`, `envVarSchema` |
| Limits | 1024 MB and 1 CPU by default | `custom_app_guard.ts` |
| Restart | `unless-stopped` | `system_controller.ts`, `buildCustomContainerConfig` |
| Not available in the form | User, read-only file system, capabilities, networks | same |
| Updates | A new version is installed by editing the image version; NOMAD offers automatic updates only for its own catalog apps. The new container must become healthy within 30 seconds, or NOMAD restores the old one | `services/docker_service.ts`, `recreateCustomAppContainer`, `_awaitContainerReady` |
| Delete | Removes the container and optionally the image. Mounted folders stay. | `docker_service.ts`, `removeCustomAppContainer` |
| Jellyfin | Uses NOMAD's `storage/media` folder as `/media`. Installing it creates `Movies`, `TV Shows`, `Music` and `Photos` there, owned by root. | `admin/database/seeders/service_seeder.ts`; `docker_service.ts`, `_runPreinstallActions__Jellyfin` |

## What this means for Media Depot

- The form cannot set a user, and Docker creates missing folders for root. The container therefore starts as root, takes over its folders and switches to user 1000 before doing anything else.
- The health check tests only whether the app answers. A missing drive or internet outage therefore cannot cause a rollback. `/health/ready` reports drive problems separately.
- Docker also creates a folder when a drive is not connected. The marker file, made when the user chooses the folder, is what stops downloads from landing there.
- A NOMAD rollback restores the old program, not the old database. Media Depot backs up its database before changing its structure, and an older version refuses to open a newer database.

## Test matrix

| Check | Docker, amd64 | Docker, arm64 | NOMAD v1.35.3 | NOMAD v1.36.1 |
|---|---|---|---|---|
| Takes over two folders owned by root, then runs as user 1000 | Passed | Passed | Pending | Pending |
| Setup, sign-in, health check | Passed | Passed | Passed | Pending |
| Data survives a new container | Passed | Passed | Passed | Pending |
| Leaves an unrecognized drive empty | Passed | Passed | Pending | Pending |
| Live search and download | Passed | Not run | Passed | Pending |
| Kill during download, then resume | Passed | Not run | Pending | Pending |
| Install form, tile, account setup | n/a | n/a | Passed | Pending |
| Logs | n/a | n/a | Passed | Pending |
| Stats | n/a | n/a | Pending | Pending |
| Update to a new version | n/a | n/a | Passed | Pending |
| Delete and reinstall | n/a | n/a | Pending | Pending |
| Jellyfin shows the files | Audio passed, movies not run | Not run | Pending | Pending |

## Finishing the test on a NOMAD system

Use a spare NOMAD and an empty test folder, not your real library.

1. Install by following [nomad-installation.md](nomad-installation.md), then open the app from its tile and complete setup.
2. Download one short LibriVox chapter. Check that **Logs** and **Stats** work in the **Manage** menu.
3. Scan the library in Jellyfin and play the chapter.
4. Stop and start the app, then use **Edit** to change the memory limit. Your account and history should remain.
5. Rename the marker file. **Settings** in Media Depot should say "Not ready", and nothing new should appear in the folder. Rename it back.
6. Delete the app in the **Manage** menu. The config and media folders should remain. Reinstall with the same folders and sign in with the same account.
