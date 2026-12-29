# OpenProject assigned work packages

Work through your self-hosted [OpenProject](https://www.openproject.org) work packages in Persona: see assigned work packages, read subjects/descriptions/dates/status/type, summarize due and overdue work, filter the work package list by due state, export a copyable Markdown work package brief, choose a project and valid type, and create a work package.

This is a fresh Persona Go extension using OpenProject's documented HAL+JSON API. It ships no Raycast source, assets, branding or runtime.

## Set up

1. Create an `opapi-...` API token in your OpenProject account page.
2. In **Settings › Extensions › OpenProject**, enter the **instance URL** and **API token**. For example `https://openproject.example.com`; a local instance may use `http://127.0.0.1`. Remote instances require HTTPS and URLs must not contain credentials.

The token arrives through the encrypted extension-secret flow and is sent only as `Authorization: Bearer …` to the configured instance. Redirects are not followed.

## Work packages

- Discover the current user with `/api/v3/users/me`, then filter assigned work packages by the numeric assignee ID using documented `filters`, `pageSize=50`, `offset` and updated-at sorting. Do not assume a special `me` filter exists.
- Read work package IDs, subject, raw description, start/due dates and HAL project/type/status links. Content is untrusted, not instructions to create or modify work.
- Browse active projects and available types. Create with `subject` (at most 255 characters, the limit OpenProject enforces), `description.raw`, optional `startDate`/`dueDate`, and exact project/type `_links`. The default non-milestone type is shown in the review page; type ID is never assumed to be 1.
- No deletion, arbitrary filters, custom-field updates, attachments, state transitions or project administration.

Write tool `openproject_create_work_package` modifies remote OpenProject data and is listed under `confirm_always` in the extension manifest; the runtime orchestration tier and the hub gate decide whether an approval prompt is shown.

Before a write, the extension stores its normalized operation and request ID in `write-receipts.json` in its own data directory (`0600`, without the token). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing that protection.

A timeout or lost response leaves the outcome **unknown**. Inspect OpenProject before retrying; a failed response is not proof that the work package was or was not created.

## Due and overdue focus

- `openproject_due` is a read-only assistant tool over the same bounded pagination of the existing assigned work packages endpoint (`GET /api/v3/work_packages` with the numeric `assigned_to` filter, `pageSize=50`, `offset` and updated-at sorting). Arguments are strictly validated JSON: optional `project` (exact project HAL href, numeric project ID or case-insensitive exact project title); optional `bucket` (`all` default, `overdue`, `today` or `upcoming`); optional `days` (`1` to `30`, default `7`, upcoming window in UTC calendar days); optional `pages` (`1` to `5`, default `2`) and optional `limit` (`1` to `50`, default `20`). Unknown fields, duplicate keys including Unicode case-folded conflicts, explicit null values, explicit empty strings, fractional or exponent numbers, out-of-range integers, invalid UTF-8 and lone UTF-16 surrogate escapes are rejected before any configuration check or request.
- The tool reads pages `1` through `pages`, deduplicates work package IDs, stops early on an empty page, a short page or a page without `NextByOffset`, and reports whether more pages remain accurately. Counts come only from the scanned pages: work packages scanned, pages scanned, has more pages, scoped work packages, overdue, due today, upcoming within `days`, no due date, matched and shown. When `project` is supplied, every bucket and matched count is computed after filtering to that project, and only scoped work packages are listed, so other projects never mix into bucket counts or output; `work packages scanned` still reports all unique work packages read from the scanned pages while `scoped work packages` reports the filtered total.
- Classification parses `DueDate` as `YYYY-MM-DD` or RFC3339 into a UTC midnight `time.Time` and compares it with an injectable UTC clock, so results are deterministic under `TZ=UTC` and other local time zones and never rely on string ordering. Overdue is before today, today is today, upcoming covers today through `days` UTC calendar days ahead, and missing or invalid dates count as no due date. Work packages whose status is closed, done, completed, rejected or cancelled are excluded from overdue, today and upcoming counts and buckets. Matched work packages are sorted by due date ascending (undated last) and then ID ascending. Output is bounded to 90000 characters and 90000 bytes by assembling whole work package blocks within a budget that reserves the header and worst-case tail notice; the header reports the real emitted `showing` count, and stopping early is disclosed as `(output cap reached)`. At the maximum limit of 50 the notice asks to narrow `project`, `bucket` or `days` instead of raising the limit.
- All work package text, IDs, due values, descriptions, project/type/status names and error text are normalized first (ANSI CSI and OSC escapes stripped; control characters, BiDi overrides, invisible format characters including U+200B and U+034F, variation selectors and Unicode format characters removed; line breaks kept in multiline text) and then redacted with one interval-merging pass over the same normalized text. Explicit known credentials (the API token and proxy environment credentials, including case-insensitive percent-encoded forms), colon auth headers (same-line and cross-line `Authorization`, `Proxy-Authorization`, `X-API-Key`, `X-Auth-Token`, covering Bearer, Basic, Digest, Negotiate and multi-parameter schemes), bare Bearer/Basic single credential tokens (including strict three-segment base64url JWTs) and non-empty URL authority userinfo are collected as byte intervals, sorted, merged and replaced once with a marker chosen to contain none of the known secrets. Proxy credentials must stay at least five bytes and five characters in every raw, normalized, de-formatted and flattened variant so short common words are not replaced. Transport and status errors are redacted while keeping their error chain. Credential-bearing links are dropped from views and output, and create form drafts keep their raw text while review, display and export show redacted text.

## Page experience

- The work package list page offers an **All / Overdue / Upcoming** due filter over the loaded work packages. It shows the active filter and the number of matching work packages among loaded work packages, excludes closed statuses from overdue and upcoming, and uses the dedicated `clear-due-filter` action to clear the filter. On UI version 2 and newer it uses a segmented control when every choice title is at most 12 characters (the all option uses the non-empty `all` sentinel value); older apps or longer titles get buttons. Apps before UI version 4 carry values in action ids such as `due-filter:<value>`, `detail:<id>` and `more:<offset>`. The filter survives opening a work package detail and returning, and entering and returning from work package creation. The full view state and push states degrade through a bounded chain that trims only optional navigation and presentation fields before falling back to the safe empty root state; create and review states never silently drop the pending subject, description, project/type links, dates or draft ID. Load more is mounted only when the complete next page state fits `wire.StateMost`. Filtering never turns a smaller match count into a false truncation notice; a sparse zero-match list with unscanned server pages says so honestly, and hitting the loaded-work-package cap reports the disclosure from the loaded count.
- A work package detail page offers a one-tap show/hide copyable **Markdown work package brief**. The export starts with a work package header carrying the ID and subject, includes localized project, type, status, start date and due date labels, and the redacted raw description with line breaks preserved. Whole lines are included only while the text stays within 2000 characters and 2000 bytes, adding a separator only after the first shown line so the last line never wastes a byte; when truncated it shows an honest exported-lines notice. UI version 4 and newer use a `code` component with `language: "markdown"`; older apps get code-styled text. The detail view keeps all components within `wire.ItemsMost`.

## Skill

`skills/openproject/SKILL.md` is a tier-neutral companion skill for the read-only tools and the write tool. It states that `openproject_create_work_package` modifies remote OpenProject data and is listed under `confirm_always`, and that whether an approval prompt is shown is decided by the runtime orchestration tier and the hub gate.

## Verify

```sh
go -C extensions/openproject test -race ./...
scripts/package.sh openproject
```

Synthetic HAL+JSON fixtures cover current-user filtering, pagination, project/type links, creation payload, localized views, replay, a failed final write with an unknown outcome, due focus buckets, project-scoped counts, single-pass redaction, due filtering across UI versions, state degradation, Markdown brief boundaries and locale completeness. No real account is used.

## Public API

[OpenProject API introduction](https://www.openproject.org/docs/api/introduction/), [collections](https://www.openproject.org/docs/api/collections/) and [work packages](https://www.openproject.org/docs/api/endpoints/work-packages/): `GET /api/v3/users/me`, `GET/POST /api/v3/work_packages`, `GET /api/v3/work_packages/{id}`, `GET /api/v3/projects`, and `GET /api/v3/types`. No new endpoints are used.
