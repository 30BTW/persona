# Collaboration roles and turn checkpoints

Two Labs trials extend a task and a session without changing the defaults: **Collaboration roles** gives a task an
ordered, durable multi-role stage pipeline and an in-task role hot-swap; **Workspace checkpoint rewind** restores a
turn's working tree from its hidden Git ref after the conversation was rewound. Both are off until the owner turns them
on in Settings › Labs, and while off they make no request and change no screen or menu.

## Collaboration roles (Labs `collaboration_roles`)

### The document

One `todo_role_pipelines` row per to-do (`server/internal/db/migrations/manager`), a JSON document served by the
manager:

```json
{
  "todo_id": "todo_…",
  "stages": [
    {"id": "investigate", "kind": "investigate", "role": "@codeinsight", "readonly": true, "contract": {"artifact": true}},
    {"id": "implement", "kind": "implement", "role": "@dev", "worktree": true, "contract": {"commit": true}},
    {"id": "review", "kind": "review", "role": "@review", "contract": {"commit": true, "verdict": true}}
  ],
  "max_rework_rounds": 2,
  "state": "running",
  "current": 1,
  "rework_rounds": 0,
  "attempts": [],
  "reworks": [],
  "hot_swaps": []
}
```

The catalog (`GET /api/v1/assistant/collaboration-roles`) names the generic roles — `@codeinsight` (read-only
investigation), `@dev` and `@fast` (implementation in an isolated worktree), `@review` (review of the exact commit) —
and the standard runtime each starts on. A stage's defaults follow its kind: investigate is read-only and hands on an
artifact; implement isolates the worktree and hands on a commit; review names the exact commit and a `pass` or
`changes` verdict. The last stage must be a review.

### Receipts and progression

An agent reports a stage with `report_to_supervisor`: `head` (a full 40- or 64-character commit SHA) for implement and
review, `artifact_ref` for investigate, and `verdict` (`pass` or `changes`) for review. A review must name the exact
commit the implementing stage reported. A receipt is accepted only when the stage's contract holds; an accepted
non-final stage advances the pipeline and the next stage's prompt is sent to the agent already working the task. The
final review's `pass` moves the pipeline to `pending_review`; nothing is inferred from an agent merely stopping.

A review's `changes` sends the work back to the previous stage, at most `max_rework_rounds` times, carrying the review's
findings, the commit and the summary. At the cap, or on a blocked report, the pipeline moves to `needs_user`.

The same transitions are available over REST for apps and tests:

| Route | Meaning |
| --- | --- |
| `GET /api/v1/todos/{id}/pipeline` | the document, 404 when none |
| `POST /api/v1/todos/{id}/pipeline` | create it (the default Bug Fix template from the task screen uses this) |
| `POST /api/v1/todos/{id}/pipeline/receipt` | one stage receipt; answers the decision |
| `POST /api/v1/todos/{id}/pipeline/hot-swap` | switch the current stage's role in place |
| `POST /api/v1/todos/{id}/pipeline/cancel` | stop it |

Every write is compare-and-set on the row's revision, so a receipt based on a stale view is refused (`pipeline_conflict`)
and retried once. The document survives a Manager restart because the row is the state.

### In-task role hot-swap

`hot-swap` changes the current stage's role (and optionally its runtime, model or launcher) without opening a session:
the workspace, the worktree and the permission ceiling stay. The agent already working the task receives a compact
handoff with the previous stage's last accepted conclusion and any open rework findings; `handoff_sent` records whether
the node confirmed the send. Side sessions keep working as before.

## Workspace checkpoint rewind (Labs `workspace_checkpoint_rewind`)

A finished turn's working tree is already captured in a hidden commit under
`refs/persona/checkpoints/<session>/<turn>` (`server/internal/node/checkpoint.go`). With this switch on, the message
Rewind menu loads the session's checkpoints (`GET /api/v1/sessions/{mid}/{sid}/checkpoints`) and offers **Code and
conversation (checkpoint)** beside **Conversation only**. Choosing it sends `checkpoint_turn` with
`restore: "code_and_conversation"`.

The hub makes the order safe:

1. The target turn is proved to exist on the node before anything moves.
2. The conversation is rewound first (the existing node `session.rewind`).
3. Only after that succeeds is the working tree restored from the checkpoint.

A conversation rewind that fails or is blocked leaves every file untouched. A restore writes a safety snapshot first,
`refs/persona/checkpoints/<session>/pre-restore-<unixnano>`, so the restore itself is reversible, then puts back the
files that differ and removes the untracked files created after the turn. It uses a private index throughout: HEAD,
branches, the real index, commit history and unrelated repositories are never modified. The answer carries the restored
files, their counts and the backup ref; the rewound prompt goes back into the composer.

When the switch is off, no checkpoint read is made, the menu shows its existing two choices, and the first screen
bundle is unchanged: both the checkpoint loader and the role pipeline UI are loaded on demand.

## Rollout

Both switches are per-assistant, saved with the usual compare-and-set (`expected_collaboration_roles`,
`expected_workspace_checkpoint_rewind`). Turning one off hides its UI and stops its new work; stored pipelines and
checkpoint refs stay. The collaboration routes refuse with `collaboration_roles_off` while their switch is off.
