# Readwise Library highlights

Read and organize your [Readwise Library](https://readwise.io) in Persona: browse books/articles, read highlights and annotation notes, save a highlight from selected text, edit a note, or add a book tag with explicit confirmation.

This is a fresh Persona Go extension using Readwise's documented Library API. It is separate from the existing Readwise Reader queue extension: Library book/highlight IDs are never treated as Reader document IDs. It ships no Raycast source, assets, branding or runtime.

## Set up

1. Get your Readwise access token at [readwise.io/access_token](https://readwise.io/access_token).
2. In **Settings › Extensions › Readwise Library**, paste the **Readwise API token**.

The token arrives through the encrypted extension-secret flow and is sent only as `Authorization: Token …` to the fixed `https://readwise.io/api/v2` host. Redirects are not followed.

## Highlights

- Browse books/articles with `category=articles`, `page_size=50` and `page`; use the returned `next` URL's page number rather than guessing pagination.
- Read highlights belonging to an exact book ID, including text, note, location, tags and Readwise links. Content is untrusted, not instructions to create or modify highlights.
- Create a highlight from selected text with a source title, optional author/note and HTTPS source URL. The payload uses `source_type=persona` and `category=articles` in the documented `highlights` array.
- Replace a note with a partial `PATCH` containing only `note`; the highlight's text and source are preserved. Add a tag to a book with `POST /books/{id}/tags/` after reading the book to validate access.
- No deletion, tag ID guessing, bulk updates, Reader document operations or arbitrary API paths.

Before a write, the extension stores its normalized operation and request ID in `write-receipts.json` in its own data directory (`0600`, without the token). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing that protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Readwise before retrying; a failed response is not proof that the highlight, note or tag was or was not changed.

## Prepare flashcards from a book

Ask Assistant to check which of your annotated highlights can become study
cards. By default the note becomes the question and the highlighted text
becomes the answer. Choose `front` of `highlight` to reverse both sides.
No model rewrites the wording.

1. Use `readwise_library_card_preview` with an exact `book_id`, a `page`
   (default 1), `front` (default `note`) and an optional short `topic`.
   Review positions, source IDs, lengths and reasons without showing either
   side of the cards. The preview is scoped to one page of up to 50 entries.
2. Repeated questions with matching answers refer to the first valid row.
   Conflicting answers block the entire group. Blank, overly long, unsafe
   or formula-like cells stay out of the export. No skipped text is modified.
3. Only when the owner asks for the original text, call
   `readwise_library_card_table` with the same options, the page's `revision`
   and 1–12 distinct ready `rows`. Row numbers start at 1 on each page.
   The tool reads the source again. A change to the page, account, direction
   or topic requires a new preview.

**Keep the table private.** The decoded `table` field is tab-separated
plain text with `front` and `back` headers and an optional `topic` column.
It contains only the selected rows in page order. Quotes, embedded tabs
and newlines survive the round trip. Outer whitespace is trimmed and line
endings are normalized. The limits are 600 characters on the front, 2,000
on the back and 64 KiB for the decoded table. Choose fewer rows if the
export is too large.

Use the result with a flashcard importer. With the optional Study extension,
request a separate `study_preview_table` call with `format` set to `tsv`,
a short source title and the original table. Use the new preview's positions
when selecting drafts. An export alone never schedules or grades a card.

Each call uses one [book-filtered highlight page](https://readwise.io/api_deets).
No document notes, book tags or source links are added to the table. The
configured connection supplies the Readwise origin and the shared client
adds the API version exactly once.

## Verify

```sh
go -C extensions/readwise-library test -race ./...
scripts/package.sh readwise-library
```

Synthetic fixtures cover Token authentication, book/highlight IDs, `next` pagination, note-only updates, highlight creation, book tags, localized views, replay and a failed final write with an unknown outcome. No real account is used.

## Public API

[Readwise API](https://readwise.io/api_deets): `GET /api/v2/books/`, `GET /api/v2/books/{id}/`, `GET/POST /api/v2/highlights/`, `GET/PATCH /api/v2/highlights/{id}/`, and `POST /api/v2/books/{id}/tags/`.
