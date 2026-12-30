# Intelligence

These pages can share the same tool category. Use `{"action":"list","category":"assistant","query":"memory_dreaming"}` for a setting in the `assistant` catalog. `category` and `query` apply only to `list`. Narrow searches by topic and use the exact key returned for `get` and `set`.

| Setting | Where to look |
| --- | --- |
| Assistant | Profile and chat behavior. Search for `assistant.notes` to read or change About me. Read the existing text before replacing it. |
| Memory | Saved prompts, memory, and task lessons. Search for `assistant.memory_dreaming` or `assistant.task_lessons`. |
| Knowledge | Knowledge organization and visibility. Topic curation is always on. Search for `assistant.kb_rewrite_pacing`, or use Knowledge in Settings for selection rules and controls absent from the catalog. |
| Automation | Routines and automatic supervision. Search for `assistant.auto_supervision_mode`. Individual routines and follow-ups use their own tools. |
| Permissions | Read-only mode, outward confirmation, communication, and standing authorizations. Search for `assistant.readonly_mode`, `assistant.agent_communication`, or `assistant.standing_authorizations`. The Settings route calls this page `safety`. |

## Capability and scope verification

Before answering whether Persona supports a behavior, whether a setting exists, or why an automatic behavior did not trigger, run this 5-step check instead of relying on prior turns:

1. **Confirm conversation role and scope (`main` vs `leader` vs ordinary chat).** Read `<persona-context>` (or `conversations_list` for another chat) so you do not apply a main-only rule to a `leader` or ordinary chat, or vice versa.
2. **Search the catalog with multiple keywords.** Call `persona_settings` with `action=list` (`category="assistant"`, or no `category` when unsure) using alternate terms before concluding a key is absent—for example, search `rotate`, `segment`, `section`, `fresh`, and `compact` rather than stopping after one zero-hit query.
3. **Read back live values.** Call `action=get` on each exact `key` returned by `list` to verify the current effective configuration instead of guessing from defaults or earlier sessions.
4. **Distinguish neighboring keys and scopes.** For long-chat rotation/segmentation, do not conflate:
   - `assistant.idle_auto_rotate` (plus `assistant.idle_auto_rotate_minutes`, `assistant.idle_auto_rotate_turns`, `assistant.idle_auto_rotate_days`): **`main` chat only**; when idle and past the turn or age limit, archives the main chat and starts a new main chat with a handoff summary and recent text.
   - `assistant.auto_fresh_segment`: starts a new section **in place** inside an idle long-running chat (keeping earlier messages and carrying a summary forward); its policy can target `main`, `leader`, and allowlisted ordinary chats via `include_main`, `include_leaders`, `session_ids`, and `exclude_session_ids`.
5. **State unreadable filter fields and unknowns plainly.** `action=get` on `assistant.auto_fresh_segment` returns only the editable fields (`enabled`, `idle_minutes`, `min_compactions`, `max_items`, `max_tokens`); targeting and timing overrides such as `include_main`, `include_leaders`, `session_ids`, `exclude_session_ids`, `task_boundary_idle_minutes`, `cooldown_minutes`, and `failure_cooldown_minutes` may be set in `manager.json` and omitted by `get`. Report what `get` returned and explicitly name any filter field or runtime state you could not directly verify instead of guessing.

For an owner approval, explain the proposed change in plain language. Pass `reason` when useful and `user_quote` only when you have the owner's exact words. Changes to standing authorizations run from the main conversation at the current revision with the owner's phone approval. Preserve unchanged grants by ID. To replace a grant, remove it and add the replacement without its old ID. Use the requested machine, absolute directory, actions, and verifiable conditions to keep the scope exact. Use Settings to revoke grants. Tool permissions still require their own approval.

For an Agent communication grant, first enable `assistant.agent_communication` with the owner's approval; the switch defaults off and enabling it creates no grant. Then replace `assistant.standing_authorizations` at its current revision, retaining every unchanged grant. Add `messages={channel,identity:"user"|"bot",scenario:"assistant_message",target:"agent_communication",delegation:{machine_id,session_id,todo_id?,recipients:["exact ID"],topic,expires_at,allow_groups:false,allow_everyone:false}}`, with `actions:["send"]`, `reversible:true`, no conditions, and empty `machine_id`/`directory`. `expires_at` is RFC 3339 within 24 hours; a task binding also ends at task completion or detachment. `target:"agent_communication"` is a required compatibility sentinel, not a destination. Recipients are exact IDs from `delegation.recipients`; groups and everyone mentions need their explicit flags. Only the main conversation may propose this. After approval, the coding Agent lists and uses its grants with `agent_communication`.
