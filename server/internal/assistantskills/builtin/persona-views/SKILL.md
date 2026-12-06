---
name: persona-views
description: Use before constructing persona-view cards, live views, named detail pages, forms, dashboards, or free-form HTML views, and proactively for mechanisms, algorithms, architectures, memory or spatial layouts, formulas, interactive parameter calculators, trade-offs, qualitative and quantitative comparisons, choices, progress, multi-dimensional metrics, statistical summaries, distributions, breakdowns, or structured data analysis (unless visual_answers_density is text_only).
---

# Building Persona views

Read this guide before constructing a `persona-view` code block or free-form HTML view. Keep conclusions and key numbers in the reply prose. Every card requires a plain-text `fallback` (exact field name, <= 2000 chars); cards never replace `ask_user` or tool approval. If the platform does not declare HTML support, use declarative components and a plain-text `fallback` instead.

## Primary channel: UI v14 declarative views (Tier 0)

- **Declarative first (90%+)**: Prefer native `persona-view` UI v14 components (`control_bar`, `stat_grid`, `formula`, `cell_strip`, `matrix_grid`, `diagram`, `chart`, `table`, `metric`, `progress`) for interactive math, metrics, and charts, and for **all** sensitive contexts (Feishu/Lark, mail, local files, private KB notes, credentials, personal to-dos). Declarative UI v14 runs with zero HTML, zero JavaScript, and zero network surface across all clients. Reserve `html` strictly for custom canvas, SVG, or spatial layouts that declarative components cannot express.
- Use `View.model` (<= 32 KB UTF-8, <= 128 keys total recursively, max depth 4, max array length 256, finite leaf primitives only) + `$expr` allowlisted pure expressions (max AST depth 8, max 200 nodes, single-level `map` only, no `__proto__`/`constructor`/`prototype`) + `Action.set` for zero-roundtrip local parameter exploration.
- Optional `display_mode`: `"inline"` (default), `"side_panel"` (wide-screen companion pane), or `"fullscreen"`.
- Card budgets: each `persona-view` block <= 64 KB; at most 3 cards per reply; at most 8 named detail pages (no nested `pages`, max push depth 4); at most 300 components per page. Single-component shorthand must still include `fallback`.
- Live updating cards: use `view_show` (remember returned `id`), `view_update` (replace in place with updated `ratio`/`detail`/`fallback`, never re-open an answered card), and `view_get` (read `version` and `actions` before resolving conflicts). Only update cards in the current conversation; use `notify_user` for reminders. For recurring dashboards kept in the sidebar, use `page` when available.

## Assigned todo adaptive canvas

- An Agent working on its currently assigned open todo uses **`todo_visual`** with `{view, summary}`; an optional `todo_id` is only an assertion and another todo is refused. This is separate from `view_show`: it writes the todo's persistent adaptive canvas, not a conversation card.
- The View is **UI v14 declarative only**, <= 32 KiB: no `html`, named `pages`, secret fields, image refs, or row/tile controls. Use `View.model`, `$expr`, `control_bar`, and `Action.set` for local interactivity. The server derives conversation provenance, Agent identity, and current source freshness.
- Refresh only at meaningful progress, a changed blocker, or a verification result—not every turn. Always replace `summary` with the current plain-text conclusion and next step.
- When `visual_answers_density` is `text_only`, do not spend turns generating new visuals. Existing generated views are hidden; their mandatory `summary` and the factual timeline remain readable.

## Aesthetic discipline (v3.5 Borderless Seamless Flat + 90/8/2 Semantic Color)

Apply these four rules consistently to both declarative `persona-view` cards and `html` views:

