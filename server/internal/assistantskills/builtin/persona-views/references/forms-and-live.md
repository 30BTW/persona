# Forms and live cards

## Choices, fields, and navigation

Use a `row` for an option with explanatory text and a `button` for an action. A `field` needs a `name`, `label`,
and `kind`. Give number values as strings such as `"90"`, toggle values as `"true"` or `"false"`, and choice
values as a string from `choices` (each choice has a `value` and optional `title`). Assistant forms cannot use
`kind: "secret"`. Use `segmented` for an immediate choice among 2–5 options. Supply its `name`, `choices`,
current string `value`, and `action`. It passes the selected value under its `name`.

Each action has an `id` unique across the root and its named pages. Within each page, field `name` and
component `key` are each unique. Preserve stable keys when updating.

| Action | Behavior |
| --- | --- |
| `reply: "text"` | Return text to this conversation. Set `submit: true` to send this page's form fields too. |
| `open: "target"` | Ask the host to open an `https://` URL or a system-provided `persona://` session, task, knowledge-base, or file link. |
| `push: {"page": "details"}` | Open the named View from the root `pages` map. The page contains its own `sections`. |
| `pop: true` | Return to the previous card page. |
| `set: {"quantity": 2}` | Change local model state without sending a reply. |

Choose one action mode. Add a `confirm` string to request confirmation before sending a reply. Web clients
open declarative links immediately, so use `open` only for destinations that can open without card confirmation.
Each card allows one persistent `reply`. Create another card for the next decision round.

```persona-view
{
  "title": "Workshop plan",
  "fallback": "The standard workshop is 90 minutes. Choose the standard plan or set a custom duration, format, and break.",
  "sections": [{
    "items": [
      {"type": "row", "key": "standard", "title": "Standard workshop", "subtitle": "90 minutes with a break",
       "action": {"id": "choose-standard", "reply": "Use the standard 90-minute workshop."}},
      {"type": "button", "title": "Customize", "action": {"id": "open-custom", "push": {"page": "custom"}}}
    ]
  }],
  "pages": {
    "custom": {
      "title": "Custom workshop",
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
          {"type": "button", "title": "Use custom plan", "action": {
            "id": "submit-custom", "reply": "Use these workshop details.", "submit": true,
            "confirm": "Use this custom workshop plan?"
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
