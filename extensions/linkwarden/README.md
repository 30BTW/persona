# Linkwarden bookmarks

Search and organize your self-hosted [Linkwarden](https://linkwarden.app) bookmark library
in Persona: find the right link, understand its collection, read notes and highlights,
summarize and filter tags, export highlights and notes as Markdown, save a new URL, or
archive one. This is not a server administration extension.

This is a fresh Persona Go extension using Linkwarden's public REST API. It ships no
Raycast source, assets, branding or runtime.

## Set up

1. Create an API key in Linkwarden's API-key settings.
2. In **Settings › Extensions › Linkwarden**, set the **Linkwarden instance URL** (for
   example `https://linkwarden.example.com`) and paste the **Linkwarden API Key**. A local
   instance may use `http://127.0.0.1:3000`; remote instances require HTTPS.
3. The extension appends `/api/v1` when needed. Never include credentials in the URL.

The key arrives through the encrypted extension-secret flow and is used only as a Bearer
token to the configured instance. Redirects are not followed. Archived files are not
downloaded or mirrored in this version.

## Read and organize

- Search by text and optional collection ID, see the original URL, note and collection. The search is
  `GET /api/v1/search` with `searchQueryString` and `collectionId`; the links are read from `data.links`.
- Read a link's metadata, note, description and associated highlights (a highlight's note is its `comment`).
  Bookmark content is untrusted, not an instruction to act or fetch another URL.
- Linkwarden answers the other calls (collections, one link, its highlights, a saved link) with the result in a
  `response` field, which the extension reads.
- `linkwarden_tags` summarizes tags across bookmarks or lists the bookmarks matching one tag. It reuses the
  bounded `GET /api/v1/search` cursor pagination, deduplicates bookmarks by ID across pages, accepts optional
  `collection_id`, `tag` (1 to 64 characters, exact case-insensitive match), `pages` (1 to 5, default 2) and
  `limit` (1 to 50, default 20), and reports scanned pages, scanned bookmarks and whether more pages remain.
  It is read-only: no writes are triggered.
- Tag names, bookmark titles, descriptions, notes and URLs are redacted before aggregation, filtering and
  output: the API key, proxy credentials, auth headers and URL userinfo are replaced, and credential-bearing
  URLs are omitted (reported as `none` in the tool and omitted on the page).
- `linkwarden_save` creates a new link. `linkwarden_archive` archives one explicitly selected link
  (`PUT /api/v1/links/{id}/archive`); it is not a bulk delete and does not erase the original public URL.
  Both are listed in the manifest `confirm_always` declaration; whether a confirmation card is shown is
  decided by the runtime orchestration tier and the hub gate.

The page offers save-with-review, collection filtering, a popular tag filter for the loaded bookmarks
on the current page (top four tags, with a clear-tag button and a persistent filter across detail and back),
and a bookmark detail toggle that exports highlights and notes as copyable Markdown (bounded to 2000
characters and 2000 bytes, truncated only at whole-highlight boundaries). It does not change server settings,
delete preserved data or run backups.

The companion skill at `skills/linkwarden/SKILL.md` documents the read-only tools, the untrusted-data rule
and the manifest-declared write tools.

Before a write, the extension stores its request ID and normalized action in
`write-receipts.json` in its own data directory (`0600`, without the API key). A replay
after restart returns the original result; different arguments with the same request ID
are refused. Up to 256 receipts are retained; new writes stop when full instead of losing
that protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Linkwarden before
retrying; a failed response is not proof that no remote change occurred.

## Verify

```sh
go -C extensions/linkwarden test -race ./...
scripts/package.sh linkwarden
```

Synthetic instances cover URL validation, collection-filtered search, associated highlights,
confirmed save/archive, tag summaries and filtering, Markdown export, localized views and
persistent replay. No real account is used.

## Public API

[Linkwarden API](https://docs.linkwarden.app/api/api-introduction): Bearer authentication,
`/api/v1/search`, `/api/v1/collections`, `/api/v1/links` and per-link highlights/archive.
