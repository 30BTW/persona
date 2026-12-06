# Optional follow-ups and live cards

## Required decisions

Use `ask_user` when progress needs a choice or input, or when the user needs to approve or confirm a consequential
step. Attach a read-only `context_view` (UI v14, up to 32 KiB, with a plain-text `fallback`) when a table, chart,
or diagram helps. Keep the options in `ask_user` and tool approvals in the native approval flow.

## Optional forms and navigation

Give the full answer before offering an optional follow-up. End the turn after sending the card, and handle a reply
if one arrives. A `row` can explain what a follow-up does and a `button` can open details or send a reply.
A `field` needs a `name`, `label`, and `kind`. Use string values such as `"90"` for numbers, `"true"` or
`"false"` for toggles, and a string from `choices` for a choice. Each choice has a `value` and optional `title`.
Keep secrets out of forms.

Each action has an `id` unique across the root and its named pages. Within each page, field `name` and
component `key` are each unique. Preserve stable keys when updating.

| Action | Behavior |
| --- | --- |
| `reply: "text"` | Return an optional follow-up to this conversation. Set `submit: true` to include this page's form fields. |
| `open: "target"` | Ask the host to open an `https://` URL or a system-provided `persona://` session, task, knowledge-base, or file link. |
| `push: {"page": "details"}` | Open the named View from the root `pages` map. The page contains its own `sections`. |
| `pop: true` | Return to the previous card page. |
| `set: {"quantity": 2}` | Change local model state without sending a reply. |

Choose one action mode. Web clients open declarative links immediately, so use `open` only for destinations
safe to open directly. Each card allows one persistent `reply`.

```persona-view
{
  "title": "Sample workshop agenda",
  "fallback": "A 90-minute sample agenda includes a 10-minute break. You can request another example.",
  "sections": [{
    "items": [
      {"type": "row", "key": "preview", "title": "Show a shorter example", "subtitle": "See a sample 60-minute agenda",
       "action": {"id": "short-example", "reply": "Show a sample 60-minute agenda."}},
      {"type": "button", "title": "Explore other formats", "action": {"id": "open-custom", "push": {"page": "custom"}}}
    ]
  }],
  "pages": {
    "custom": {
      "title": "Sample agenda parameters",
      "sections": [{
        "items": [
          {"type": "field", "key": "duration", "name": "minutes", "label": "Duration in minutes",
           "kind": "number", "value": "90"},
          {"type": "field", "key": "format", "name": "format", "label": "Format", "kind": "choice",
           "value": "practice", "choices": [
             {"value": "practice", "title": "Guided practice"},
             {"value": "discussion", "title": "Discussion"}
           ]},
          {"type": "field", "key": "break", "name": "include_break", "label": "Include a break",
           "kind": "toggle", "value": "true"},
          {"type": "button", "title": "Show an example", "action": {
            "id": "show-example", "reply": "Show a sample agenda with these settings.", "submit": true
          }},
          {"type": "button", "title": "Back", "action": {"id": "back", "pop": true}}
        ]
      }]
    }
  }
}
```

## Live cards

Use an inline block for a one-off answer. For ongoing progress or another view that needs to update
in the same place, call `view_show({view})` once and keep its returned `id` and `version`.

1. Call `view_get({id})` before updating after resuming and when resolving an update conflict. Read the current
   `version` and `actions`, including any existing reply and its delivery state.
2. Call `view_update({id, view, version})` with the complete replacement and the observed version. Update progress,
   detail, and fallback together. On conflict, re-read before deciding whether another update is still needed.
3. Keep all reads and updates in the current conversation. A replacement keeps the card's feed position and
   committed answer. Use `notify_user` when a reminder is needed. Use `page` for recurring sidebar dashboards
   when that tool is available.
