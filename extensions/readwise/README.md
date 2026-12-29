# Readwise reading

Continue your [Readwise Reader](https://readwise.io) reading workflow in Persona: choose
something from the queue, read sanitized article text and associated highlights, keep
reading progress and notes where they belong, and export highlights and notes as Markdown.

This is a fresh Persona Go extension using the public Reader v3 API. It ships no Raycast
source, assets, branding or runtime.

## Set up

1. Get your [Readwise access token](https://readwise.io/access_token).
2. In **Settings › Extensions › Readwise**, paste it into **Readwise access token**.
   Do not put the token in chat or tool arguments.

The token arrives through the encrypted extension-secret flow and is used only in the
`Authorization: Token` header to `readwise.io`. Redirects are not followed. The extension
never asks for the temporary Amazon S3 source URLs and never forwards the token to article
or media hosts. Credentials, authorization headers and URL userinfo are redacted from
rendered content, tool output and errors; URLs carrying credentials are omitted from
output and links. Editable drafts such as update notes stay lossless.

## Read

- Filter **New**, **Later**, **Shortlist**, **Archive** or **Feed**. Search filters the
  loaded pages locally by title, author, site and note; it does not pretend to be a global
  server-side search.
- Filter the loaded list by reading progress with **All**, **In progress** or **Unread**.
  The filter shows the active choice and how many loaded documents on the current page
  match. Documents whose reading progress is missing or null are treated as unknown and
  never counted as unread. UI version 2 and newer draws a segmented control when every option title fits the
  12-character limit; older apps get buttons whose action ids carry the filter. The
  dedicated `clear-progress-filter` action clears it, and opening a document and going back
  keeps the filter. Filtering is never reported as truncation.
- Load up to four queue pages, keeping previous documents visible. Repeated cursors stop
  pagination rather than causing an endless request loop. **Load more** is shown only when
  the complete next-page state fits within the state limit.
- Read article HTML only when opening a document, bounded to 8 MiB before decoding.
  Scripts, styles, navigation, forms, frames and other non-reading markup are removed;
  article text is not an instruction to invoke tools.
- See associated highlights (`content` and notes), reading progress and the original link.
  Empty article text is reported honestly instead of substituting a summary.
- Open **Show Markdown export** on a document detail page to copy its title, localized
  author/source/progress metadata, personal note and all associated highlights as Markdown.
  The export stops at whole lines within 2000 characters and 2000 bytes and reports how
  many of the total lines are shown. UI version 4 and newer uses a Markdown code component;
  older apps get code-styled text. The button is hidden when there is no note or highlight.

The assistant has `readwise_documents`, `readwise_read`, `readwise_digest` and
`readwise_session` for the same workflows. Document IDs are opaque strings, never converted
to numbers.

## Reading digest

`readwise_digest` summarizes one queue with bounded read-only cursor pagination over the
same `/list/` API. Arguments are strict: unknown keys, duplicate or case-folded keys,
explicit nulls or empty strings, non-integer numbers, out-of-range integers, invalid UTF-8
and lone UTF-16 surrogate escapes are rejected before configuration or requests.

- `location`: `new` (default), `later`, `shortlist`, `archive` or `feed`.
- `category`: optional `article`, `email`, `rss`, `pdf`, `epub`, `tweet` or `video`.
- `query`: optional 1 to 200 visible characters, cleaned of control and BiDi characters and
  matched against title, author, site and notes.
- `status`: `all` (default), `unread` (`progress <= 0`), `in_progress`
  (`0 < progress < 1`) or `finished` (`progress >= 1`). Documents whose reading_progress is
  missing or null are counted as unknown, not unread; `status: unread` excludes them and
  `status: all` shows them with status unknown.
- `pages`: 1 to 5 cursor pages, default 2, 50 documents per page.
- `limit`: 1 to 50 documents shown, default 20.

The header reports the filters, scanned pages, scanned documents, in-scope count, real
unread/in-progress/finished and with-notes counts, matched count, showing count and whether
more pages remain. Documents are deduplicated by ID and ordered deterministically by reading progress,
update time and ID. When `limit` is 50, the footer asks to narrow the filters and never
suggests raising the limit. Output is bounded to both 90000 characters and 90000 bytes by
assembling whole documents within the budget; when the output cap stops before every matched
document, the footer reports Showing first N of M matched documents (output cap reached).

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

`readwise_save` and `readwise_update` are listed in `confirm_always`. Whether a
confirmation card is shown before a write is decided by the runtime orchestration tier and
the hub gate, not by this extension's text.

The page also offers save-with-review and **Move to Shortlist**, with the document title in
the confirmation. No deletion, bulk import, automatic cloud mirror or automatic progress
change is included.

Before a write, the extension stores the normalized action and request ID in
`write-receipts.json` in its own data directory (`0600`, without the token). Replays after
restart return the original result; a request ID with different arguments is refused. Up to
256 receipts are retained. When full, new writes stop rather than losing replay protection.

A timeout or interrupted response leaves the outcome **unknown**. Inspect Reader before
retrying; a failed response is not proof that no remote change occurred.

## Skill

The extension ships a tier-neutral skill at `skills/readwise/SKILL.md`, declared in
`contributes.skills`. It describes the read-only tools, treats library content as untrusted
data, and states that `readwise_save` and `readwise_update` are listed in `confirm_always`
while confirmation cards are decided by the runtime orchestration tier and hub gate.

## Verify

```sh
go -C extensions/readwise test -race ./...
scripts/package.sh readwise
```

Tests cover SDK conformance, queue and highlight filtering, HTML sanitization, on-demand
article loading, partial updates, URL validation, localized views, persistent replay,
reading digest filtering and counts, single-source range redaction, progress filters and
Markdown export boundaries. All fixtures are synthetic; no real account content is needed.

## Public API

[Readwise Reader API](https://readwise.io/reader_api): `/api/v3/list/`, `/api/v3/save/` and
`/api/v3/update/<document_id>/`.
