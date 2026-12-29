# Sources: what they offer and how rights are checked

Checked against the live services on 24 December 2026, and the title filter on 27 December 2026.

| | Internet Archive | LibriVox | Library of Congress |
|---|---|---|---|
| Media | Video, audio | Audiobooks | Video, audio |
| Search | `advancedsearch.php` | The Archive's index of the `librivoxaudio` collection | `film-and-videos` and `audio` in the loc.gov JSON API |
| Item details | `/metadata/{id}` | The same, plus LibriVox's `api/feed/audiobooks` | `/item/{id}/?fo=json` |
| Title filter | Words in the title; a year may match the year instead | Same | Added to the keywords, then checked in the results |
| Genre filter | Subject tags | Subject tags | Added to the keywords |
| Year filter | Entered by uploader, often missing | Year of the recording | Catalog date |
| Ratings, reviews | 0 to 5 stars, review count | Same | None |
| Sort by rating, popularity | Yes | Yes | No, falls back to relevance |
| Checksum | SHA-1 | SHA-1 | None; size is checked |
| Resume | Range requests with ETag | Same | If the server supports it |
| Our request limit | 2 per second after a burst of 8 | Same | 1 per 3 seconds after a burst of 10 |

Documentation: [Internet Archive](https://archive.org/developers/), [loc.gov](https://www.loc.gov/apis/), [LibriVox](https://librivox.org/api/info), [Jellyfin movie folders](https://jellyfin.org/docs/general/server/media/movies/).

## Rights rules

A file can be downloaded only if one of these holds. Everything else is blocked.

1. **Approved license.** The item names exactly one license, and it is CC0, the Public Domain Mark, Creative Commons' older public domain dedication, CC BY or CC BY-SA. The address must match exactly; look-alikes, NC and ND licenses fail.
2. **US government work** (Library of Congress only). Every publisher in the item's own catalog record is a listed federal agency.

An item is also blocked if its rights text contradicts the license, if the source restricts access, or if it looks like music. A file's own rights, if stated, must pass as well.

Rights are checked in search results, when you review a selection, and again from fresh data before each download starts or resumes. When a batch is queued, data up to two minutes old may be used.

## Known limits

- **Wrong labels exist.** A test search for public-domain film noir returned *Laura* (1944), whose copyright was renewed, and a 1995 film marked CC0. Public-domain claims for works dated 1964 or later get a warning. Older wrong claims cannot be detected.
- **Unlicensed items.** In sample searches, 1,691 items were tagged film noir and 270 had a license; for old-time radio it was 2,171 of 7,584.
- **Relevance.** The Archive's own order is poor: a search for "Impact" did not show the 1949 movie among the first 24 results. A title search is therefore ordered by downloads, with exact titles first on each page, unless another order is chosen.
- **LibriVox search.** LibriVox's own title search matches only the start of a title, and its genre search returned a server error. That is why the Archive's index is used. If the LibriVox catalog is down, chapter and reader names fall back to the Archive's.
- **Library of Congress.** Its usual text says it is "not aware" of restrictions for the "vast majority" of a collection, and that assessment is the user's responsibility. This is stored but not accepted as permission. One live search for "agriculture" checked 48 items and offered 1. Searches can take 20 seconds.
- **Paging.** The Archive stops at 10,000 results. Counts are the source's own, and sorting applies per source, not across sources.
- **Artwork.** Thumbnails are shown while browsing but not saved. Jellyfin can create or fetch its own.
