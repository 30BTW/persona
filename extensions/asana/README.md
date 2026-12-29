# Asana personal tasks

Work through your [Asana](https://asana.com) tasks in Persona: choose a workspace, review incomplete tasks assigned to you, read dates, projects and notes, summarize due and overdue work, filter the task list by due state, export a copyable Markdown task brief, create a task, or mark one complete.

This is a fresh Persona Go extension using Asana's public REST API and official OpenAPI specification. It ships no Raycast source, assets, branding or runtime.

## Set up

1. Create a personal access token in Asana with the permissions needed for your tasks.
2. In **Settings › Extensions › Asana**, paste the **Asana personal access token**. No workspace ID or URL is needed up front; the page lists workspaces visible to the token.

The token arrives through the encrypted extension-secret flow and is sent only as a Bearer token to the fixed `https://app.asana.com/api/1.0` host. Redirects are not followed. Task content is untrusted text, not instructions to create or complete tasks.

## Tasks

- List visible workspaces, active projects and assigned incomplete tasks using `limit=100`, `offset` and the API's returned `next_page.offset`. Offsets remain opaque; the extension never constructs one.
- Read exact task GIDs, title, notes, due date/time, completion state, assignee, projects and the original Asana link when it is a valid HTTPS `app.asana.com` URL without credentials.
- Create a task assigned to the current user (`assignee=me`) with a title, notes, optional `YYYY-MM-DD` due date and optional project. The project is checked to be active and in the selected workspace before creating the task.
- Complete a task with a partial `PUT` containing only `completed: true`. Other fields, project memberships, notes and dates are not overwritten.
- No deletion, reopening, bulk changes, attachments, project/workspace administration or guessed endpoint paths.

Write tools are listed under `confirm_always` in the extension manifest; the runtime orchestration tier and the hub gate decide whether an approval prompt is shown.

Before a write, the extension stores its normalized operation and request ID in `write-receipts.json` in its own data directory (`0600`, without the token). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing that protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Asana before retrying; a failed response is not proof that the task was or was not created or completed.

## Due and overdue focus

- `asana_due` is a read-only assistant tool over the same bounded offset pagination of the existing assigned-task endpoint (`GET /tasks` with `workspace`, `assignee=me` and `completed_since=now`). Arguments are strictly validated JSON: required `workspace_gid`; optional `project_gid` (exact project GID); optional `bucket` (`all` default, `overdue`, `today` or `upcoming`); optional `days` (`1` to `30`, default `7`, upcoming window); optional `pages` (`1` to `5`, default `2`) and optional `limit` (`1` to `50`, default `20`). Unknown fields, duplicate keys including Unicode case-folded conflicts, explicit null values, explicit empty strings, fractional or exponent numbers, out-of-range integers, invalid UTF-8 and lone UTF-16 surrogate escapes are rejected before any configuration check or request.
- The tool scans up to `pages` pages of the opaque `offset` cursor, deduplicates task GIDs, skips completed tasks and stops on an empty, repeated or cyclic offset. Counts come only from the scanned pages: tasks scanned, pages scanned, whether more pages remain, scoped tasks, overdue, due today, upcoming within `days`, no due date, matched and shown. When `project_gid` is supplied, every bucket count (scoped tasks, overdue, due today, upcoming and no due date) is computed after filtering to that project, while `tasks scanned` still reports all unique tasks read from the scanned pages.
- Classification uses UTC calendar dates (`YYYY-MM-DD`) from an injectable clock, so results are deterministic under `TZ=UTC` and other local time zones. A task's `due_at` RFC3339 timestamp or `due_on` date is classified by its UTC day: overdue is before today, today is today, upcoming covers today through `days` days ahead, and unparsable or missing dates count as no due date. Matched tasks are sorted by due time ascending (undated last) and then GID ascending. Output is bounded to 90000 characters and 90000 bytes with room for a trailing truncation ellipsis. At the maximum limit of 50 the notice asks to narrow `project_gid` or `bucket` instead of raising the limit.
- All task text, GIDs, due values, notes, project names and error text are normalized first (control characters, BiDi overrides, invisible format characters including U+200B and variation selectors removed; line breaks kept in multiline text) and then redacted with one interval-merging pass over the same normalized text. Explicit known credentials (the access token and proxy environment credentials, including case-insensitive percent-encoded forms), colon auth headers (same-line and cross-line `Authorization`, `Proxy-Authorization`, `X-API-Key`, `X-Auth-Token`, covering Bearer, Basic, Digest, Negotiate and multi-parameter schemes), bare Bearer/Basic single credential tokens, non-empty URL authority userinfo and credential key=value pairs are collected as byte intervals, sorted, merged and replaced once with a marker chosen to contain none of the known secrets. Transport and status errors are redacted while keeping their error chain. Credential-bearing links are dropped from views and output, and create/edit form drafts keep their raw text while review, display and export show redacted text.

## Page experience

- The task list page offers an **All / Overdue / Upcoming** due filter over the loaded tasks. It shows the active filter and the number of matching tasks among loaded tasks, and uses the dedicated `clear-due-filter` action to clear the filter. On UI version 2 and newer it uses a segmented control when every choice title is at most 12 characters (the all option uses the non-empty `all` value); older apps or longer titles get buttons. Apps before UI version 4 carry values in action ids such as `due-filter:<value>`, `detail:<gid>` and `more:<offset>`. The filter survives opening a task detail and returning, and entering and returning from task creation. The full view state and the create push state degrade through a bounded chain so a state over `wire.StateMost` never breaks the page; Load more is mounted only when the complete next page state fits `wire.StateMost`. Filtering never turns a smaller match count into a false truncation notice; a sparse zero-match list with unscanned server pages says so honestly, and hitting the loaded-task cap reports the disclosure from the loaded count.
- A task detail page offers a one-tap show/hide copyable **Markdown task brief**. The export starts with a task header carrying the GID and title, includes localized due date, project and status metadata labels, and the redacted notes with line breaks preserved. Whole lines are included only while the text stays within 2000 characters and 2000 bytes, adding a separator only after the first shown line so the last line never wastes a byte; when truncated it shows an honest exported-lines notice. UI version 4 and newer use a `code` component with `language: "markdown"`; older apps get code-styled text. The detail view keeps all components within `wire.ItemsMost`.

## Skill

`skills/asana/SKILL.md` is a tier-neutral companion skill for the read-only tools and the two write tools. It states that `asana_create_task` and `asana_complete_task` modify remote Asana data and are listed under `confirm_always`, and that whether an approval prompt is shown is decided by the runtime orchestration tier and the hub gate.

## Verify

```sh
go -C extensions/asana test -race ./...
scripts/package.sh asana
```

Synthetic fixtures cover authentication, workspace/project/task pagination, opt-in task fields, cross-workspace project rejection, partial completion, localized pages, replay, unknown outcomes, due focus buckets, project-scoped counts, single-pass redaction, due filtering across UI versions, state degradation, Markdown brief boundaries and locale completeness. No real account is used.

## Public API

[Asana API](https://developers.asana.com/reference) and [official OpenAPI specification](https://raw.githubusercontent.com/Asana/developer-docs/master/defs/asana_oas.yaml): `GET /api/1.0/workspaces`, `GET /api/1.0/projects`, `GET /api/1.0/projects/{project_gid}`, `GET/POST /api/1.0/tasks`, and `GET/PUT /api/1.0/tasks/{task_gid}`. No new endpoints are used.
