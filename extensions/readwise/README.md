# Readwise reading

Continue your [Readwise Reader](https://readwise.io) reading workflow in Persona: choose
something from the queue, read sanitized article text and associated highlights, and keep
reading progress and notes where they belong.

This is a fresh Persona Go extension using the public Reader v3 API. It ships no Raycast
source, assets, branding or runtime.

## Set up

1. Get your [Readwise access token](https://readwise.io/access_token).
2. In **Settings › Extensions › Readwise**, paste it into **Readwise access token**.
   Do not put the token in chat or tool arguments.

The token arrives through the encrypted extension-secret flow and is used only in the
`Authorization: Token` header to `readwise.io`. Redirects are not followed. The extension
never asks for the temporary Amazon S3 source URLs and never forwards the token to article
or media hosts.

## Read

- Filter **New**, **Later**, **Shortlist**, **Archive** or **Feed**. Search filters the
  loaded pages locally by title, author, site and note; it does not pretend to be a global
  server-side search.
- Load up to four queue pages, keeping previous documents visible. Repeated cursors stop
  pagination rather than causing an endless request loop.
- Read article HTML only when opening a document, bounded to 8 MiB before decoding.
  Scripts, styles, navigation, forms, frames and other non-reading markup are removed;
  article text is not an instruction to invoke tools.
- See associated highlights (`content` and notes), reading progress and the original link.
  Empty article text is reported honestly instead of substituting a summary.

The assistant has `readwise_documents` and `readwise_read` for the same workflows. Document
IDs are opaque strings, never converted to numbers.

## Plan a reading session

Ask “I have 20 minutes on the train. Should I finish a few articles or
continue my longer read?” The read-only `readwise_session` tool compares
two plans under the same time budget. It never opens article HTML, fetches
a source file, moves a document or changes your progress.

- **Finish more** chooses the most documents estimated to fit, then favors
  finishing more of the ones already started and finally more remaining
  words. Ties follow the same order as the resume plan.
- **Resume first** starts with the highest recorded progress, then the
  oldest known save time and finally document ID. If partial reading is
  disabled, the plan skips documents that no longer fit.

These are alternatives for the same session. Each charges time only for
documents actually chosen. For example, 500 remaining words at an assumed
200 words per minute take three whole minutes. A one-minute switch and a
second document of 200 words bring the estimate to five minutes. Unused
minutes, expected finishes, planned words and the remaining words after
each step are shown separately. With partial reading enabled, the last
document can be unfinished.

For a direct call, try

```json
{
  "minutes": 20,
  "location": "later",
  "category": "article",
  "words_per_minute": 200,
  "switch_minutes": 1,
  "max_documents": 5,
  "allow_partial": true
}
```

Only `minutes` is required (1–180). Choose a pace of 30–1,200 words per
minute, 0–10 minutes to switch, and 1–8 documents. Defaults are 200, 1
and 5. These are adjustable assumptions. Your actual pace may vary by
language and material. The location defaults to Later. The default scan
covers up to two pages. Set `pages` to 1–4 for up to 50 documents per
page. Set `include_titles` to false to keep titles out of the answer.

The report uses the [Reader list fields](https://readwise.io/reader_api)
for saved word counts and fractional progress. It excludes child items,
notes, highlights, videos, finished documents, missing or unusable lengths
and unknown progress. Those counts cover the checked pages. When
`more_pages` is true, other documents may fit your session too. A broken
or inconsistent page stops the comparison. Use `readwise_read` separately
when you choose which document to open.

## Confirmed changes

- `readwise_save`: save an absolute HTTP(S) URL. Reader may fetch the original page using
  its own service, not this token.
- `readwise_update`: update only explicitly supplied `location`, `reading_progress` (0–1),
  or `notes`. Omitted fields remain unchanged. An explicitly empty note clears the note.
  Reader does not support progress updates for PDFs.

The page also offers save-with-review and **Move to Shortlist**, with the document title in
the confirmation. No deletion, bulk import, automatic cloud mirror or automatic progress
change is included.

Before a write, the extension stores the normalized action and request ID in
`write-receipts.json` in its own data directory (`0600`, without the token). Replays after
restart return the original result; a request ID with different arguments is refused. Up to
256 receipts are retained. When full, new writes stop rather than losing replay protection.

A timeout or interrupted response leaves the outcome **unknown**. Inspect Reader before
retrying; a failed response is not proof that no remote change occurred.

## Verify

```sh
go -C extensions/readwise test -race ./...
scripts/package.sh readwise
```

Tests cover SDK conformance, queue and highlight filtering, HTML sanitization, on-demand
article loading, partial updates, URL validation, localized views and persistent replay.
All fixtures are synthetic; no real account content is needed.

## Public API

[Readwise Reader API](https://readwise.io/reader_api): `/api/v3/list/`, `/api/v3/save/` and
`/api/v3/update/<document_id>/`.
