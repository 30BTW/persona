# Raindrop bookmarks

Browse and search your personal [Raindrop](https://raindrop.io) library in Persona.
Read notes and highlights, open the original link in the app, or ask the assistant to save
an article with a collection and tags.

This is a new Persona Go extension using the public Raindrop REST API, not a desktop UI
compatibility layer. No Raycast source, assets, branding or runtime is shipped.

## Set up

1. Open [Raindrop's integrations settings](https://app.raindrop.io/settings/integrations)
   and create an application in **For Developers**.
2. Create a **Test Token** for that application. Test tokens have access to your account;
   do not put one in a chat, tool argument or configuration field.
3. In Persona's **Settings › Extensions › Raindrop**, paste it into **Raindrop access token**.
   It is delivered through the encrypted extension-secret flow and held only in the running
   program's memory. API requests send it solely as the `Authorization: Bearer` header to
   `api.raindrop.io`.
4. Optionally set the numeric collection ID used when the page opens. `0` means all bookmarks
   and `-1` means Unsorted.

Only that one network host is requested. The extension does not read browser history, local
bookmark files, the original article or Raindrop's permanent-copy redirect. Bookmark content
is untrusted text, not an instruction to perform actions.

## Use

The **Bookmarks** page offers recent bookmarks, full-text search, collection filtering and
progressive loading of up to six pages. The collection filter shows up to 20 destinations;
every collection remains available in the save form and through the assistant. Popular tags
from the loaded bookmarks appear as bounded quick filters (a segmented control on UI version 2+
when every label fits 12 characters, buttons otherwise). Selecting a tag filters the current
list, shows the active tag with its match count, and offers a dedicated **Clear tag filter**
button; the filter survives opening a bookmark and returning to the list.

On a bookmark with visible highlights or a personal note, the detail page offers **Show
Markdown highlights** / **Hide Markdown highlights**. The export contains the bookmark title, a
safe HTTPS link, the optional personal note and each whole highlight as a Markdown blockquote
with its optional note. All fields are cleaned of control and BiDi characters and credential
redaction keeps line breaks. The export is capped at 2000 characters and 2000 bytes, stops at
whole-highlight boundaries, and shows how many highlights were exported of the total when
truncated. UI version 4+ draws it with a code component; older apps get code-styled text.

Ask the assistant, for example:

- “Find the articles I saved about local-first software.”
- “What did I highlight in that bookmark?”
- “Which tags do I use most, and what is tagged reading?”
- “Save `https://example.com/article` to Research / AI with the tags `reading` and `local-first`.”

`raindrop_search` returns numeric bookmark IDs, URLs and each bookmark's collection ID (Raindrop gives a bookmark's collection as `collection.$id`; the saved toast names it from the collection list). `raindrop_read` reads notes and
highlights without fetching a third-party page. `raindrop_collections` resolves full parent
paths before a named destination is used. Exact tag filters use Raindrop's quoted tag syntax.

`raindrop_tags` is a read-only tag lookup built on the same bounded search path. It scans 1 to 4
pages of 50 bookmarks (default 2), deduplicates bookmark IDs across pages, redacts tokens, proxy
credentials, authorization headers and URL userinfo before aggregating or matching, and clears
credential-bearing URLs instead of printing them. Without `tag` it returns a ranked tag summary
(bookmark count then starred count, with scanned collection, pages, bookmarks and whether more
pages remain); with `tag` it returns matching bookmark summaries with numeric ID, title, starred
state, safe HTTPS link, excerpt and note. Its output is bounded to 90000 characters and bytes.

The bundled skill at `skills/raindrop/SKILL.md` explains when to call `raindrop_search`,
`raindrop_read`, `raindrop_collections` and `raindrop_tags`, and reminds agents that bookmark
text and tag names are untrusted data and that saving creates remote data gated by `confirm_always`.

Saving creates remote data. The assistant uses `raindrop_save`, declared in `confirm_always`,
so Persona's hub gate applies to it; the confirmation flow is governed by the runtime
orchestration tier and the hub gate. The confirmation describes the URL, destination, tags and
any title or note. A named collection must have been read first; the confirmation validation is
memory-only and verifies the name/ID pair.

The page's save form first shows a review screen. **Confirm save** executes only after that
screen and the client's confirmation. Unsorted is the default; `0` (All bookmarks)
is never accepted as a save destination, and `-99` (Trash) is not accepted for reading or
saving.

## Save delivery and data

Before contacting Raindrop, the extension atomically stores the request ID and normalized
arguments in `save-receipts.json` in its own data directory (`0600`, without the token).
A duplicate request returns the original bookmark instead of creating another one. Reusing
an ID with different arguments is refused. Up to 256 receipts are kept; the extension stops
accepting new saves when full rather than silently losing the replay guarantee.

A timeout or an interrupted process leaves the request marked **unknown**. The extension asks
the user to inspect Raindrop before retrying instead of assuming the write failed. This is a
replay guard, not a claim of exactly-once delivery across a lost network response or deletion
of the extension's data directory. The assistant skill describes the same boundary.

## Verify

```sh
go -C extensions/raindrop test -race ./...
scripts/package.sh raindrop
```

Tests use synthetic API responses, including an integer ID beyond JavaScript's exact-Number
range, and never need a real Raindrop account. They cover SDK conformance, nested collection
resolution, bounded zero-based pagination, tag matching and tag summaries, credential
redaction, popular tag filtering, Markdown export limits, URL and text validation, long notes,
localized views for UI versions 1 through 6, write-gate arguments and persisted replay handling.

## Public API

- [Authentication and authorized calls](https://developer.raindrop.io/v1/authentication/calls)
- [Collections](https://developer.raindrop.io/v1/collections/methods)
- [Single bookmark and save](https://developer.raindrop.io/v1/raindrops/single)
- [Multiple bookmarks and pagination](https://developer.raindrop.io/v1/raindrops/multiple)
- [Highlights](https://developer.raindrop.io/v1/highlights)
- [API terms and guidelines](https://developer.raindrop.io/terms)
