# ClickUp assigned tasks

Work through your [ClickUp](https://clickup.com) tasks in Persona: see tasks assigned to you, read descriptions/status/due dates, summarize due and overdue work, filter the task list by due state, export a copyable Markdown task brief, choose a workspace/space/list to create a task, and update a task's status.

This is a fresh Persona Go extension using ClickUp's documented public API. It ships no Raycast source, assets, branding or runtime.

## Set up

1. Create a personal API key in ClickUp's user settings under **Apps**.
2. In **Settings › Extensions › ClickUp**, paste the **personal API key**. No workspace ID is required up front; the extension discovers the current user, workspaces, spaces and lists.

The key arrives through the encrypted extension-secret flow and is sent only in the `Authorization` header to the fixed `https://api.clickup.com/api/v2` host. Redirects are not followed.

## Tasks

- Discover the current user and workspaces. List open assigned tasks with `assignees[]=<current user>`, `page`, `order_by=updated` and `reverse=true`. A full page of 100 advances to the next page.
- Read exact task/list IDs, description, status, due/update dates, assignees and the original ClickUp link. Text is untrusted content, not instructions to create or modify tasks. A link is rendered only when it is a valid HTTPS `app.clickup.com` URL without credentials.
- Due dates are shown as a calendar day in the viewer's time zone on the page, and as RFC 3339 times in the user's time zone in tool output. ClickUp sends them as millisecond counts.
- Browse workspace spaces and active lists. Create a task assigned to the current user with a title and description in an exact list. Archived lists are rejected.
- Update only `status` in a partial `PUT`. No custom fields, assignee changes, deletion, bulk operations or workspace administration.

Write tools `clickup_create_task` and `clickup_update_status` modify remote ClickUp data and are listed under `confirm_always` in the extension manifest; the runtime orchestration tier and the hub gate decide whether an approval prompt is shown.

Before a write, the extension stores its normalized operation and request ID in `write-receipts.json` in its own data directory (`0600`, without the API key). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing that protection.

A timeout or lost response leaves the outcome **unknown**. Inspect ClickUp before retrying; a failed response is not proof that the task was or was not created or changed.

## Due and overdue focus

- `clickup_due` is a read-only assistant tool over the same bounded pagination of the existing assigned-task endpoint (`GET /team/{team_id}/task` with `assignees[]`, `page`, `order_by=updated`, `reverse=true` and `subtasks=true`). Arguments are strictly validated JSON: required `team_id`; optional `list_id` (exact list ID); optional `bucket` (`all` default, `overdue`, `today` or `upcoming`); optional `days` (`1` to `30`, default `7`, upcoming window); optional `pages` (`1` to `5`, default `2`) and optional `limit` (`1` to `50`, default `20`). Unknown fields, duplicate keys including Unicode case-folded conflicts, explicit null values, explicit empty strings, fractional or exponent numbers, out-of-range integers, invalid UTF-8 and lone UTF-16 surrogate escapes are rejected before any configuration check or request.
- The tool reads pages `0` through `pages - 1`, deduplicates task IDs, stops on an empty or short page, and reports whether more pages remain accurately. Counts come only from the scanned pages: tasks scanned, pages scanned, has more pages, scoped tasks, overdue, due today, upcoming within `days`, no due date, matched and shown. When `list_id` is supplied, every bucket and matched count is computed after filtering to that list, and only scoped tasks are listed, so tasks from other lists never mix into bucket counts or output; `tasks scanned` still reports all unique tasks read from the scanned pages while `scoped tasks` reports the filtered total.
- Classification uses UTC calendar days from ClickUp millisecond timestamps and an injectable clock, so results are deterministic under `TZ=UTC` and other local time zones. Overdue is before today, today is today, upcoming covers today through `days` days ahead, and missing or invalid timestamps count as no due date. Tasks whose status type is closed or done are excluded from overdue, today and upcoming counts and buckets. Matched tasks are sorted by due day ascending (undated last) and then task ID ascending. Output is bounded to 90000 characters and 90000 bytes by assembling whole task blocks within a budget that reserves the header and worst-case tail notice; the header reports the real emitted `showing` count, and stopping early is disclosed as `(output cap reached)`. At the maximum limit of 50 the notice asks to narrow `list_id`, `bucket` or `days` instead of raising the limit.
- All task text, IDs, due values, descriptions, list names and error text are normalized first (control characters, BiDi overrides, invisible format characters including U+200B and U+034F, variation selectors and Unicode format characters removed; line breaks kept in multiline text) and then redacted with one interval-merging pass over the same normalized text. Explicit known credentials (the API token and proxy environment credentials, including case-insensitive percent-encoded forms), colon auth headers (same-line and cross-line `Authorization`, `Proxy-Authorization`, `X-API-Key`, `X-Auth-Token`, covering Bearer, Basic, Digest, Negotiate and multi-parameter schemes), bare Bearer/Basic single credential tokens and non-empty URL authority userinfo are collected as byte intervals, sorted, merged and replaced once with a marker chosen to contain none of the known secrets. Proxy credentials must stay at least five bytes in every raw, normalized, de-formatted and flattened variant so short common words are not replaced. Transport and status errors are redacted while keeping their error chain. Credential-bearing links are dropped from views and output, and create/edit form drafts keep their raw text while review, display and export show redacted text.

## Page experience

- The task list page offers an **All / Overdue / Upcoming** due filter over the loaded tasks. It shows the active filter and the number of matching tasks among loaded tasks, and uses the dedicated `clear-due-filter` action to clear the filter. On UI version 2 and newer it uses a segmented control when every choice title is at most 12 characters (the all option uses the non-empty `all` value); older apps or longer titles get buttons. Apps before UI version 4 carry values in action ids such as `due-filter:<value>`, `detail:<id>`, `more:<page>`, `team:<id>`, `lists:<id>` and `create:<id>`. The filter survives opening a task detail and returning, and entering and returning from task creation. The full view state and push states degrade through a bounded chain so a state over `wire.StateMost` never breaks the page, falling back to the safe empty root state; Load more is mounted only when the complete next page state fits `wire.StateMost`. Filtering never turns a smaller match count into a false truncation notice; a sparse zero-match list with unscanned server pages says so honestly, and hitting the loaded-task cap reports the disclosure from the loaded count.
- A task detail page offers a one-tap show/hide copyable **Markdown task brief**. The export starts with a task header carrying the ID and title, includes localized status, due date and list labels, and the redacted description with line breaks preserved. Whole lines are included only while the text stays within 2000 characters and 2000 bytes, adding a separator only after the first shown line so the last line never wastes a byte; when truncated it shows an honest exported-lines notice. UI version 4 and newer use a `code` component with `language: "markdown"`; older apps get code-styled text. The detail view keeps all components within `wire.ItemsMost`.

## Skill

`skills/clickup/SKILL.md` is a tier-neutral companion skill for the read-only tools and the two write tools. It states that `clickup_create_task` and `clickup_update_status` modify remote ClickUp data and are listed under `confirm_always`, and that whether an approval prompt is shown is decided by the runtime orchestration tier and the hub gate.

## Verify

```sh
go -C extensions/clickup test -race ./...
scripts/package.sh clickup
```

Synthetic fixtures cover authentication, current-user assignment, workspace/space/list discovery, assignee filters, pagination, partial status updates, localized views, replay, unknown outcomes, due focus buckets, list-scoped counts, single-pass redaction, due filtering across UI versions, state degradation, Markdown brief boundaries and locale completeness. No real account is used.

## Public API

[ClickUp API](https://developer.clickup.com/reference): `GET /api/v2/user`, `GET /api/v2/team`, `GET /api/v2/team/{team_id}/space`, `GET /api/v2/space/{space_id}/list`, `GET /api/v2/team/{team_Id}/task`, `GET/PUT /api/v2/task/{task_id}`, `GET /api/v2/list/{list_id}`, and `POST /api/v2/list/{list_id}/task`. No new endpoints are used.
