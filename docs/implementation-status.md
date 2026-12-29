# Implementation status

Last updated 28 December 2026. Test versions up to 1.0.0-rc.17 are published; 1.0.0 is not. Written in Go; an earlier .NET start was replaced and exists only in the first commit.

## Done

- Three sources behind one interface, with rights checks
- Search by keywords, title, genre, year, rating and reviews; titles already in the library are marked and can be hidden
- Persistent queue: pause, resume, retry, cancel, crash recovery, limits
- Media folder choice in the app, media drive protection, Jellyfin layout, metadata files
- Account setup, optional no-login mode, sessions, throttling, cross-site protection
- Library: search that shows only matching files, a filter for movies or audio, sorting by source, date added, name, genre, creator or year, movie and audio labels, saved details, playing, saving a copy (collections as one ZIP file), deleting
- Downloads and History: one row per title that opens to show its files, buttons for a title or for everything, and retrying canceled titles
- Discover, My Media (Library, Downloads and History) and Settings pages for desktop and phone, with Day Ops and Night Ops themes
- Container, smoke test, CI and release workflows, documentation

## Test results

| Check | Result |
|---|---|
| `gofmt`, `go vet`, `go test`, `go test -race` | Pass on Linux; download tests repeated five times with the race detector |
| `govulncheck` | No vulnerabilities found |
| Container smoke test | Pass on amd64 and arm64, both on native GitHub runners |
| Compose file | Pass: starts healthy, second result page, database backup, refuses a missing folder on Linux |
| Browser test in Chromium against live sources | Pass: setup, search, review, download, phone layout |
| Browser test in Edge with sample files | Pass: library search, details, deleting, phone layout; a movie and audio played and skipped ahead |
| Browser test in Edge against live sources, rc.10 and rc.11 | Pass: title search, marking and hiding saved titles, saved files cannot be chosen again, phone layout |
| Password strength bar in Edge, Firefox and WebKit | Pass |
| Redesigned pages in Edge, Firefox and WebKit, 280 to 1500 pixels wide | Pass: menu and filters; both themes in Edge; search, download and Library at phone sizes in Edge and WebKit |
| My Media with sample data, including a title with 495 files | Pass: the buttons for titles, Pause all and Clear history in Edge; layout and player in Edge, Firefox and WebKit, 320 to 1500 pixels wide. Not tested with a live download |
| Movie player at six phone sizes and two computer sizes in Edge, Firefox and WebKit | Pass: the movie and its buttons fit the screen; Back, Close and full screen work. Not tested on a real phone |
| Log and error codes: folder not writable and marker file missing, in a Linux container | Pass: same code on screen and in the log, with the cause, logged once |
| Search of the git history and published programs for personal data and secrets | None found on 27 December 2026 |
| Container killed during a live download | Resumed at byte 1,785,368; checksums matched |

The browser tests were run by hand and are not part of CI.

## Pending

- The remaining checks on a real NOMAD, following [NOMAD_INTEGRATION.md](NOMAD_INTEGRATION.md#finishing-the-test-on-a-nomad-system)
- Jellyfin scanning and playing saved movies, and playback on a real NOMAD; saved audio was found and streamed by Jellyfin 10.11.11 on a PC
- Playing saved files on an iPhone; the WebKit test browser on Windows could not play an MP3
- Physically unplugging a drive; tests simulate it by removing the marker file
- Low-powered hardware, such as a Raspberry Pi
- A live Library of Congress download; its files were tested with fixtures only
- The first final release, 1.0.0

## Decisions

- **Library of Congress:** downloads need a federal agency as the only publisher, or an approved license.
- **LibriVox search** uses the Internet Archive's index of LibriVox's collection, because LibriVox's own search is too limited.
- **Same item in two sources:** LibriVox recordings appear under LibriVox when both are searched. A file is downloaded once, whichever source it came through.
- **Titles already in the library** are marked in search results and can be hidden. Saved files cannot be chosen again; there is no "Replace", because finished media is never overwritten. To replace a damaged file, delete it in the Library first.
- **Title search** puts exact titles first, then the most downloaded, because the Internet Archive's own relevance order hides well-known movies.
- **Interrupted downloads** stay paused after a restart until the user resumes them.
- **Wording:** Discover says "Video", because not every video is a movie. My Media says "Movies", because the files go to the Movies library of Jellyfin.
- **Library** plays saved files without converting them and leaves playlists, resuming and TV apps to Jellyfin. Deleting needs the login.
- **Genre** in the Library comes from a fixed list of common genres, matched against the subjects the source supplied. A title is listed once, under the most telling match; without a match it is under "Genre not known".
- **Login** is on by default and can be turned off. New installations let the first visitor create the account; a setup secret is optional.
- **Passwords** can be anything up to 72 characters. A bar shows the strength, but the choice is the user's.
- **Starting as root:** only to take over folders that Docker created for root, so that installing needs no terminal. The program then switches to user 1000 for good.
- **Posters** are not saved. Saving them, for the Library and Jellyfin, is an idea for after 1.0.0.