1. **Declarative first (90%+)**: Default to UI v14 (`control_bar`, `stat_grid`, `formula`, `cell_strip`, `matrix_grid`, `diagram`) for interactive math, metrics, and charts; use `html` only for custom canvas, SVG, or spatial layouts.
2. **Borderless seamless flat craft**:
   - **ZERO** outer card borders or drop shadows, **ZERO** nested boxes (no cards inside cards), and **ZERO** internal horizontal or vertical dividing lines (`<hr>`, `border-bottom`/`border-right` separators).
   - Build hierarchy through subtle tonal surfaces (`--p-surface`, `--p-inset`) and generous whitespace (`20–24px` spacing).
   - Never wrap equations, symbols, or tags in noisy boxes or heavy outlines; omit duplicate title bars inside the view body.
3. **90 / 8 / 2 semantic editorial color & cross-component highlighting**:
   - **~90% calm neutral canvas & ink**: let neutral surfaces (`--p-canvas`, `--p-surface`, `--p-inset`) and ink (`--p-ink`, `--p-ink-2`, `--p-ink-3`) carry layout, labels, axes, and default numerals.
   - **~8% harmonized muted semantic tones (cross-linked)**: bind one muted tone per variable or concept and keep that exact color consistent across linked controls, formulas, stat values, bars, tiles, and diagram nodes:
     - `--p-accent` (Slate-Indigo): primary active selection or focal variable
     - `--p-orange` (Warm Ochre): secondary, compute, or latency series
     - `--p-green` (Botanical Teal-Sage): positive, bandwidth, or healthy series
     - `--p-ai` (Muted Iris): model, memory, or AI highlight
     - Pair with matching `*-tint` tokens only for soft active highlights.
   - **~2% threshold accent**: reserve `--p-red` (Terracotta, plus `--p-red-tint`) strictly for thin threshold ticks, limit markers, or critical alerts—never large fills.
   - In declarative views, the `Tone` values are `neutral`, `positive`, `caution`, and `danger`. Use `caution` for warnings. Omit optional tone fields to use the default.
   - **Strictly forbidden**: hardcoded hex/RGB colors (`#fff`, `#ffffff`, `#000`, `#333`, `#2563eb`), high-saturation neon/rainbow pills, or candy pastel tile grids.
