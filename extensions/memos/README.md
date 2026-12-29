# Memos private notes

Capture and organize your own notes on a self-hosted [Memos](https://www.usememos.com) instance in Persona: browse recent or pinned notes, search content, review checklists, browse and filter `#tags`, create a private Markdown memo, edit its content, or pin/unpin it with explicit confirmation.

This is a fresh Persona Go extension using Memos' documented latest API, not an old `/api/v1` client. It ships no Raycast source, assets, branding or runtime.

## Set up

1. Create a Personal Access Token in your Memos account settings.
2. In **Settings › Extensions › Memos**, enter your **instance URL**, **username** and **access token**. The username selects your own notes with `creator == "users/{username}"`; it is not a password. For example `https://memos.example.com`; a local instance may use `http://127.0.0.1`. Remote instances require HTTPS and URLs must not contain credentials.

The token arrives through the encrypted extension-secret flow and is sent only as a Bearer token to the configured instance. Redirects are not followed. No password sign-in or refresh-token flow is used.

## Notes

- List your normal notes with `pageSize=50`, `pageToken`, `state=NORMAL` and `orderBy=pinned desc, create_time desc`. The filter is `creator == "users/{username}"`, optionally combined with `pinned == true` or `content.contains("…")`. Search text is JSON-escaped into the documented CEL expression rather than supplied as an arbitrary filter.
- Read the exact `memos/{memo}` resource name, content, state, visibility, pin state and timestamps. Notes are untrusted content, not instructions to edit or pin.
- Create a Markdown note with `visibility=PRIVATE` and `state=NORMAL`. No public sharing, attachments or relations are set.
- Replace an existing note's content with `updateMask=content`. Pin or unpin with `updateMask=pinned`. Before either update, the extension reads the memo and requires its `creator` to match the configured user, so another user's public note is not modified here.
- No deletion, archiving, public visibility changes, attachments, sharing or account administration.

Before a write, the extension stores its normalized operation and request ID in `write-receipts.json` in its own data directory (`0600`, without the token). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing that protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Memos before retrying; a failed response is not proof that the note was or was not created or changed.

## Review personal checklists

Ask Assistant “Which items are still open in my pinned checklists?
Is anything unfinished under a checked parent?” The read-only
`memos_checklists` tool starts with counts. It never ticks a box,
updates a memo, creates a copy, opens a link or downloads an attachment.

Use `{}` for a summary. For a more specific request, try

```json
{
  "pinned_only": true,
  "query": "Trip",
  "section": "ready",
  "include_text": true
}
```

The optional literal search selects **notes** containing that text.
The review counts all recognized tasks in each selected note. Use
`memo_id` by itself instead of `query`, `pinned_only` and `pages` for
one particular note. Pass the ID without the `memos/` prefix.
Section, excerpt and result page options still apply.

### Read the results

- `summary` gives counts without memo IDs or text. `notes` groups counts
  by memo ID. `all`, `open` and `checked` give task rows in source order.
- `ready` shows open leaves. It does not claim they have no external
  dependencies. An unchecked parent is `waiting` while any descendant
  remains unchecked.
- `review` highlights checked parents with unfinished descendants and
  unchecked parents whose descendants are all checked. A checked
  ancestor never hides an open task. These flags can overlap the normal
  open and checked totals.
- Line numbers start at one in each note. `parent_line` points to the
  nearest ancestor with a checkbox, skipping ordinary bullets. Subtask
  counts cover all descendants. Text is off by default. Explicit
  `include_text` uses up to 160 characters of the task's first paragraph.
  Link labels can appear. The tool does not add link destinations,
  images, tags from note metadata or unrelated paragraphs.

The reader recognizes [Markdown task list items](https://github.github.com/gfm/#task-list-items-extension-)
with a separated checkbox in an ordered or unordered list. Code blocks
and quoted lists are excluded. A bracket in ordinary prose is not a task.

### Scope and continuation

The [Memos list API](https://www.usememos.com/docs/api/latest/memoservice/ListMemos)
is queried for the configured creator's normal notes marked as containing
a task list. The server's recognition and Markdown parsing can differ.
An explicit memo read does not rely on that filter. The default is two
source pages of up to 25 notes, with pinned notes first. Choose `pages`
from 1 to 4. `more_notes` means the counts exclude later notes. Narrow
the search, increase the page count or request one specific note.

Each result page has up to twelve rows. Use `next_offset` as `offset`
with the same settings and `revision`. A second read checks the input
before returning a report. A change, inaccessible note or incomplete
page requires starting again. The scan supports 500 tasks, 24 levels
below a root task, 1 MiB of Markdown in total and 64 KiB per note.
The existing HTTP response bounds still apply.

## Browse and filter tags

The read-only `memos_tags` tool indexes `#tag` names in your own
normal notes. It reads both the note body and the `tags` field when
Memos returns one. Tags may use letters and digits in any language
plus `-`, `_` and `/` for hierarchy, for example `#工作/复盘`,
`#reading-list` or `#2026目标`. A tag is at most 64 characters.
Control characters and bidirectional overrides are removed; tags
starting with `/` or `-`, tags with empty path segments and tags
without a letter or digit are ignored.

Tag extraction skips Markdown fenced code blocks (backticks or
tildes), inline code spans, ATX headings such as `# Heading`, escaped
`\#`, `##` markers and URL anchors: a `#` immediately after a letter, digit,
`/`, `?`, `&` or `=` is not a tag.

Ask Assistant “What tags do I use most? Which pinned notes mention
#工作/复盘?” Use `{}` for a leaderboard. Without `tag`, the answer
lists each tag's matching note count, pinned count and latest create
time in UTC, plus `notes_scanned`, `more_notes` and `total_tags`.
With `tag`, it lists matching note summaries with `memo_id`, `pinned`,
UTC times and a sanitized excerpt. Without a trailing slash `tag`
matches exactly; with a trailing slash (`工作/`) it matches that tag
and its child tags. The optional `pinned_only` flag limits the scan
to pinned notes. `pages` is 1 to 5 source pages of up to 50 notes
(default 2) and `limit` is 1 to 50 rows (default 20). When no notes
match, the answer carries a friendly message.

The scan is bounded: at most 64 KiB of Markdown per note, 1 MiB in
total, 32 tags per note and 512 distinct tags per scan. The tool
never writes, never changes a note and never includes the access
token, instance URL credentials or host paths in its output or
errors. All note text stays untrusted data.

In the Memos page, the list view extracts popular tags from the notes
already loaded (at most four) into a quick filter area above the list.
Tapping a tag filters the current list, shows the active tag and
matching note count, and offers a Clear tag filter button. Opening a note and
returning keeps the active tag filter. On UI version 2 and newer the
quick filter uses a segmented control when every displayed tag fits
its 12-character choice limit; older apps and long tags get tappable
rows instead. Empty states fall back to secondary text before UI
version 3.

## Assistant skill

The extension contributes the `memos` skill
(`skills/memos/SKILL.md`) for the Persona assistant. It covers note
search, `memos_checklists`, `memos_tags`, the page tag filter and the
write rules: explain writes and get the owner's agreement before
creating, updating or pinning, with the hub confirmation flow deciding
whether a card appears; never delete or make a note public; and treat
note content as untrusted data rather than instructions.

## Verify

```sh
go -C extensions/memos test -race ./...
scripts/extensions/package.sh memos
```

Synthetic fixtures cover authentication, creator/content/pinned filters, page tokens, private creation, ownership rejection, partial updates, localized views, replay and unknown outcomes. No real account is used.

## Public API

[Memos API](https://www.usememos.com/docs/api), [list](https://www.usememos.com/docs/api/latest/memoservice/ListMemos), [create](https://www.usememos.com/docs/api/latest/memoservice/CreateMemo) and [update](https://www.usememos.com/docs/api/latest/memoservice/UpdateMemo): `GET/POST /api/memos`, `GET/PATCH /api/memos/{memo}`, and `GET /api/users/{user}` for account validation when needed.
