---
name: model-vitals
description: Read-only model speed, reasoning, tool, and computer collection health lookups from the Model Vitals extension. Use when the user asks which model is fastest, TTFT, estimated step TPS, reasoning share, parallel tool use, or which computer has collection errors. Never writes or changes data.
---

# Model Vitals read-only lookup (`model-vitals`)

Use this skill when the user asks about local model speed, TTFT, estimated step TPS, reasoning behavior, tool usage or parallel tool overlap, or the collection health of their computers in Model Vitals.

Call only these read-only tools; there are no write tools:

- `model_vitals_summary` — window summary with a previous equal-length period comparison. Arguments: `window` (`today`, `7d` default, or `30d`), optional `runtime` (`codex`, `claude`, or `agy`), optional `machine` (computer name or ID).
- `model_vitals_models` — ranked model comparison for a window. Arguments: `window` (default `7d`), `sort_by` (`steps` default, `ttft`, `tps`, `reasoning`, or `parallel_tools`), `limit` (`1..50`, default `10`), optional `runtime`, optional `machine`. `ttft` sorts fastest first and puts models without TTFT samples last; other metrics sort highest first with missing samples last; ties sort deterministically by model name.
- `model_vitals_nodes` — per-computer collection status (`online`, `offline`, or `pending`), last sync time, latest sync attempt time (`last_attempt_at`), consecutive sync failure count (`sync_failures`), retained step counts, parse error count, partial snapshot flag, and a sanitized error summary covering parse errors, partial snapshots, and classified sync failures. Optional `include_offline` (default `true`).

## Metric honesty rules

- `est_step_tps` is estimated step TPS: estimated output tokens divided by total step elapsed time (including queueing and setup). It is not measured decode-only TPS. Always say "estimated step TPS" and never call it decode TPS.
- `reasoning_explicit` (provider-reported reasoning token trigger rate, active mean, and `>=4k` / `>=8k` counts) and `visible_thinking_proxy` (visible thinking text markers only) are separate. Never add, merge, or substitute one for the other.
- `parallel_overlap_rate` is measurable only when every tool call in a multi-tool step has independent trusted start and end timestamps (`timed_multi_tool_steps`). When it is null, say parallel overlap is not measurable; do not report 0%.
- TTFT median and P95 are weighted quantiles over daily `(model, runtime, effort)` bucket mean TTFT values weighted by TTFT sample count; raw per-step TTFT samples are not retained.
- A missing baseline (`trend.available` is false, or `30d` because only 30 days of history are retained) means no comparison exists. Never invent a 0% change or an earlier comparison; report the reason instead.
- All data comes from derived numeric aggregates. Do not claim access to prompts, message text, session IDs, or file paths; the tools never return them.

## Answering

- Quote the window, period dates, filters, and sample counts when reporting rates or averages; if a metric is null, say there is no sample.
- For "which model is fastest", call `model_vitals_models` with `sort_by: "ttft"` and report the TTFT median with its sample count.
- For "which computer has collection errors", call `model_vitals_nodes`; describe status and the error summary without guessing host paths.
- Never try to change settings, trigger writes, or claim the extension modified anything.