4. **Precision data typography**:
   - Enforce `font-variant-numeric: tabular-nums` on all metrics, tables, controls, and live readouts so digits never jitter.
   - Use a clean value/unit split (prominent value, quiet unit and label).
   - Keep titles concise and plain without literal markdown backticks (`` ` ``).
   - Build responsive narrow-screen grids so key metrics never truncate or clip on phone widths.

## Module: chart

- Use `metric` (required `label`, `value`) for a key figure and `stat_grid` for 1–6 figures. Each stat needs a string
  `label` and string `value` and may have `detail`, `tone`, or `spark`. Use `table` for precise comparisons, `chart`
  for trends or distributions, and `progress` for progress (required `label`, `ratio` in `[0, 1]`, optional `detail`).
  Keep simple one- or two-sentence answers, including single-number Q&A, in plain text.
- A chart requires `type: "chart"`, `kind` (`line`, `bar`, `area`, `candlestick`, `donut`, or `pie`), and `series`
  (1–4 entries). Optional chart fields include `key`, `title`, `unit`, and `detail`. For stacked bars use `kind: "bar"`
  with `stacked: true`.
- Each series requires `points` and can use either `tone` or `color`. Name each series (`name` is required when there
  are multiple series). Each point requires a string `label` and a numeric `value`, with an optional formatted string
  `display`. Every series uses the same point labels in the same order. `name`, `label`, and `display` each allow up
  to 40 characters. Reserve the `labels` array for scene annotations (`SceneLabel` objects).
- Line, bar, and area charts take 1–120 points per series. Candlesticks take one unstacked series of 1–240 points
  with `open`, `high`, `low`, and `close` on every point. Set `value` to the close. Keep `low` at or below both `open`
  and `close` and `high` at or above both. Include nonnegative `volume` on every point or omit it throughout. A
  candlestick chart can set `rising` to `green` or `red`. Donut and pie charts take one unstacked series of 2–8
  distinct labels and nonnegative values with a positive total. A donut can set `center` to a string of up to 20
  characters.
- Use plain labels and values so color is optional for understanding. Use `markdown` for explanatory prose and `empty`/`loading` for empty or pending states.

```persona-view
{
  "title": "Orders",
  "fallback": "Orders rose from 18 on Monday to 24 on Tuesday.",
  "sections": [{
    "items": [
      {"type": "stat_grid", "stats": [
        {"label": "Tuesday", "value": "24"},
        {"label": "Change from Monday", "value": "+6", "tone": "positive"}
      ]},
      {"type": "chart", "kind": "bar", "series": [{
        "name": "Orders",
        "points": [{"label": "Monday", "value": 18}, {"label": "Tuesday", "value": 24}]
      }]}
    ]
  }]
}
```

## Module: diagram

- Use `diagram` for algorithm flows, pipelines, architecture sketches, and roofline/comparison bars.
- Required fields: `type: "diagram"`, `alt` (1..300 chars), `view_box: [x, y, w, h]`, `nodes` (1..128 allowlisted nodes: `rect`, `circle`, `line`, `path`, `text`, `group`; nested `children` <= 64).
- Color nodes only with semantic `fill_tone`/`stroke_tone` (`Tone`) or `fill_color`/`stroke_color` (`Color`), optionally bound via `$expr`. Never embed `<script>`, external `href`/`url()`, or `<foreignObject>`.

## Module: interactive

- Use `control_bar` (`kind: "pills"` with 2..8 `options`, or `kind: "slider"` with `min`/`max`/`step > 0`/`unit`) bound via `bind` to a `View.model` key for instant local parameter switching with zero Hub roundtrip.
- Use `Action.set` (1..16 model key updates) on buttons/rows when a click should mutate `View.model` locally; `Action.set` is mutually exclusive with `reply`/`open`/`push`/`pop`, cannot combine with `confirm` or `submit`, and never consumes the card's one-shot persistent `reply`.
- Use `formula` (`terms`: `symbol`, `op`, `value`, `fraction` with `num`/`den`, `group` with `children`, optional `sub`/`sup`) to display structured equations with live `$expr`-bound values.
- To hand the user's explored parameters back to the conversation, attach `Action.reply` with `values` entries bound via `$expr` (for example `{"selected_batch": {"$expr": ["fmt", "{0}", ["get", "batch"]]}}`).

## Module: matrix

- Use `cell_strip` (1..64 `CellItem`) for byte masks, SIMD lanes, cache-line slices, and proportional traffic splits (`width_ratio`, `tone`/`color`, `active`).
- Use `matrix_grid` (`columns` 1..16, optional `row_labels`/`col_labels` <= 16, `cells` 1..256 `CellItem`) for 2D memory layouts, attention grids, and tiled matrix multiplications.

## Module: form

- Choices use `row`/`button` with `reply`; structured input collection uses `field` (`number`/`choice`/`toggle` values are strings) and `segmented`, submitted with `submit=true` on a `reply` action.
- Action `id` must be unique across the root view and all named `pages`; each action chooses exactly one mode: `reply` / `open` / `push.page` / `pop` / `set`. Field `name` and component `key` are unique within each page (preserve stable `key` on updates).
- Assistant forms must NEVER collect passwords, tokens, or `kind: "secret"` fields. Each card allows only one persistent `reply` submission; create a new card for a new decision round. `confirm` triggers native confirmation, but cards never replace `ask_user` or tool approval.
- `open` accepts only `https://` or system-provided `persona://` links (session/task/kb/file), opened inside the app.

### Complete valid example

选择和填条件（number／choice／toggle 的值都用字符串）：

```persona-view
{"title":"选择方案","fallback":"方案 A 更省，方案 B 更快。选一个，或填预算后继续。","sections":[{"items":[{"type":"row","title":"方案 A","subtitle":"更省","action":{"id":"a","reply":"选择方案 A"}},{"type":"button","title":"看对比","action":{"id":"details","push":{"page":"details"}}},{"type":"field","name":"budget","label":"预算","kind":"number","value":"100"},{"type":"button","title":"按预算继续","action":{"id":"submit","reply":"按这个预算继续","submit":true,"confirm":"确认使用这个预算？"}}]}],"pages":{"details":{"sections":[{"items":[{"type":"table","columns":[{"title":"方案"},{"title":"特点"}],"rows":[["A","更省"],["B","更快"]]},{"type":"button","title":"返回","action":{"id":"back","pop":true}}]}]}}}
```

## Module: html_fallback

- Use free-form `html` components ONLY when declarative UI v14 components cannot express the visualization (custom canvas, SVG, or spatial layouts) AND the platform declares HTML support; otherwise fall back to declarative components and plain-text `fallback`.
- **Mandatory 25 `--p-*` semantic CSS variables (v3.5 Seamless / Borderless Flat)**:
  - NEVER hardcode hex or fixed light/dark colors (`#fff`, `#ffffff`, `#000`, `#333`, `#2563eb`, etc.) for backgrounds, borders, strokes, or text; strictly forbid neon/rainbow pills and candy pastel tile grids.
  - Always style exclusively with the 25 injected semantic tokens so cards blend seamlessly across light/dark modes and all skins:
    - Surfaces (5): `--p-page`, `--p-canvas`, `--p-surface`, `--p-inset`, `--p-hover`
    - Text & borders (5): `--p-ink`, `--p-ink-2`, `--p-ink-3`, `--p-border`, `--p-border-strong`
    - Semantic & accent colors (11): `--p-accent`, `--p-accent-ink`, `--p-accent-tint`, `--p-green`, `--p-green-tint`, `--p-orange`, `--p-orange-tint`, `--p-red`, `--p-red-tint`, `--p-ai`, `--p-ai-tint`
    - Typography & radii (4): `--p-font-sans`, `--p-font-mono`, `--p-radius-card`, `--p-radius-control`
  - Follow v3.5 **Borderless Seamless Flat + 90/8/2** discipline: ZERO outer card borders/shadows, ZERO nested boxes, ZERO internal dividing lines, no duplicate title bars; rely on `--p-surface`/`--p-inset` tonal surfaces and `20–24px` whitespace, apply `font-variant-numeric: tabular-nums` with clean value/unit splits, and keep responsive grids fitting within one phone screen without truncating key metrics (`height` 160..640).
- **Sandbox & cross-client portability**:
  - 支持时默认进入可见区域自动运行，离开销毁；页面必须自包含、离线，不能读 App 的 token／cookie／文件，也不能伪造登录框或收集密码。
  - `persona.reply`／`persona.open` 都须宿主原生确认，且 `reply` 仍只能提交一次。不要把普通 iframe 或 ready 超时说成完整的网络／执行隔离。
  - 在无法确认宿主为原生隔离沙箱（Tier 1 / Lane 2B）时，保持全端兼容写法：用元素、class、内联与 `<style>` 样式、SVG、事件和 2D canvas（形状、文字、渐变）来画；排版交给 CSS（flex／grid／百分比），脚本只改内容和样式，不读回元素尺寸（`getBoundingClientRect`、`offsetWidth` 之类）；图片用 `data:` 内联 `<img>`，canvas 不画图片（不用 `drawImage`）；链接交给 `persona.open`。

## Mandatory plain-text fallback

- Every card MUST include a non-empty plain-text `fallback` (<= 2000 chars) summarizing the takeaway, key numbers, and available options so Watch, notifications, `text_only` density mode, and legacy clients (`ui_version < 14`) remain completely readable without raw JSON.
- Fix tool-returned schema errors or Stop validation feedback within the current turn without repeating already-completed side effects. If a valid card cannot be produced, respond in plain text and never treat validation feedback as a new user request.
