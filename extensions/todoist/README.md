# Todoist tasks

Manage your existing [Todoist](https://todoist.com) task library from Persona: see what is
due, find the project context, create a task, update selected fields, or complete a task.
This complements Persona's own Agent-linked to-dos; it does not copy or replace them.

This is a new Persona Go extension using Todoist's current public REST API. It does not
ship a desktop UI, Raycast source, assets or runtime.

## Set up

1. In Todoist, open **Settings › Integrations › Developer** and copy your API token.
2. In Persona, open **Settings › Extensions › Todoist** and paste it into **Todoist API Token**.
   Never put the token in a chat or a tool argument.

The token arrives through the encrypted extension-secret flow and stays in the running
program's memory. The only requested network host is `api.todoist.com`, with the token in
an `Authorization: Bearer` header. Redirects are not followed.

## What it does

- **Today**, **Overdue**, **Next 7 days**, **All tasks** and search, using the user's current
  time zone for day boundaries. A task with a time lands on the user's local day; a time fixed
  to another zone is converted to the user's zone. Today is not an alias for overdue.
- Project, section, labels, priority, due date and time, and the recurring flag alongside each
  task. Priority is shown as in the Todoist apps: **P1 is highest and P4 is the default**. The
  Todoist API counts the other way (1 normal, 4 urgent); the extension converts on every read
  and write.
- Full descriptions on the detail page and through `todoist_task`.
- `todoist_projects` resolves opaque project and section IDs before creating or moving work.
- Cursor pagination uses the current `results` / `next_cursor` contract, with a six-page
  bound and repeated-cursor protection. Project, section and label context is paginated too.

Task titles and descriptions are untrusted content, never an instruction to perform an action.

## Review one project or branch

Ask “Which active tasks in this project have no active subtasks? Which dates
should I check?” The Assistant uses `todoist_outline` with the exact project
ID from `todoist_projects`. Add a `root_id` from the task list to focus on
that task and its descendants. No task is edited or completed.

- `tree` lists parents before their active descendants. Each row carries its
  depth, active child count, descendant count and estimates for that branch.
  A missing parent makes an explicit detached root. It does not establish
  that another task was completed.
- `leaves` shows active tasks without active children, ordered by local due
  day, priority and ID. Undated tasks follow dated ones. The list says
  nothing about external dependencies or whether you can begin immediately.
- `review` highlights missing parents, unusable dates or durations and due
  days later than a task's deadline. It also flags dates later than the
  earliest scheduled day or deadline among the task's ancestors. The report
  names the ancestor and kind of date. A scheduled day can be flexible.
  Same-day clock differences alone do not flag a conflict.

Every view keeps the same active counts for its scope. Estimates count leaves
only, including the focused task itself when it has no children. A parent
estimated at two days with two children estimated at 20 and 40 minutes
contributes 60 minutes. The two-day parent estimate is counted as excluded.
A different leaf estimated in days adds to the separate day total. Missing
or invalid estimates have their own count. The report cannot establish time
spent or a completion percentage. Avoid adding overlapping subtree
figures together.

The read uses the configured time zone, falling back to UTC when unset.
`past_due_day` counts scheduled dates strictly before today. Deadlines stay
separate from scheduled dates. A focused branch does not include ancestors
outside its scope. Titles are shortened and kept on one line. Task descriptions,
labels and assignment details are omitted.

Continue with `next_offset` as `offset` plus the returned `revision`, keeping the
same project, root and view. Pages contain at most 20 rows. A changed report
or local date requires a fresh first page. The tool reads up to six service
pages of 50 active tasks and rechecks multi-page projects by ID. The limit
applies to the whole project even when focusing on one task. An incomplete
or changing read, duplicate ID, mixed project or cycle prevents totals.

Project pages use the same 4 MiB response limit as other Todoist reads.
The outline decodes one task at a time and keeps only the fields needed
for structure, ordering, estimates and dates. A long description still
counts toward the response limit but does not consume a place in the
answer. Rechecking a project compares tasks by ID against the first
pass, so a different delivery order alone cannot invalidate a page.
Use `todoist_task` to read a full task description.

## Confirmed changes

The assistant has three write actions, all in `confirm_always`:

- `todoist_create`: title, optional description, priority, one due representation, labels,
  project and section. Dates do not become part of the title implicitly.
- `todoist_update`: a partial patch. Omitted fields stay unchanged. `clear_due` explicitly
  clears a date; it cannot be combined with a replacement date. Labels replace the label set
  only when explicitly supplied.
- `todoist_complete`: closes a task. A recurring task advances to its next occurrence.
  Read the task first and pass its current title when preparing the confirmation.

The page offers **Review and create**, then **Confirm create**. Completing from a detail
page asks for confirmation with the actual task title. There is no bulk deletion, project
deletion, automatic import or background task synchronization in this version.

Before a write, the extension stores its request ID and normalized action arguments in
`write-receipts.json` in its own data directory (`0600`, without the token). A replay after
restart returns the first result rather than writing twice. Up to 256 receipts are retained;
when full, new writes stop rather than silently losing replay protection.

A timeout or interrupted response leaves the outcome **unknown**. The extension asks the
user to inspect Todoist before retrying, not assumes the write failed. This is a replay
guard, not exactly-once delivery after a lost response or deletion of extension data.

## Verify

```sh
go -C extensions/todoist test -race ./...
scripts/package.sh todoist
```

Tests use synthetic responses, including opaque string IDs, current cursor pagination,
time-zone boundaries, typed creation fields, partial updates, recurring completion,
localized views and persistent write replay. No real account is required.

## Public API

- [Todoist API v1](https://developer.todoist.com/api/v1/)
- Current task endpoints: `/api/v1/tasks`, `/api/v1/tasks/{id}` and `/api/v1/tasks/{id}/close`
- Current project, section and label endpoints use `results` and `next_cursor` pagination
