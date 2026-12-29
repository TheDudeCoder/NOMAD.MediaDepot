# Draft: Media Depot in the NOMAD catalog

Not submitted. NOMAD's contribution guide asks for an issue before larger changes, and the repository owner must approve first.

- **What it does:** finds openly licensed and public-domain video and audio, and saves them for Jellyfin.
- **Offline use:** saved media and history work offline; searching and downloading need internet.
- **Container:** one image for amd64 and arm64, about 15 MB, port 8080, switches to user 1000 at the start, no extra services.
- **Mounts:** its own config folder, and its own folder inside `storage/media`, which Jellyfin already reads.
- **Resources:** measured at 8 to 15 MB of memory; a 256 MB limit is generous.
- **Updates:** semantic versions, with a database backup before structural changes.

Before proposing: complete the pending NOMAD tests in [NOMAD_INTEGRATION.md](NOMAD_INTEGRATION.md) and publish version 1.0.0.
