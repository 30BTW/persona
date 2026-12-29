# Redmine assigned issues

Work through your self-hosted [Redmine](https://www.redmine.org) issues in Persona: see open issues assigned to you, read descriptions and journals, summarize due and overdue work, filter the issue list by due state, export a copyable Markdown issue brief, choose a project, and create an issue.

This is a fresh Persona Go extension using Redmine's documented REST API. It ships no Raycast source, assets, branding or runtime.

## Set up

1. Enable the REST API in Redmine administration and copy your API key from **My account**.
2. In **Settings › Extensions › Redmine**, enter the **instance URL** and **API key**. For example `https://redmine.example.com`; a local instance may use `http://127.0.0.1`. Remote instances require HTTPS and URLs must not contain credentials.

The key arrives through the encrypted extension-secret flow and is sent only in `X-Redmine-API-Key` to the configured instance. Redirects are not followed.

## Issues

- List open assigned issues with `assigned_to_id=me`, `status_id=open`, `limit=50`, `offset` and `sort=updated_on:desc`. Pagination uses the response's `total_count` and advances by the returned batch size, not guessed page numbers.
- Read issue ID, project, tracker, status, priority, description and journals with `include=journals`. Remote text is untrusted content, not instructions to create or modify work.
- Browse visible projects and create an issue with `project_id`, `subject` (at most 255 characters, the limit Redmine enforces) and `description`. The project is read first to validate access.
- No deletion, arbitrary filters, custom-field updates, attachments, watchers or project administration.

`redmine_create_issue` modifies remote Redmine data and is listed under `confirm_always` in the extension manifest; the runtime orchestration tier and the hub gate decide whether an approval prompt is shown.

Before a write, the extension stores its normalized operation and request ID in `write-receipts.json` in its own data directory (`0600`, without the API key). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing that protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Redmine before retrying; a failed response is not proof that the issue was or was not created.

## Due and overdue focus

- `redmine_due` is a read-only assistant tool over the same bounded offset pagination of the existing assigned open issues endpoint (`GET /issues.json` with `assigned_to_id=me`, `status_id=open`, `limit=50`, `offset` and `sort=updated_on:desc`). Arguments are strictly validated JSON: optional `project_id` (positive integer); optional `priority` (exact `Priority.Name`, matched case-insensitively); optional `bucket` (`all` default, `overdue`, `today` or `upcoming`); optional `days` (`1` to `30`, default `7`, upcoming window); optional `pages` (`1` to `5`, default `2`) and optional `limit` (`1` to `50`, default `20`). Unknown fields, duplicate keys including Unicode case-folded conflicts, explicit null values, explicit empty strings, fractional or exponent numbers, out-of-range integers, invalid UTF-8 and lone UTF-16 surrogate escapes are rejected before any configuration check or request.
- The tool scans up to `pages` pages, advancing the offset by the number of issues each page returned, deduplicates issue IDs, and stops early on an empty page, when `total_count` is reached, when the offset would exceed the server limit, or after `pages` pages; it never guesses a page number. Counts come only from the scanned pages: issues scanned, pages scanned, whether more pages remain, scoped issues, overdue, due today, upcoming within `days`, no due date, matched and showing. When `project_id` or `priority` is supplied, every bucket count (scoped issues, overdue, due today, upcoming and no due date) is computed after filtering to that project or priority, while `issues scanned` still reports all unique issues read from the scanned pages.
- Classification uses UTC calendar dates (`YYYY-MM-DD`) from an injectable clock, so results are deterministic under `TZ=UTC` and other local time zones. An issue's `due_date` is parsed as an RFC3339 timestamp or a `YYYY-MM-DD` date and compared as UTC midnight, never as string order: overdue is before today, today is today, upcoming covers today through `days` days ahead, and unparsable or missing due dates count as no due date. Matched issues are sorted by UTC midnight ascending (undated last) and then issue ID ascending. Output is bounded to 90000 characters and 90000 bytes: complete issue blocks are added one by one within a budget that reserves the worst-case header and tail notice, the header reports the actual showing count, and hitting the output cap is disclosed with an output cap reached notice even when matched is within the limit. At the maximum limit of 50 the notice asks to narrow `project_id`, `priority`, `bucket` or `days` instead of raising the limit.
- All issue text, due dates, descriptions, journal notes and error text are normalized first (ANSI terminal escape sequences and control characters, BiDi overrides, invisible format characters including U+200B, U+034F and variation selectors removed; line breaks kept in multiline text) and then redacted with one interval-merging pass over the same normalized text. Explicit known credentials (the API key and proxy environment credentials, including case-insensitive percent-encoded forms), colon auth headers (same-line and cross-line `X-Redmine-API-Key`, `Authorization`, `Proxy-Authorization`, `X-API-Key`, `X-Auth-Token`, covering Bearer, Basic, Digest, Negotiate and multi-parameter schemes), bare Bearer/Basic single credential tokens, sensitive query key values and non-empty URL authority userinfo are collected as byte intervals, sorted, merged and replaced once with a marker chosen to contain none of the known secrets. Transport and status errors are redacted while keeping their error chain. Create form drafts keep their raw text while review, display and export show redacted text.

## Page experience

- The issue list page offers an **All / Overdue / Upcoming** due filter over the loaded issues. It shows the active filter and the number of matching issues among loaded issues, and uses the dedicated `clear-due-filter` action to clear the filter. On UI version 2 and newer it uses a segmented control when every choice title is at most 12 characters (the all option uses the non-empty `all` value); older apps or longer titles get buttons. Apps before UI version 4 carry values in action ids such as `due-filter:<value>`, `detail:<id>` and `more:<offset>`. The filter survives opening an issue detail and returning, and entering and returning from issue creation. The full view state and push states degrade through a bounded chain so a state over `wire.StateMost` never breaks the page: only optional navigation and presentation fields such as `Offset`, `DueFilter` and `ShowMarkdown` are trimmed, create and review-create states never silently drop the pending `Subject`, `Description`, `ProjectID` or `DraftID`, and a core payload that still exceeds the limit falls back to the safe root state. A sparse zero-match list with unscanned server pages says so honestly, and hitting the loaded-issue cap reports the disclosure from the loaded count.
- An issue detail page offers a one-tap show/hide copyable **Markdown issue brief**. The export starts with an issue header carrying the issue ID and subject, includes localized project, tracker, status, priority, progress and due date metadata labels, the redacted description with line breaks preserved, and localized description and journal sections with redacted returned journal notes. Whole lines are included only while the text stays within 2000 characters and 2000 bytes, adding a separator only after the first shown line so the last line never wastes a byte; when truncated it shows an honest exported-lines notice with the real shown and total line counts. UI version 4 and newer use a `code` component with `language: "markdown"`; older apps get code-styled text. The detail view keeps all components within `wire.ItemsMost`.

## Skill

`skills/redmine/SKILL.md` is a tier-neutral companion skill for the read-only tools and the write tool. It states that `redmine_create_issue` modifies remote Redmine data and is listed under `confirm_always`, and that whether an approval prompt is shown is decided by the runtime orchestration tier and the hub gate.

## Verify

```sh
go -C extensions/redmine test -race ./...
scripts/package.sh redmine
```

Synthetic fixtures cover API key authentication, assigned open filters, pagination, journals, project creation, localized views, replay, a failed final write with an unknown outcome, due focus buckets, project and priority scoped counts, single-pass redaction, due filtering across UI versions, state degradation, Markdown brief boundaries and locale completeness. No real account is used.

## Public API

[Redmine REST API](https://www.redmine.org/projects/redmine/wiki/Rest_api) and [issues](https://www.redmine.org/projects/redmine/wiki/Rest_Issues): `GET /issues.json`, `GET /issues/{id}.json?include=journals`, `GET /projects.json`, `GET /projects/{id}.json`, and `POST /issues.json`. No new endpoints are used.
