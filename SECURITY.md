# Security

Report problems privately through **Security → Report a vulnerability** on the GitHub repository, not in a public issue. Only the latest release gets fixes.

## What Media Depot protects against

| Risk | Protection |
|---|---|
| Password guessing | bcrypt, and a five-minute block per address after five failures, also when guesses are sent all at once |
| Stolen database | Only Media Depot's own user can read the database and its backups. The password and session tokens are stored only as hashes. |
| Malicious websites | `SameSite=Strict` cookies, cross-origin checks, and a strict content security policy. With the login off, only IP addresses, local names and trusted proxies are accepted. |
| Hostile metadata | Shown as plain text; file names are rebuilt from safe characters |
| Requests to internal systems | HTTPS only, to each source's own domains, checked on every redirect; private addresses are refused after name resolution |
| Playing or deleting other files | Only files that Media Depot recorded in the folder's `source.json` can be played or deleted |
| Files outside the media folder | All access goes through a directory handle that cannot leave it, and links are refused |
| Wrong or missing drive | Nothing is written without the marker file made when you chose the folder |

Docker creates mounted folders for root, so the container starts as root. Before it opens the database or any network connection, the program makes user 1000 the owner of its config folder, its media folder and the `Movies` and `Audio` folders in it, if root owns them, and permanently switches to user 1000. It then has no special rights. To avoid root entirely, prepare the folders yourself and start the container as user `1000:1000`.

The container holds only the program, licenses and TLS certificates. It does not need the Docker socket.

## Limits

- It is made for a trusted home network, not the public internet.
- On a new installation, the first visitor creates the administrator account. Create yours right away, or set `MEDIA_DEPOT_SETUP_SECRET` so that only someone who knows it can.
- Any password is accepted; a bar shows roughly how strong it is. Someone on your network who guesses a weak one can delete saved media and change settings.
- With `MEDIA_DEPOT_AUTH=none`, everyone who can reach the app can search, download, cancel downloads, play saved files, change settings and set a new password. Deleting saved files is not available then.
- Without an HTTPS proxy, passwords and cookies cross your network unencrypted.
- Thumbnails load directly from the sources, so they can see your browser's IP address.
- The marker file guards against accidents. It does not prove a drive's identity.
