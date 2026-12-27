# Immich photo library

Search your self-hosted [Immich](https://immich.app) photo and video library in Persona, read asset metadata and albums, and change favorite status with explicit confirmation.

This is a fresh native Persona Go extension built from Immich's public OpenAPI specification. It contains no Raycast source, assets, branding or runtime.

## Set up

1. Create an Immich API key with asset/album read permission. Favorite updates additionally need asset update permission; other write permissions are unnecessary.
2. In **Settings › Extensions › Immich**, enter the instance URL and API key. For example `https://immich.example.com`; a local instance can use `http://127.0.0.1:2283`. The extension appends `/api` unless it is already present.

Remote instances require HTTPS. URLs must not contain credentials. The key arrives through the encrypted extension-secret flow and is sent only as `x-api-key` to the configured instance. Redirects are not followed, so a media redirect cannot receive the key.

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
