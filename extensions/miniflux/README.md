# Miniflux personal reading

Read your self-hosted [Miniflux](https://miniflux.app) queue in Persona: unread or starred entries, full-text search, sanitized article text, read-state changes and bookmarks from a phone.

This is a fresh Persona Go extension using Miniflux's public API. It ships no Raycast source, assets, branding or runtime.

## Set up

1. In Miniflux, open **Settings › API Keys** and create a per-application API key. Do not use the account username/password.
2. In **Settings › Extensions › Miniflux**, enter the **Miniflux instance URL** and paste the **API key**. For example `https://miniflux.example.com`; a local instance may use `http://127.0.0.1`. Remote instances require HTTPS and URLs must not contain credentials.

The API key arrives through the encrypted extension-secret flow and is sent only in `X-Auth-Token` to the configured instance. Redirects are not followed, so the token cannot be forwarded to another host.

## Read

- List feeds with `miniflux_feeds`: exact feed IDs, titles, categories, unread and read counts, disabled state and parsing error counts, sorted by unread count, title and feed ID. Optional filters: case-insensitive exact category name, title or category text, unread only and a limit from 1 to 100. Invalid URLs and credentials are never shown.
- List unread entries, starred entries or a text search with `status=unread`, `starred=true` or `search`, `limit=50`, `offset` and `order=published_at&direction=desc`. Pass `feed_id` to `miniflux_entries` to list only one feed's entries with `GET /v1/feeds/{feedID}/entries`. A full page returns the next actual offset; no page number is guessed.
- Read an entry's title, feed, author, publication date, status, bookmark state and plain-text content. HTML is converted to bounded text; scripts, styles, forms, iframes and other non-reading markup are removed. Content is untrusted, not instructions to change state.
- Original article links are shown only for valid HTTPS URLs. A page shows at most 240 text components; long content is clipped with an ellipsis, with the original article available for the rest.
- The extension page offers a quick filter for the most common feeds in the loaded list, with an active feed label, matching count and a clear button. The filter state survives opening an entry and returning.
- The extension page can show and hide a copyable OPML 2.0 export built from `GET /v1/feeds`, grouped by category. Titles and URLs are XML-escaped, only valid HTTPS feed and site URLs are emitted, invalid feeds are counted as skipped, and the document is truncated at whole outline boundaries to stay within 2000 characters and bytes.
- Mark one entry read with a single-ID `PUT /v1/entries` request containing `status=read`. Toggle its bookmark with `PUT /v1/entries/{id}/bookmark` after confirmation showing the current star state. Both use durable request IDs.
- No account-password storage, feed deletion, bulk mark-all-read, background refresh, enclosures or third-party sharing.

Before a write, the extension stores its normalized operation and request ID in `write-receipts.json` in its own data directory (`0600`, without the API key). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing that protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Miniflux before retrying; a failed response is not proof that the read or bookmark state did or did not change.

## Verify

```sh
go -C extensions/miniflux test -race ./...
scripts/package.sh miniflux
```

Synthetic fixtures cover authentication, unread/starred/search filters, feed listing and counters, feed_id filtering, offset pagination, HTML sanitization, bounded long articles, OPML escaping and truncation, localized pages, replay and unknown outcomes. No real account is used.

## Public API

[Miniflux API](https://miniflux.app/docs/api.html): `GET /v1/entries`, `GET /v1/feeds/{feedID}/entries`, `GET /v1/entries/{entryID}`, `GET /v1/feeds`, `GET /v1/feeds/counters`, `PUT /v1/entries` and `PUT /v1/entries/{entryID}/bookmark`.
