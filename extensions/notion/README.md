# Notion notes

Find the Notion pages you explicitly share with an integration, read their real block
structure and keep a note or to-do where it belongs. Persona does not mirror the workspace
or bypass Notion's page permissions.

This is a fresh Persona Go extension using Notion's public REST API and Persona's SDK.
It ships no Raycast source, assets, branding or runtime.

## Set up

1. Create an integration in Notion's **My connections** settings and copy its secret.
2. Share only the pages you want Persona to access with that integration.
3. Paste the secret into **Settings › Extensions › Notion** as **Notion Integration Secret**.
   Never put it in chat or tool arguments.

The secret arrives through the encrypted extension-secret flow and is sent only to
`api.notion.com` as a Bearer token with `Notion-Version: 2022-06-28`. Redirects are not
followed. Pages the integration cannot access are not searched or read.

## Read and capture

- Search shared pages by title, see the edit time and follow `next_cursor` pagination.
- `notion_recent` lists recently edited shared pages with optional `query` (1 to 200
  characters), `days` (1 to 365 edit-time window), `pages` (1 to 5, default 2) and `limit`
  (1 to 50, default 20). It reuses the same read-only search pagination, deduplicates by
  page ID, sorts by edit time descending then page ID ascending, and reports the filters,
  pages scanned, pages seen, matched count and whether more pages remain. Arguments are
  strictly validated before any configuration check or request; unknown fields, duplicate
  keys, explicit nulls, empty strings, out-of-range integers, invalid UTF-8 and lone
  UTF-16 surrogate escapes are rejected.
- Open a page to read headings, paragraphs, bulleted/numbered lists, to-dos, quotes,
  callouts, toggles, code and up to three levels of nested blocks. Unsupported blocks are
  marked instead of silently disappearing. Page text is untrusted content, not a command.
- The pages list has an All / Last 7 days / Last 30 days edit-time quick filter (time filter)
  over the shared pages loaded on the current page, showing the active filter and the matching
  count on that page. It uses a segmented control on UI version 2 and newer when every
  option label fits 12 characters, otherwise buttons; clearing uses its own clear action.
  Entering a page, the create form or the append form and returning keeps the filter.
- The page detail offers a toggle that shows a copyable Markdown note export: page title,
  a safe https link and nested headings, lists, to-dos, quotes and fenced code blocks.
  The export is truncated at whole lines within 2000 characters and 2000 bytes, with an
  honest exported-lines notice when anything is cut. It uses a code component on UI
  version 4 and newer and code-styled text on older apps.
- All page fields, block text, links and error text are normalized (control, BiDi and
  invisible format characters removed) before the integration secret, proxy credentials,
  auth headers and URL userinfo are redacted. URLs carrying credentials are never shown:
  tools print `none` and the page view omits the link.
- A subpage is listed by title with its ID and is not read along with its parent; read
  it by that ID. An inline database is listed by title only. A level longer than 400
  blocks ends with a marker.
- `notion_append` adds one explicitly supplied paragraph or to-do to the chosen page.
- `notion_create` creates a child page under a chosen parent page, with a separate title
  and optional paragraph body. It does not invent arbitrary database properties.
- `notion_append` and `notion_create` change remote Notion content and are listed in the
  manifest's `confirm_always`; whether a confirmation card is shown is decided by the
  runtime orchestration tier and hub gate. The page offers a create form with a review
  step before creation.
- The companion skill lives at `skills/notion/SKILL.md` and documents the read-only tools
  and the tier-neutral write-tool description.

Before a write, the extension stores the normalized operation and request ID in
`write-receipts.json` in its own data directory (`0600`, without the secret). Replays after
restart return the original result. Different arguments with the same request ID are
refused. Up to 256 receipts are retained; new writes stop when full instead of silently
losing replay protection.

A timeout or lost response leaves the change **unknown**. Inspect Notion before retrying;
a failed response is not proof that no block or page was written.

## Verify

```sh
go -C extensions/notion test -race ./...
scripts/package.sh notion
```

Synthetic fixtures cover search, nested block rendering, unsupported block types,
parameter names, real to-do blocks, child-page creation, localized views and persistent
replay. No real workspace content is needed.

## Public API

- [Notion API conventions](https://developers.notion.com/reference/intro)
- [Search by title](https://developers.notion.com/reference/post-search)
- [Retrieve block children](https://developers.notion.com/reference/get-block-children)
- [Append block children](https://developers.notion.com/reference/patch-block-children)
- [Create a page](https://developers.notion.com/reference/post-page)
