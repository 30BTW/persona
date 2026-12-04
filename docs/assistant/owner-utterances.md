# The owner's own words as a queue

Step 2 of #22393 (#22402); the design is `docs/design/proposals/owner-utterances.md`, sections 4 to 6. The manager keeps
each line the owner wrote, the moment it learns of it, as a pending row of `owner_utterances`, so a later triage can
sort it into a task. Nothing reads the queue yet: no setting, screen or word in the apps changes.

Audience: nobody sees it directly. It serves the owner who works with many Agents at once, through the triage and the
progress conversation that come next (steps 4 and 5).

## What counts as the owner's words

The queue does not decide who wrote a line. Its two writers keep exactly what rules already on main keep as the owner's,
and nothing else (`server/internal/assistant/ownerwords`, wired in `server/internal/assistant/owner_agent_words.go`):

| Writer | When | The rule it reuses | Channel, source |
| --- | --- | --- | --- |
| A user line of a Persona conversation | when the chat search index reads it (`searchRead`, within seconds of the line for a working conversation), right after the index stores the page and under the same write fence | `chatsearch.IndexText`: not another session's (`From`), not a message Persona wrote for the model (`prompts.ParseInjected`), not one it delivered for someone else (`prompts.ItemSource`, `prompts.DeliveredSource`; #22046, #22100); then `source.NotOwnerWords` (`ownerwords/source`), which the weekly review's `OwnerWords` and `owner_messages` use too: no command, nothing injected | `persona`, `owner_app` |
| A message the owner's app sent an Agent | when the hub reports it (`session.user_spoke`), before it is delivered | `noteOwnerAgentInput` with `source.OwnerInput` (#22076): the app's own message route from one of the owner's paired devices (`OwnerInputApp`), no command, nothing carrying someone else's provenance | `persona`, `owner_app` |

Lines left out:

- everything the rules above leave out: relays, notices, A2A deliveries, extension events, meeting batches, the weekly
  review's opening, Persona's own messages to the model, and sends through the Agent-message route (`personad agent
  send`), which cannot prove who wrote them (#22055);
- the health space: the search index never reads it, and an app send to a health-space session is skipped;
- Agent sessions' own transcripts: lines typed at a computer are step 3, reported by the node (`terminal`,
  `owner_typed`);
- a conversation line without a time, and one older than the retention (the index reads a new conversation's whole
  history).

Each row records its evidence as a JSON object: the `rule` that kept it (`chat_search_index` or `owner_input`), for an app
send the hub's `route` (`app`) and `principal` (`full_device`), the `client_msg_id` when the line carries one, and
`backfill` when the backfill command wrote it.

## The table

`owner_utterances` in the manager's database (`server/internal/db/migrations/manager/20261204071619_owner_utterances.sql`,
`server/internal/db/owner_utterances.go`), with the fields of the design's section 6.1:

| Field | Meaning |
| --- | --- |
| `id`, `at` | the line, and when it arrived (the transcript's time, or the hub's for an app send) |
| `channel` | `persona` or `terminal` |
| `machine_id`, `session_id`, `item_id` | where it is; unique together, so each line is kept once however often it is read |
| `tab_title`, `directory`, `conversation_title` | context the triage reads (an Agent's tab, working directory and title; a conversation's name) |
| `text` | the words, likely secrets masked, at most 8,000 characters |
| `source`, `evidence` | `owner_app` or `owner_typed`, and what the rule saw |
| `triage_state` | `pending`, `sorted` or `not_owner` |
| `triage`, `triage_reason`, `triage_model`, `triage_prompt_version`, `triaged_at` | the latest triage: `task:<id>`, `new:<id>`, `not_task` or `unsure` |
| `corrected`, `corrected_at` | the owner's own correction, in the triage's form; a later triage never overwrites it |

