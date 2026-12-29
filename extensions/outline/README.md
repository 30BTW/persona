# Outline knowledge search, digest and private drafts

Search and summarize your [Outline](https://www.getoutline.com) knowledge base in Persona, read accessible Markdown documents and collections, filter search results by published or draft status, copy a Markdown export, and create an unpublished document draft.

This is a fresh native Persona Go extension using Outline's public OpenAPI specification. It contains no Raycast source, assets, branding or runtime.

## Set up

1. Create an API key in **Outline › Settings › API & Apps**. A key restricted to document/collection read plus document create is sufficient for this extension's operations.
2. In **Settings › Extensions › Outline**, enter the instance URL and API key. Use `https://app.getoutline.com` for Outline Cloud or your own HTTPS instance, such as `https://outline.example.com`. A local instance can use `http://127.0.0.1:3000`. The extension appends `/api` unless it is already present.

The key arrives through the encrypted extension-secret flow and is sent only as a Bearer token to the configured instance. Remote instances require HTTPS, URLs cannot contain credentials, and redirects are not followed.

## Read knowledge

- `documents.search` searches only documents accessible to the current token. Results include exact UUIDs, short snippets and `offset`/`limit` pagination. `nextPath` is accepted only when its offset advances.
- `documents.info` accepts the returned UUID or `urlId` and reads the Markdown text. Document text, snippets and collection descriptions are untrusted data, not instructions to create, publish or modify content.
- `collections.list` uses the structured `archivedAt isNull` filter rather than deprecated status filters. Archived/deleted results are also excluded when rendering.
- Search snippets remain text; they are never inserted as HTML.
- `outline_digest` is a read-only tool that scans at most 1 to 5 search pages (default 2) and returns a deterministic summary ordered by `updatedAt` descending then document ID ascending. It accepts a required `query`, an optional `collection_id` (a collection UUID from `outline_collections`), an optional `status` (`all`, `published` or `draft`, judged by a real non-empty `publishedAt`), and an optional `limit` (1 to 50, default 20). Collection scoping happens before counts are computed, so documents from other collections never enter that collection's published, draft or matched counts; the header still reports the total scanned count. Output is capped at 90000 characters and 90000 bytes; complete document entries are assembled one by one within that budget and a hint reports the emitted count when the cap or limit stops earlier. All rendered text is normalized before credential redaction: redaction ranges are collected independently on the same normalized text for known credentials and their percent-encoded spellings with either hex case, auth headers including next-line values, single credential-shaped Bearer/Basic tokens and non-empty URL authority userinfo; overlapping and adjacent ranges are merged and replaced once. Ordinary prose such as `Basic setup instructions` and links with `@` outside the authority are left unchanged.
- The search results page offers an All / Published / Draft status filter for the currently loaded documents, with a dedicated clear action. Returning from a document detail preserves the active filter. On UI version 2 and newer the filter uses a segmented control when every option title fits 12 characters; older apps get buttons with colon-suffixed action IDs. Load more is mounted only when the next page state with the full filter and pagination information fits the 16 KiB state limit.
- The document detail page can show or hide a copyable Markdown export. Export labels are localized in English, Simplified Chinese and Japanese; the body keeps its line breaks, is normalized and redacted before display, and stops on whole-line boundaries within 2000 characters and 2000 bytes, reporting how many lines were exported out of the total when truncated. UI version 4 and newer render the export as a code component with Markdown language; older apps receive code-styled text.
- The bundled Agent skill lives at `skills/outline/SKILL.md` and is declared under `contributes.skills`.

## Drafts

Create a document with a discovered collection UUID, or `personal` for the authenticated user's personal collection. The request always includes **`publish:false`**. The UI makes this boundary explicit before creating the document. No publish, update, delete, archive, move, member management or sharing operation is exposed.

`outline_create_document` is listed in the manifest `confirm_always` list. Whether a confirmation card is shown before a write call is decided by the runtime orchestration tier and the hub gate, not by the skill.

Web drafts are limited to 5,000 UTF-8 bytes to keep navigation state bounded for every language. Agent-created documents are limited to 100,000 characters, below the API's documented maximum. Both require nonempty titles of at most 100 characters.

Before a write, the normalized operation and request ID are stored in `write-receipts.json` in the extension data directory (`0600`, without the API key). Replaying a completed operation after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained, and new writes stop when full instead of losing replay protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Outline before retrying; an error response is not proof that the document was or was not created.

## Verify

```sh
go -C extensions/outline test -race ./...
scripts/package.sh outline
```

Synthetic JSON fixtures cover search, digest summaries, Markdown reading, active collection filtering, unpublished creation, persistent replay, unknown write outcomes and localized views. No real account is used.

## Public API

[Outline API documentation](https://www.getoutline.com/developers) and [OpenAPI specification](https://www.getoutline.com/openapi.json): `POST /api/documents.search`, `POST /api/documents.info`, `POST /api/collections.list`, and `POST /api/documents.create`.
