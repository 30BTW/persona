---
name: persona-views
description: >-
  Use before constructing persona-view cards, live views, dashboards, or HTML and proactively for mechanisms,
  algorithms, architectures, memory or spatial layouts, formulas, interactive parameter calculators, trade-offs,
  qualitative and quantitative comparisons, progress, multi-dimensional metrics, statistical summaries, distributions,
  breakdowns, and structured data analysis. Cards are for display, local calculations, and optional non-blocking follow-ups.
  Required or consequential decisions go through ask_user with optional read-only context_view. Skip visuals in text_only.
---

# Building Persona views

Use this guide to help people understand information and explore scenarios in Assistant.
Read the reference for the card you need.

| User intent | Format | Reference |
| --- | --- | --- |
| Request a required choice or input, approval, or consequential confirmation | `ask_user` with optional read-only `context_view` for evidence | |
| Explore parameters, equations, or memory and grid layouts | Tier 0 declarative `persona-view` | [Interactive UI v14](references/ui-v14-interactive.md) |
| Compare data, summarize progress, or explain a mechanism or architecture | Tier 0 declarative `persona-view` | [Charts and diagrams](references/charts-and-diagrams.md) |
| Offer an optional non-blocking follow-up, show detail, or update live progress | Tier 0 declarative `persona-view` or a live card | [Optional follow-ups and live cards](references/forms-and-live.md) |
| Draw a custom canvas, SVG, or spatial layout beyond UI v14 | `html` only on a platform that declares HTML support | [HTML sandbox](references/html-sandbox.md) |
| Answer a trivial question in one or two sentences, give one number, or honor `text_only` | Plain text | |

In `compact` density, keep the visual to one concise inline card or use a compact expandable summary.
`display_mode` defaults to `inline`. Use `side_panel` or `fullscreen` when the view needs more space.

## Every card

- State conclusions and key numbers in reply prose. Include a non-empty plain-text `fallback` of at most 2,000
  characters, including for single-component shorthand. Summarize the takeaway and figures.
- Keep each block at or below 64 KB, with at most three cards per reply, eight named pages per card, four page pushes
  on the stack, and 300 components per page. Declare pages only at the root.
- Use Tier 0 declarative views for all Feishu/Lark, mail, local files, private knowledge base, credentials, and
  personal to-do contexts. Keep credentials and other secrets out of all cards. Keep tool approvals in their
  native approval flow.
- Initialize `View.model` and controls from real numbers and parameters in the user's prompt and conversation.
  Label assumptions. Use `ask_user` if the answer requires input before you can proceed.
- Follow v3.5 **Borderless Seamless Flat**. Use zero outer borders, shadows, nested boxes, or internal dividers.
  Use space and subtle surfaces for hierarchy. Keep titles short and layouts readable at phone widths.
- Use **90/8/2 semantic color**. Use roughly 90% neutral surfaces and ink, 8% muted tones applied consistently to
  the same concept, and 2% red reserved for thresholds or critical alerts. Use `tabular-nums` and show values and
  units separately.
- Fix schema errors or Stop validation feedback in the current turn. Preserve completed side effects and answer
  in plain text if you cannot produce a valid card. Treat validation feedback as part of the same request.

For the canvas of your assigned open to-do, use `todo_visual` at a meaningful progress, blocker, or verification
point. Its separate limits are in the interactive reference.
