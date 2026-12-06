# Charts and diagrams

| Intent | Component |
| --- | --- |
| Feature one figure | `metric` with `label` and `value`, plus optional `detail` for units or context. |
| Compare a few figures | `stat_grid` with 1–6 `stats`, each with `label` and `value` returning strings. Optional fields include `detail`, `tone`, and `spark`. |
| Read exact comparisons | `table` with 1–8 `columns` (each has a `title`) and up to 100 `rows`. Use one string cell per column. |
| Show progress toward a goal | `progress` with `label` and `ratio` from 0 to 1. Use `ratio` for the fraction and optional `detail` for the count. The component has no `value` field. |
| Explain or show a state | `markdown` with `text` for short explanations, `empty` with `title` when there are no results, or `loading` with an optional `title` while results are pending. |

## Chart

Use `type: "chart"`, a `kind`, and 1–4 `series`. Name each series when there is more than one.
Each point needs a string `label` and a numeric `value`; `display` can override the formatted number.
Series must share the same labels in the same order. A series `name`, point `label`, and point `display` each
allow up to 40 characters. Use semantic `tone` or `color` per series. The optional chart `unit` keeps the figure
and its unit separate. Label important differences in words so they remain clear without color.

| `kind` | Shape |
| --- | --- |
| `line`, `bar`, `area` | 1–120 points per series. Use `kind: "bar"` with `stacked: true` for stacked bars. |
| `candlestick` | One unstacked series with 1–240 points, each with `open`, `high`, `low`, and `close`. Set `value` to `close`. The low and high must bound both open and close. Optionally include nonnegative `volume` on every point and set `rising` to `green` or `red`. |
| `donut`, `pie` | One unstacked series with 2–8 distinct labels, nonnegative values, and a positive total. A donut can also use `center` for up to 20 characters. |

## Diagram

Use a `diagram` for algorithm flows, pipelines, architecture, and spatial comparisons. Give it an `alt` of
1–300 characters, `view_box: [x, y, width, height]` with positive dimensions, and 1–128 `nodes`.

- Each node has a `kind` of `rect`, `circle`, `line`, `path`, `text`, or `group`. A group takes up to 64 `children`.
- Use numeric geometry, SVG path data in `d` for a path, and `text` plus an optional `text_anchor` for text.
- Use `fill_tone` and `stroke_tone` for semantic tones, or `fill_color` and `stroke_color` for named colors.
  The geometry and semantic styles support bindings where allowed. Keep scripts, external `href` and `url()`
  references, and `<foreignObject>` out of the diagram.

```persona-view
{
  "title": "Order processing",
  "fallback": "The pipeline received 30 orders, validated 27, and packed 24. Six orders have not reached packing.",
  "sections": [{
    "items": [
      {"type": "stat_grid", "stats": [
        {"label": "Received", "value": "30", "detail": "orders"},
        {"label": "Packed", "value": "24", "detail": "orders", "tone": "positive"}
      ]},
      {"type": "chart", "kind": "bar", "unit": "orders", "series": [{
        "name": "Orders", "points": [
          {"label": "Received", "value": 30},
          {"label": "Validated", "value": 27},
          {"label": "Packed", "value": 24}
        ]
      }]},
      {
        "type": "diagram",
        "alt": "Orders move from intake to validation and then to packing.",
        "view_box": [0, 0, 320, 64],
        "nodes": [
          {"kind": "circle", "x": 45, "y": 20, "r": 4, "fill_tone": "neutral"},
          {"kind": "circle", "x": 160, "y": 20, "r": 4, "fill_tone": "neutral"},
          {"kind": "circle", "x": 275, "y": 20, "r": 4, "fill_tone": "positive"},
          {"kind": "path", "d": "M 58 20 H 145 M 140 16 L 145 20 L 140 24", "stroke_tone": "neutral", "stroke_width": 1},
          {"kind": "path", "d": "M 173 20 H 260 M 255 16 L 260 20 L 255 24", "stroke_tone": "neutral", "stroke_width": 1},
          {"kind": "text", "x": 45, "y": 48, "text": "Intake", "text_anchor": "middle", "fill_tone": "neutral"},
          {"kind": "text", "x": 160, "y": 48, "text": "Validation", "text_anchor": "middle", "fill_tone": "neutral"},
          {"kind": "text", "x": 275, "y": 48, "text": "Packing", "text_anchor": "middle", "fill_tone": "neutral"}
        ]
      }
    ]
  }]
}
```
