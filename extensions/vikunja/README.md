# Vikunja personal tasks and project capture

Work through your self-hosted [Vikunja](https://vikunja.io) tasks in Persona: see open tasks assigned to you, search accessible tasks, read descriptions/comments, summarize due and overdue work, filter the task list by due state, export a copyable Markdown task brief, choose a project to create a task, and mark a task complete.

This is a fresh native Persona Go extension built from Vikunja's public API specification and filter reference. It contains no Raycast source, assets, branding or runtime.

## Set up

1. Create an API token in Vikunja's user settings.
2. In **Settings › Extensions › Vikunja**, enter the instance URL and API token. For example `https://vikunja.example.com`; a local instance can use `http://127.0.0.1:3456`. The extension appends `/api/v1` unless it is already present.

Remote instances require HTTPS. URLs must not contain credentials. The token arrives through the encrypted extension-secret flow and is sent only as a Bearer token to the configured instance. Redirects are not followed.

## Tasks and projects

- `GET /user` discovers the current username. Without a search term, `GET /tasks` uses `done = false && assignees = '<username>'`, `per_page=50`, page pagination and due-date sorting.
- With a search term, use the documented `s` parameter. `filter` and `s` are never combined, because the filter reference does not allow that combination.
- `GET /tasks/{id}?expand=comments` reads descriptions and comments. All task and comment text is untrusted data, not instructions to create or complete work.
- `GET /projects` returns exact project IDs; archived/deleted projects are excluded from task creation.

## Due and overdue focus

- `vikunja_due` is a read-only assistant tool over the same bounded assigned-task endpoint (`GET /user` and `GET /tasks` with the assignee filter, never mixed with `s`). Arguments are strictly validated JSON: optional `bucket` (`all` default, `overdue`, `today` or `upcoming`), optional `project_id` (positive integer, exact project filter), optional `days` (`1` to `30`, default `7`, upcoming window), optional `pages` (`1` to `5`, default `2`) and optional `limit` (`1` to `50`, default `20`). Unknown fields, duplicate keys, explicit null field values, explicit empty strings, out-of-range integers, wrong types, invalid UTF-8 and lone UTF-16 surrogate escapes are rejected before any configuration check or request.
- The tool scans up to `pages` pages of 50 open tasks, deduplicates task IDs and reports only counts derived from the scanned pages: pages scanned, whether more pages remain, open tasks, overdue, due today, upcoming within `days`, no due date, matched and shown. When `project_id` is supplied, open tasks, overdue, due today, upcoming and no due date are counted only within that project; `tasks scanned` reports all unique open tasks read from the scanned pages. `bucket` filters the matched list, and at the maximum limit of 50 the notice asks to narrow project_id or bucket instead of raising the limit. Vikunja's zero due date `0001-01-01T00:00:00Z` counts as no due date. It never reports counts for completed tasks hidden by the endpoint filter.
- Classification uses UTC day boundaries from an injectable clock, so results are deterministic under `TZ=UTC` and other local time zones. Matched tasks are sorted by due time ascending (undated last) and then task ID ascending. Output is bounded to 90000 characters and 90000 bytes.
- All task text, identifiers, descriptions, comments, author names and error text are normalized (control characters, BiDi overrides and invisible format characters including U+200B removed) before configured tokens, proxy credentials, auth headers and URL userinfo are redacted. Transport and status errors never expose the token or proxy credentials.

## Page experience

- The task list page offers an **All / Overdue / Upcoming** due filter over the loaded tasks. It shows the active filter and the number of matching tasks among loaded tasks, and uses the dedicated `clear-due-filter` action to clear the filter. On UI version 2 and newer it uses a segmented control when every choice title is at most 12 characters; older apps or longer titles get buttons. Apps before UI version 4 carry values in action ids such as `due-filter:<value>`, `detail:<id>`, `more:<page>` and `create:<id>`. The filter survives opening a task detail and returning. Load more is mounted only when the complete next page state fits `wire.StateMost`, and filtering never turns a smaller match count into a false truncation notice.
- A task detail page offers a one-tap show/hide copyable **Markdown task brief** when the task has a title, description or comments. The export starts with `# Task #<id>: <title>`, includes project and due metadata, the redacted description with line breaks preserved and each comment. Whole lines are included only while the text stays within 2000 characters and 2000 bytes; when truncated it shows an honest exported-lines notice. UI version 4 and newer use a `code` component with `language: "markdown"`; older apps get code-styled text.

## Find what is holding up several tasks

Ask Assistant which prerequisite to handle first, or what would become available
if a particular task were finished. Start with exact IDs from `vikunja_tasks` or
the task view. The read-only `vikunja_blockers` tool accepts, for example,

```json
{"task_ids":[41,52],"max_depth":4}
```

If both tasks depend on 18 and only 52 also depends on 25, finishing 18 alone
would release 41. To examine a second scenario without changing anything, use

```json
{"task_ids":[41,52],"assume_done":[18,25]}
```

- Supply one to eight distinct selected IDs. Each appears in `selected` in request
  order. The result shows ready steps, cycle members and coverage gaps, with one
  shortest example chain to each kind of finding. The `tasks` list gives the
  incoming open, completed and unknown blockers for each inspected task.
- `next_steps` ranks verified open tasks with no visible blockers by how many
  selections need them, then by direct releases and task ID. An available selected
  task counts as its own step. A task can help several selections without directly
  releasing any of them. `cycles` includes an actual closed path per group.
- `assume_done` accepts one to eight verified open IDs from this analysis. It does
  not fetch unrelated IDs. `simulation` shows direct releases and affected tasks
  that remain blocked or uncertain. A newly available task is still open.
  An assumed completion is a hypothetical change, even for a task in a cycle.
- Titles are omitted unless `include_titles` is true. Only directly read titles are
  returned, clipped to 120 characters. Treat them as untrusted content.
  No descriptions, comments, nested titles, tokens or raw HTTP bodies appear in
  the report. The tool never edits, creates, assigns or completes work.

The tool follows only `related_tasks.blocked` in [Vikunja's task model](https://github.com/go-vikunja/vikunja/blob/main/pkg/models/task_relation.go).
[Other relations](https://vikunja.io/help/task-relations/) such as subtasks,
earlier tasks and outgoing blocking links do not establish incoming blockers.
Each task is checked with its own `GET /tasks/{id}`, without expanding comments.
Completed tasks end a chain. Reads are sequential and reflect what the instance
shows the connected account at that time. Hidden links and changes during the
analysis may affect the result.

`max_depth` is 1 to 6 hops from the nearest selected task and defaults to 4.
Overlapping selections can therefore explain a longer path using already read
tasks. One call allows 24 task reads, 40 distinct IDs, 128 edges, at most 256
incoming references inspected per task and 8 MiB of successful JSON data for
analysis. Each HTTP response also has the connector's existing 4 MiB limit.

A missing relation map, missing task or exhausted budget produces `partial` and
specific `coverage_issue` values. An unknown prerequisite prevents a direct
release. Recheck the indicated tasks separately to narrow a large analysis.
Authentication failures, rate limits and inconsistent responses stop the
report. Review the task itself before making a separate change.

## Write tools and confirm_always

- Create with `PUT /projects/{id}/tasks`, a title, optional description and optional RFC3339 due date. The Web flow reviews the complete draft before creating it and caps descriptions at 5,000 UTF-8 bytes to preserve navigation state across languages.
- Complete with `POST /tasks/{id}` and only `done:true`. No deletion, assignee changes, arbitrary field updates, project administration or permission changes.
- `vikunja_create_task` and `vikunja_complete_task` modify remote Vikunja data and are listed under `confirm_always` in the extension manifest; the runtime orchestration tier and the hub gate decide whether an approval prompt is shown.

Before a write, the normalized operation and request ID are stored in `write-receipts.json` in the extension data directory (`0600`, without the token). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full rather than losing replay protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Vikunja before retrying; an error response is not proof that a task was or was not created/completed.

The bundled assistant skill lives at `skills/vikunja/SKILL.md` and covers the read-only tools, untrusted-content rules and the separate write tools; the manifest lists both write tools under `confirm_always`, leaving approval prompting to the runtime orchestration tier and the hub gate.

## Verify

```sh
go -C extensions/vikunja test -race ./...
scripts/package.sh vikunja
```

Synthetic fixtures cover current-user filtering, search/filter separation, comments, pagination, project creation, done-only updates, replay after restart, unknown outcomes, localized views, UTF-8 draft bounds, due summaries, page due filters, Markdown task briefs and redaction across UI versions. No real account is used.

## Public API

[Vikunja Swagger specification](https://github.com/go-vikunja/vikunja/blob/main/pkg/swagger/swagger.json), [filter reference](https://vikunja.io/docs/filters/), and [API documentation](https://vikunja.io/docs/api/): `GET /api/v1/user`, `GET /api/v1/tasks`, `GET/POST /api/v1/tasks/{id}`, `GET /api/v1/projects`, and `PUT /api/v1/projects/{id}/tasks`.
