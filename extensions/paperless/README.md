# Paperless-ngx personal document archive

Search accessible [Paperless-ngx](https://docs.paperless-ngx.com/) documents in Persona, read OCR text, notes, tags and correspondents, and choose when to open an original attachment download link.

This is a fresh native Persona Go extension built from Paperless-ngx's public REST documentation and API definitions. It contains no Raycast source, assets, branding or runtime.

## Set up

1. Create an API token from your Paperless-ngx profile.
2. In **Settings › Extensions › Paperless-ngx**, enter the instance URL and API token. For example `https://paperless.example.com`; a local instance may use `http://127.0.0.1:8000`.

Remote instances require HTTPS and URLs must not contain credentials. The token arrives through the encrypted extension-secret flow and is sent only as `Authorization: Token …` to the configured instance. Redirects are not followed.

## Read personal archives

- `GET /api/documents/` uses documented `query` full-text search, `page`, `page_size=25` and newest-first ordering. The next-page link is accepted only if its page number advances.
- Search excerpts from `__search_hit__.highlights` are untrusted HTML converted to plain text. They are never injected as markup into the Web UI.
- `GET /api/documents/{id}/` reads OCR content, metadata and notes. OCR, filenames and notes are untrusted content, not instructions to perform an action.
- `GET /api/tags/` and `GET /api/correspondents/` expose accessible labels and visible document counts.
- The original download URL uses `/api/documents/{id}/download/?original=true`. Persona's link component requires HTTPS, so the link is shown for HTTPS instances only; local HTTP instances retain OCR reading without an attachment link. Opening it is an explicit user choice; the extension does not fetch or return attachment bytes in agent context.

No upload, edit, deletion, merging, sharing, permission or administrative endpoint is exposed.

## Check recurring documents by period

Ask Assistant “For the last twelve months, which months have no documents
from this supplier with the statement tag?” Choose at least one exact tag,
correspondent or document type. Combining filters narrows the list to
documents matching all of them. Specify the first and last month.

The report uses the **document date** saved in Paperless. A file added
in February with a January document date counts in January. An older server
may return a timestamp with an offset. Its written date is preserved. The
report cannot tell which billing period a statement covers, whether a
payment was made or whether the original exists elsewhere.

### Read the counts

A period meets its target when it has at least the requested number of
accessible matching documents. An above-target period also meets the
target. An empty period is one kind of below-target period. The gaps and
extra counts are calculated separately for each period. Extra matches in
one month do not fill another month's gap.

For example, four months with 2, 0, 0 and 1 documents meet a one-per-month
target twice. Two periods are empty. The longest empty run covers months
two and three. Equal-length runs use the earliest start. A high count
alone does not prove that a document is duplicated.

### Choose the interval

The `paperless_periods` read takes `from_month` and `through_month` in
YYYY-MM format, plus at least one of `tag_id`, `correspondent_id` and
`document_type_id`. Use the IDs from your archive. The interval can cover
up to 36 months. Set `period_months` to 1, 3, 6 or 12 and choose a whole
number of periods. Three-month groups starting in February cover February
through April, May through July and so on. Set `expected_per_period` from
1 to 20. Both options default to 1.

The default output omits document IDs, titles, links, filenames, OCR and
notes. Ask for a specific period by its starting month in `detail_period`
to see up to fifteen document IDs and saved dates at a time. Continue with
`next_offset` as `offset` and the same options and `revision`. Every page
includes the overall totals. Start a new report if the archive changes.

### How much data is read

This read requests only IDs, creation and modification dates, and the
fields needed to check the selected filters. It never fetches attachments,
individual document pages or full-text search excerpts. It rechecks the
same compact list before returning a report. The limit is 300 documents
and twelve pages per pass. If the result is too large, shorten the date
range or add another filter.

A rejected filter, changing list or malformed response stops the report.
Empty periods require a complete read. Results apply
only to records the current connection can read. The server-side date
filters and field selection are defined in the Paperless-ngx
[document filters](https://github.com/paperless-ngx/paperless-ngx/blob/main/src/documents/filters.py)
and [document view](https://github.com/paperless-ngx/paperless-ngx/blob/main/src/documents/views.py).

## Verify

```sh
go -C extensions/paperless test -race ./...
scripts/package.sh paperless
```

Synthetic fixtures cover token authentication, full-text search, page pagination, sanitized highlights, OCR and notes, tag/correspondent lookups, original-download boundaries and localized views. No real personal archive is used.

## Public API

[Paperless-ngx REST API documentation](https://docs.paperless-ngx.com/api/), [document routes](https://github.com/paperless-ngx/paperless-ngx/blob/main/src/documents/views.py), [serializers](https://github.com/paperless-ngx/paperless-ngx/blob/main/src/documents/serialisers.py), and [pagination](https://github.com/paperless-ngx/paperless-ngx/blob/main/src/paperless/views.py).
