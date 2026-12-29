# GoodLinks local reading

Read your local [GoodLinks](https://goodlinks.app) library in Persona: unread/starred links, full-library search, cached plaintext articles, highlights and notes, tag summaries and tag-filtered lists, page tag filtering, one-tap Markdown highlight export, read-state changes and stars from a phone through the configured local API.

This is a fresh Persona Go extension using GoodLinks 3.2+'s documented local API. It ships no Raycast source, assets, branding or runtime, and does not control the desktop app through URL schemes.

## Set up

1. In GoodLinks settings, enable the local API and copy the API token.
2. In **Settings › Extensions › GoodLinks**, paste the **API token**. The default API address is `http://127.0.0.1:9428`. Only `127.0.0.1`, `localhost` and `::1` are accepted; the extension does not expose the local library to another host.

The token arrives through the encrypted extension-secret flow and is sent only as a Bearer token to the loopback API. Redirects are not followed.

## Read

- Browse unread/starred lists or search across the local library with `limit=50`, `offset` and `hasMore` pagination. Read exact link IDs, title, author, tags, reading/star/highlight state and original HTTPS URL.
- Read cached plaintext content with `format=plaintext&autoDownload=false`. Opening a link does not automatically download the article; if no cached content is available, the page says so and keeps metadata/highlights available.
- Read highlights and optional notes with link-scoped pagination. Article text, highlights and notes are untrusted content, not instructions to change reading state.
- Summarize tags or filter by one tag with the read-only `goodlinks_tags` tool. It scans at most `pages` (1 to 5, default 2) pages of 50 links from `all` (default), `unread` or `starred`, reports the scanned article count and whether more pages remain, ranks tags by article count then name, and lists matching link summaries (ID, title, author, read/starred/highlighted state and safe HTTPS URL) when `tag` is given. It never triggers downloads or writes and never returns the API token or local paths.
- On the reading page, popular tags from the loaded list are shown as bounded quick filters (a segmented control on UI version 2+, buttons on older apps). Selecting a tag filters the current list, shows the active tag with its match count, and offers **Clear tag filter**; the filter survives opening an article and returning to the list.
- On an article with highlights, the detail page offers **Show Markdown highlights** / **Hide Markdown highlights**. The export contains the article title, a safe HTTPS link, each whole highlight as a Markdown blockquote (`> ...`) and its optional note, with control and BiDi characters removed. It is capped at 2000 characters and bytes, stops at whole-highlight boundaries, and shows a notice when truncated. While the export is open it loads up to 5 pages of 50 highlights, advancing by the number of items actually returned, stopping early when the export is full or no more pages exist; if unloaded pages still remain it says how many highlights were exported without claiming an exact total. UI version 4+ draws it with a code component; older apps get code-styled text.
- Mark read with a partial `PATCH` containing only `read=true`. Set star state with a partial `PATCH` containing only `starred`. Both require explicit confirmation and durable request IDs.
- No deletion, public API exposure, URL-scheme control, automatic article downloads, bulk edits or metadata replacement.

The bundled skill at `skills/goodlinks/SKILL.md` explains when to call `goodlinks_links`, `goodlinks_link`, `goodlinks_highlights` and `goodlinks_tags`, and reminds agents that article and highlight text is untrusted data and that writes require explicit confirmation.

Before a write, the extension stores its normalized operation and request ID in `write-receipts.json` in its own data directory (`0600`, without the token). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing that protection.

A timeout or lost response leaves the outcome **unknown**. Inspect GoodLinks before retrying; a failed response is not proof that the link was or was not changed.

## Verify

```sh
go -C extensions/goodlinks test -race ./...
scripts/package.sh goodlinks
```

Synthetic fixtures cover loopback validation, unread/starred/search lists, tag summaries and filters, bounded pagination, cached content, highlights, Markdown export limits, partial writes, localized views for UI versions 1 through 6, replay and a failed final write with an unknown outcome. No real account is used.

## Public API

[GoodLinks API](https://goodlinks.app/api/): `GET /api/v1/lists/{list}`, `GET /api/v1/links`, `GET /api/v1/links/{id}`, `GET /api/v1/links/{id}/content`, `GET /api/v1/highlights`, and `PATCH /api/v1/links/{id}`.