The item of a conversation line is its transcript item id. An app send has no transcript line yet when the hub reports
it, so its item is the send's client message id, or `at:<the hub's time>` without one; the node's report of terminal
lines (step 3) can then tell the line the send became by the same client message id. The work event that records an
app send (`owner_input`) now keeps the client message id too, so the backfill names a send as the writer at arrival
does.

The core package `server/internal/assistant/ownerwords/utterance` holds the queue's own rules: a line needs a place, a known time,
a channel, a source and words; a triage needs a verdict (a task id for `task` and `new_task`), a reason, a model and a
prompt version, and `not_owner` moves the line to that state; a reader names both ends of its window. Its adapter
`utteranceadapt` converts between the core, the rows and the port.

The package `ownerwords` (application layer) holds the writers, the port and the backfill behind a small `Host`: two of
`platform.Base`'s abilities (`Store`, `Logf`), so the manager's service is its host as it is. Which lines are the
owner's words is `ownerwords/source`'s rule (`NotOwnerWords`, `OwnerInput`), the one `owner_messages` and the weekly
review read too. The manager's root package only wires it, in `owner_agent_words.go` beside the owner-input record,
and calls it from the existing hooks, adding no file and no field to its service.
`ownerwords/ownerwordstest` is its fake host and in-memory database for tests.

## Masking

Before a line is stored, what looks like a secret or a token is masked with the sharing scrubber
(`transcript.SanitizeShareText`: private keys, bearer and basic credentials, `name=value` credentials, known token
formats, credentials in URLs). It is best effort, not a promise that no sensitive text remains. A line with nothing to
mask is kept exactly as written. Logs name only the computer a refused line came from, never its words.

## Retention and privacy

- Lines are kept 30 days, as long as `session_work_events`, and pruned in the same pass (`agents_work_tick.go`,
  `workKeep`), until the owner decides otherwise (the design's section 11).
- A Persona conversation the owner deletes takes its lines out of the queue (`finishDeletedConversation`). Its writes
  share the index's fence, so a page read as the conversation is deleted cannot put them back.
- A write that fails is logged (by computer, never with the words) and left out; it never holds up the index or the
  hub's report. The backfill can fill such a gap.
- The words stay in the manager's database. They are never pushed, never part of an event the apps or nodes receive,
  and no extension reads them: `modapi.OwnerUtterancePort` is handed only to built-in modules, and no module uses it
  yet.

## Reading the queue: `modapi.OwnerUtterancePort`

- `OwnerUtterances(query)`: one page of the lines that arrived in `[Since, Until)`, oldest first by (`at`, `id`). Both
  ends are required, so the same question reads the same lines again; `Sources` and `States` filter; `Limit` is 1 to
  500 (100 by default); a page's `Next` is the cursor of the next one.
- `SortOwnerUtterance(sort)`: records a triage's verdict, reason, model and prompt version over any triage before it.
  A line the owner corrected answers `ErrOwnerUtteranceCorrected`, an unknown id `ErrOwnerUtteranceMissing`, input the
  core refuses `ErrOwnerUtteranceInvalid`.

The Task Workspace's triage (step 4) and the weekly review read it next; the review's `OwnerWords` and
`OwnerAgentWords` move to it once its counts match theirs over a fixed window.

## Backfill and measurement

```sh
personad assistant owner-utterances backfill --since 2026-11-20T00:00:00Z --until 2026-12-04T00:00:00Z --dry-run --sample 20
```

(`persona-manager assistant owner-utterances …` runs the same code.) It reads the built-in manager's database as the
other `assistant` commands do and fills the queue for the window from what the manager already stores: the chat search
index's user lines (`assistant_search_items`, through `source.NotOwnerWords`) and the owner-input record
(`session_work_events` of kind `owner_input`, `source.OwnerInputEvent`). Every line goes through the same masking and core checks as at arrival,
and its evidence says `backfill`. Lines the stores never had are not found: a conversation the index has not read, an
app send from before #22076. The index keeps no client message id or conversation title, so a backfilled
conversation line has neither.

With `--dry-run` it opens the database read-only (`default_transaction_read_only`), writes nothing, needs no
`owner_utterances` table yet, and prints per channel, source and rule how many lines it read, would keep, left out and
found twice. `--sample N` adds N of the kept lines, spread evenly over the window, each with its time, rule, place and
masked words cut to 160 characters, for a hand check. Without `--dry-run` it also writes, and counts lines stored and
lines already there; it needs a build whose manager created the table.

## Rolling upgrade

The table is new and additive; a fresh database gets no rows. An older manager never reads it. The extra
`client_msg_id` in an `owner_input` event's detail is ignored by older readers, which read only `text`.
