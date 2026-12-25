# Security

Report problems privately through **Security → Report a vulnerability** on the GitHub repository, not in a public issue. Only the latest release gets fixes.

## What Media Depot protects against

| Risk | Protection |
|---|---|
| Password guessing | bcrypt, and a five-minute block per address after five failures |
| Stolen database | Session tokens are stored only as hashes |
| Malicious websites | `SameSite=Strict` cookies, cross-origin checks, and a strict content security policy. With the login off, only IP addresses, local names and trusted proxies are accepted. |
| Hostile metadata | Shown as plain text; file names are rebuilt from safe characters |
| Requests to internal systems | HTTPS only, to each source's own domains, checked on every redirect; private addresses are refused after name resolution |
| Files outside the media folder | All access goes through a directory handle that cannot leave it, and links are refused |
| Wrong or missing drive | Nothing is written without the matching marker file |

The container runs as user 1000 and holds only the program and TLS certificates. It needs no privileges or Docker socket.

## Limits

- It is made for a trusted home network, not the public internet.
- On a new installation, the first visitor creates the administrator account. Create yours right away, or set `MEDIA_DEPOT_SETUP_SECRET` so that only someone who knows it can.
- With `MEDIA_DEPOT_AUTH=none`, everyone who can reach the app can search, download, cancel downloads and change settings.
- Without an HTTPS proxy, passwords and cookies cross your network unencrypted.
- Thumbnails load directly from the sources, so they can see your browser's IP address.
- The marker file guards against accidents. It does not prove a drive's identity.
