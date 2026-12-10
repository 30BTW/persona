---
name: persona-work
description: Use for complex delegation, reviews, repository bindings or issue/PR links, organizing conversations or Agents, and multi-step to-do edits.
---

# Managing work in Persona

## Quick dispatch

For a routine single task, call exposed `task_plan` from its schema. Each item in `tasks` needs `title`, `prompt`, `role`,
`readonly`, `user_requested`, and `why`. Add `goal` for read-only work or `done_when` for writable work.

Read-only work defaults to no workspace. Writable repo work defaults to an isolated branch when the checkout is busy.
Use `workspace: "new"` to request isolation.

## References

Call exposed tools directly. For deferred tools, pass the tool's `name` and its `arguments` object to `persona_call` where available. Otherwise use the runtime's tool search by name. Signatures mark optional fields with `?`.

- [Advanced task plans](references/task-plan.md) for splitting, continuing, linking or placing work.
- [Delegating within a space](references/delegate.md) for Agents that report only to that space.
- [To-dos and reminders](references/record.md) for recording or editing items and tracking concerns.
- [Progress and follow-up](references/progress.md) for scope changes, retries and task records.
- [Reviewing results](references/review.md) for verifying evidence and recording a verdict.
- [Agents and computers](references/agents-and-machines.md) for placement and Agent session changes.
- [Conversations](references/conversations.md) for organizing or messaging chats.
- [Repositories and links](references/repositories.md) for changing bindings and issue/PR associations.
