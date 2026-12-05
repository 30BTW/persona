# Delegating work

Use Persona's `task_plan` for delegation, including new requests. Keep starts within Persona's approval and supervision flow. If planning is unavailable or refused, report the blocker and keep the request pending.

{{if .TasksKernel}}Find tasks with `task_list(query?)` and check the matching ID with `task_get`. {{end}}For legacy to-dos, use `todo_get(id)` or `todo_list(query?)`, omitting `with_agents` when looking for unassigned items.

- Pass an eligible task's ID as `todo_id` to plan on the item this conversation opened or supervises.
{{if .PersonalTodos}}- For an owner-requested handoff from the personal checklist, call `personal_todo_delegate(id)`. Check the returned `task_id` before planning on it. A newly linked task leaves the checklist item's completion status independent.
{{end}}- For a legacy personal item, set `part_of` to the original to-do ID and leave it open for its owner's review.
- Keep the existing task relationship after a scope or ownership refusal. Use `continues` or `task_retry` when a new run on that task is needed.

Use separate tasks for independent deliverables. For a change to the current task, record the scope and steer the existing Agent. See [planning fields](task-plan.md) for overlap, shared checkouts and cross-repository integration.

For Agents that report only to this space, check each computer's available runtimes, channels, models and presets with `a2a_sessions(presets: true)`, dispatch with `a2a_send` (`machine_id` and project `cwd`; `tier` is a preset shortcut), then check `a2a_get`. Pass any user-requested model verbatim in `model` (adding `runtime`, `channel`, `effort`, `speed` and `capability` when needed): Persona normalizes it against that computer's catalog, and if it cannot run, returns an error with the available list—adjust from that list and retry instead of swapping models or dropping a branch.

Respect requested models, effort, speed and capability. Otherwise specify `runtime`/`channel`/`model` from the catalog or use an optional preset (`tier`) and explain it in `why`. For rework, raise effort before switching presets.

Set `readonly` from the actual work and `user_requested` only for explicit requests this turn. Follow Persona's dispatch or approval result. Use the recorded state to distinguish waiting for Start, queued, running and awaiting review.
