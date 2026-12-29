# FreshRSS unread reading

Read your self-hosted [FreshRSS](https://freshrss.org) unread and starred articles in Persona, query and filter feed subscriptions, browse subscriptions, read sanitized article text, export a copyable standard OPML 2.0 subscription list, and mark a single article read with explicit confirmation.

This is a fresh native Persona Go extension built from FreshRSS's Google Reader-compatible API documentation and implementation. It contains no Raycast source, assets, branding or runtime.

## Set up

1. Enable API access in FreshRSS and set the dedicated API password. Use that API password, not the ordinary account password.
2. In **Settings › Extensions › FreshRSS**, enter the full API address, username and API password. For example `https://freshrss.example.com/api/greader.php`; a local instance may use HTTP only on loopback.

The username and password arrive through the encrypted extension-secret flow and are used only in a POST body to `/accounts/ClientLogin`. They are never placed in URLs, logs, article output or write receipts. The returned session credential is kept in memory and sent only as `Authorization: GoogleLogin auth=…` to the configured instance. Redirects are not followed.

## Reading

- `stream/contents/reading-list` uses `xt=user/-/state/com.google/read` to keep the unread view unread. `stream/contents/user/-/state/com.google/starred` reads the starred view. Both use `n=30` and documented continuation pagination.
- Article IDs retain the full `tag:google.com,2005:reader/item/<hex>` identifier, including leading zeroes. They are not incorrectly converted to decimal.
- `freshrss_articles` lists unread or starred articles; `freshrss_article` reads one exact article by item ID through `stream/items/contents` (read-only POST). Both return feed metadata and sanitized plaintext content.
- Article HTML is parsed into plain text. Scripts, styles, forms, iframes, embedded objects, SVG and similar active elements are discarded. Remote article text is untrusted content, not instructions.
- Original article links are displayed only for valid HTTPS URLs. Media and enclosures are not automatically downloaded.
- `subscription/list` is read-only: no refresh, subscribe, unsubscribe or feed administration.
- The detail view keeps its current unread/starred view instead of looking up articles in an unrelated collection.

## Feed directory queries

`freshrss_feeds` is a read-only feed directory query built on the same `subscription/list` call. Arguments are strictly validated (unknown or duplicate keys, explicit nulls or empty strings, out-of-range limits and invalid UTF-8 are refused):

- `category`: 1 to 120 characters, matched case-insensitively and exactly against a category label.
- `query`: 1 to 120 characters, matched case-insensitively as a substring of the feed title, a category label or a hostname.
- `limit`: 1 to 100, default 50.

Results are sorted deterministically by category name (lowercase, lexicographic, feeds without a category last), then feed title (lowercase) and ID. The summary line reports total subscriptions, category count and matched count. Each row shows the normalized title, categories and only safe `https://` feed and site links without credentials; control characters, BiDi overrides and invisible formats are removed, configured credentials echoed by a server in titles or categories are redacted before filtering and rendering so they are neither shown nor matchable by query, links embedding configured credentials are cleared, and the whole answer is bounded in both characters and bytes.

## List page feed filter and OPML export

- The list page extracts up to four popular feeds from the currently loaded articles and shows them as a segmented control (UI version 2 and newer) or buttons whose action ID carries the feed stream ID (or an indexed short hash for long IDs) for older apps. Choosing a feed filters the current list, shows the active feed and matching article count, and offers a clear feed filter button. Opening an article detail and going back keeps the filter state. List rows, feed filter titles and the detail page redact configured credentials from server-provided titles, authors and content. Page state is bounded to the wire limit and falls back safely when oversized.
- The list page offers a read-only toggle that shows or hides a copyable standard OPML 2.0 export generated from `subscription/list`, grouped by category. XML attribute values are strictly escaped (`&`, `<`, `>`, `"`, `'`) and XML 1.0 illegal control characters and BiDi overrides are stripped. Only entries with a valid `https://` feed URL that fits the export limits are exported (an optional valid `https://` site URL is included; links embedding configured credentials are cleared and counted as skipped), skipped entries are counted in a notice, and the document stays within 2000 characters and 2000 bytes by stopping at whole outline boundaries with a notice showing exported and total counts. The export uses a code component on UI version 4 and newer, an empty state component on UI version 3 and newer, and degrades to text or buttons on older apps.

## Confirmed read updates

`edit-tag` adds only `user/-/state/com.google/read` to one exact item ID. The extension first obtains the documented action token and then submits the confirmed change. No bulk mark-read, starred changes, label edits or subscription changes are exposed.

Before a write, the normalized operation and request ID are stored in `write-receipts.json` in the extension data directory (`0600`, without API credentials). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing replay protection.

A timeout or lost response leaves the outcome **unknown**. Inspect FreshRSS before retrying; an error response is not proof that the article was or was not marked read.

## Skill

The bundled skill at `skills/freshrss/SKILL.md` explains when to call `freshrss_articles`, `freshrss_article`, `freshrss_feeds` and `freshrss_subscriptions`, and reminds agents that article and feed titles are untrusted data, that `freshrss_mark_read` needs explicit confirmation through the hub, and that feeds are never deleted and articles are never marked read in bulk.

## Verify

```sh
go -C extensions/freshrss test -race ./...
scripts/package.sh freshrss
```

Synthetic fixtures cover POST authentication, session reuse, unread/starred streams, continuation pagination, HTML sanitization, single-article reads, feed directory filtering and sorting, OPML 2.0 escaping and whole-outline truncation, list page feed filters across UI versions, subscriptions, unread detail lookup, single-item read updates, replay and unknown outcomes. No real account or article is used.

## Public API

[FreshRSS Google Reader-compatible API documentation](https://freshrss.github.io/FreshRSS/en/developers/06_GoogleReader_API.html), [API implementation](https://github.com/FreshRSS/FreshRSS/blob/edge/p/api/greader.php), and [article response model](https://github.com/FreshRSS/FreshRSS/blob/edge/app/Models/Entry.php).
