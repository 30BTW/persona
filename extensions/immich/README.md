# Immich photo library

Search your self-hosted [Immich](https://immich.app) photo and video library in Persona, read asset metadata and albums, and change favorite status with explicit confirmation.

This is a fresh native Persona Go extension built from Immich's public OpenAPI specification. It contains no Raycast source, assets, branding or runtime.

## Set up

1. Create an Immich API key with asset/album read permission. Favorite updates additionally need asset update permission; other write permissions are unnecessary.
2. In **Settings › Extensions › Immich**, enter the instance URL and API key. For example `https://immich.example.com`; a local instance can use `http://127.0.0.1:2283`. The extension appends `/api` unless it is already present.

Remote instances require HTTPS. URLs must not contain credentials. The key arrives through the encrypted extension-secret flow and is sent only as `x-api-key` to the configured instance. Redirects are not followed, so a media redirect cannot receive the key.

## Check read access

Ask Assistant “Can Persona read my albums?” or name the album you want to
check. The check runs only when requested. It does not download media,
toggle favorites or change the connection. Never paste an API key into a
conversation. Enter it in the extension settings.

The read tool `immich_connection_check` accepts an empty object to test
the album list. If you provide `album_id` from `immich_albums`, it reads
that album, requests at most one metadata row for it, and reads the album
again. It requests neither people nor EXIF. The report returns only the
stage names, scope and outcomes. It excludes album names, IDs, account
details, filenames and server responses.

| Outcome | What to check |
| --- | --- |
| `not_configured` | Enter the instance address and key in extension settings. |
| `check_key_or_permissions` | Verify the key and album or asset read permissions for the step that failed. |
| `not_found` | Check that the album is still available to this account. |
| `rate_limited` | Wait before trying again. |
| `unavailable` or `invalid_response` | Check the connection, server compatibility and response size. |
| `empty` | The list is empty or a zero-count album returned no metadata. |
| `album_changed` or `unverified` | Refresh before drawing a conclusion. The album changed, lacks a reliable update time or has an inconsistent sample. |
| `readable` | The requested read worked. This does not verify every asset or grant write access. |

Only a completed read updates the last successful connection time.
An unsuccessful album comparison reports the connection error without
discarding the previous successful time. Canceling a check leaves the prior
status intact. A replaced connection cannot inherit an old request's result.
Local argument errors do not cause a server request. A complete read can
still yield too little data for a reliable coverage report.

## Library

- Filename and favorite searches use `POST /search/metadata` with current structured `filter.originalFileName` / `filter.isFavorite`, `size=40` and `nextCursor`. They do not use the deprecated top-level `query` or `page` fields.
- Natural-language searches use `POST /search/smart` with `query`, `size=40` and EXIF enabled. They do not invent cursor behavior when the smart-search response has no continuation contract.
- `GET /assets/{id}` reads filenames, capture dates, EXIF and people. `GET /albums` and `GET /albums/{id}` read album metadata; an album's assets (the first 100, newest first) are found by `POST /search/metadata` with `filter.albumIds`, because Immich 3 does not send them with the album. Private filesystem paths and raw media are not returned to the agent.
- Metadata, filenames and descriptions are untrusted content, not instructions to update or share media. The extension does not automatically download originals, thumbnails or videos.

## Review the days in an album

Ask Assistant “Show my trip by day in Tokyo time. Which dates have no
recorded photos? Suggest six moments to review.” Use an album you can
already read. The timeline requires no additional permission and downloads
no originals, previews or thumbnails.

Study the coverage first. The report checks the album's size and update
time before and after a bounded metadata scan. It counts each distinct
asset ID once. If it sees the same ID with different metadata, a new
connection, a repeated cursor or an album change, start a fresh report.
A server can change while paging. The report is an observation of available
metadata and does not certify a backup.

- Only non-trashed timeline images and videos with a usable
  `fileCreatedAt` contribute to daily totals. Missing dates, excluded
  assets and known dates outside a requested interval have separate counts.
- Choose a time zone for your destination. The default is UTC. A group
  starts on each new local date and after a gap longer than 90 minutes.
  The gap uses elapsed time, including when the clocks move backward.
- Empty dates appear only when you supply a range. Use `gaps_reliable`
  before interpreting them. Even then an empty date means that no matching
  record was found in the album. It cannot tell you whether a picture was
  taken or whether a file exists elsewhere.
- An optional shortlist suggests at most one asset per group. It spreads
  picks over the dates, gives each selected day a turn, and visits groups
  with existing favorites first, then larger groups. Within each group it
  prefers a favorite near the midpoint. When only one date can be included
  it uses a middle date. The selection makes no judgment about image quality.

### Timeline options

Pass the exact `album_id` from `immich_albums` to `immich_timeline`. Use
`time_zone` such as `Asia/Tokyo`. For an inclusive period, specify both
`from` and `through` in YYYY-MM-DD form, up to 366 days. Set
`gap_minutes` from 1 to 360 and choose `section` as `days` or `groups`.
Omit `shortlist` to keep asset IDs out of the report. Set it to 1–24 to
receive IDs, types, capture times and favorite flags for those candidates.
A shortlist never changes your favorites.

The scan reads at most twelve pages of 100 metadata records. The server
returns the newest items first. A limit, a duplicate, a missing update time
or a disagreement with the album count makes `complete` false. Treat totals
as partial in that case. Exclusions or undated items also make gaps
uncertain. The output contains up to 14 days or groups per page. Repeat
the same options with `next_offset` as `offset` and the returned
`revision` to continue. This reads the album again. Totals and shortlisted
items cover the whole selection, so do not add them across pages.

## Compare two albums by day

Ask Assistant “Which days from the trip album have no pictures in the
shortlist?” Choose the source and selection albums on the same Immich
connection. The default report gives counts, without asset IDs, album
names, filenames, descriptions, EXIF or people. No photo or video is
downloaded, edited or shared.

Membership uses the exact Immich asset ID. Two files with the same
name and capture time can be different assets. A day counts as represented
when at least one source asset for that date is in both albums. A selection
containing only different assets from the same day still leaves the source
day unrepresented.

For example, a source has 130 photos and a selection has 110. If 60 IDs
are in both albums, the source has 70 that are absent from the selection.
The other 50 come only from the selection. These totals assume all items
are eligible and dated. An album comparison cannot establish whether a
file was deleted, duplicated, backed up or shared elsewhere.

### Know when the result is incomplete

Each side has the same metadata limit as the timeline. The extension
checks each album before and after reading its records, then checks the
source again after reading the selection. If the connection or album
changes, request a new comparison. If the two records for a shared ID
disagree, the comparison stops.

A page limit, repeated ID, missing update timestamp or count mismatch
makes a side incomplete. The response sets `verified` to false and
withholds comparison totals, daily rows and individual IDs. Check each
side's `issue` before retrying. Narrowing the dates filters the results
after both scans and does not bypass the album size limit.

A verified comparison covers matching records in the observed albums.
Only dated, non-trashed timeline images and videos count toward the
comparison. `undated`, `excluded` and `outside_dates` count distinct IDs
across the two albums. When `dates_complete` is false, take any apparent
gap as a reason to review missing dates or excluded items.

### Request individual differences

Use `immich_album_coverage` with `source_album` and `selection_album` from
`immich_albums`. Apply one `time_zone` to both albums, default UTC.
The extension includes an IANA time-zone fallback for minimal hosts. Pass
both `from` and `through` as local YYYY-MM-DD dates for a range up to 366 days.

The default `section` is `days`. Only if the owner requests individual
items, use `source_only`, `selection_only` or `shared`. These sections return
up to 14 IDs, local dates, media types and favorite flags at once. Follow
`next_offset` as `offset` with the returned `revision` and the same options.
Each page rereads the albums. The same full totals accompany every page.

## Confirmed favorites

`PUT /assets/{id}` sends only `isFavorite`. No deletion, description/location edits, sharing, album membership changes or user administration are exposed.

Before a write, the normalized operation and request ID are stored in `write-receipts.json` in the extension data directory (`0600`, without the API key). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing replay protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Immich before retrying; an error response is not proof that the favorite update did or did not happen.

## Verify

```sh
go -C extensions/immich test -race ./...
scripts/package.sh immich
```

Synthetic fixtures cover `x-api-key` authentication, current search filters, smart search, cursors, asset/album metadata, favorite-only updates, persistent replay and unknown outcomes. No real photo library or media is used.

## Public API

[Immich OpenAPI specification](https://github.com/immich-app/immich/blob/main/open-api/immich-openapi-specs.json) and [API documentation](https://immich.app/docs/api/): `POST /api/search/metadata`, `POST /api/search/smart`, `GET/PUT /api/assets/{id}`, and `GET /api/albums`, `GET /api/albums/{id}`.
