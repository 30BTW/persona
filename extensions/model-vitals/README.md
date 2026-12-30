# Model Vitals

Model Vitals is a standalone pure-Go Persona extension that compares how models behave across local coding-agent runtimes (`Codex`, `Claude Code`, and `Antigravity`), grouped by `(model, runtime, effort)`:

- **Speed**: turn TTFT (time to first token) and clearly-labeled estimated step TPS (output tokens divided by total step elapsed time). Transcripts do not carry decode-only streaming timing, so no measured decode TPS is computed.
- **Reasoning**: explicit reasoning-token trigger rate, active conditional mean, and long reasoning counts (`>=4k` / `>=8k`), kept strictly separate from visible thinking proxy ratios when providers omit reasoning token counts or return placeholder zeros.
- **Tools**: tool-using step share, tools per tool step, multi-tool step rate, and measurable parallel tool-call overlap rate (counted only when every tool call in a multi-tool step has independent trusted start and end timestamps).

## Architecture

A single CGO-free Go binary serves both roles:

1. **Computer collector (`model-vitals node`)**: runs over Persona Link only on Linux and macOS computers that the user selects and confirms (`x-confirm`) in extension settings. It incrementally scans local read-only transcripts under `~/.codex/sessions`, `~/.codex/archived_sessions`, `~/.claude/projects`, `~/.gemini/antigravity-cli/brain`, and the Claude Code transcripts of Persona's managed launcher profiles (`$PERSONA_HOME/profiles/*/projects`), tracking file offsets and head/tail fingerprints in a local `0700` state directory with `flock` protection and 30-day retention. It refuses symlinks below trace roots, enforces a per-run byte budget, makes no external network calls, and returns only derived numeric aggregates via read-only `vitals.sync` / `vitals.snapshot` RPC.
2. **Hub extension (`model-vitals`)**: periodically pulls derived aggregates from online selected computers over `nodes.call` (using bounded concurrent fan-out under normal L0 pressure, paced serial polling under L1 host pressure, and yielding under L2 host pressure, while tracking classified per-computer sync failures without leaking raw transport errors), persists merged 30-day multi-computer metrics atomically in its Hub data directory, and serves:
   - `overview`: privileged `web_bundle` nav page (read-only `snapshot` query only, zero write actions, Persona `--p-*` theme tokens, responsive light/dark layout, and `en` / `zh-Hans` / `ja` localization).
   - `summary`: declarative fallback page (`fallback_ui`) for clients without custom web views, with a concise today-vs-yesterday trend line for steps, TTFT, and estimated step TPS. When yesterday has no baseline it shows a truthful no-baseline note instead of a fabricated 0% change.
   - `overview_card`: compact overview card linking to `overview`, including the trend line only when a baseline exists.
   - **Read-only connector (`model`)**: contributes `status` and `tools` with zero write capabilities, zero external network requests, and no prompt, transcript, or file path exposure. The connector id follows the Hub rule `^[a-z][a-z0-9]*$` and keeps the `model_vitals_*` tool names:
     - `model_vitals_summary`: window (`today` / `7d` / `30d`) summary with total steps, covered models and computers, weighted-median/P95 TTFT, estimated step TPS, explicit reasoning metrics and separate visible thinking proxy metrics, tool step share, tools per tool step, multi-tool step rate, measurable parallel overlap rate, and comparison against the previous equal-length period. `30d` reports that only 30 days are retained and therefore has no earlier baseline; a missing previous period is reported as unavailable rather than as 0%.
     - `model_vitals_models`: ranked model comparison with `sort_by` (`steps`, `ttft`, `tps`, `reasoning`, `parallel_tools`), `limit` (`1..50`), and deterministic model-name tie-breaks. `ttft` sorts fastest first and places models without TTFT samples last; other metrics sort highest first with missing samples last.
     - `model_vitals_nodes`: per-computer collection status (`online` / `offline` / `pending`), last sync time, latest sync attempt time, consecutive sync failure count, today and retained steps, error count, partial flag, and a sanitized error summary covering parse errors, partial snapshots, and classified sync outcomes. Control, line-separator, and bidi characters are stripped from machine names and IDs; from the first path-like token (Unix absolute, home-relative, dot-relative, Windows drive/UNC, backslash, or slash) to the end of the string is redacted so paths containing spaces or quotes cannot leak trailing components. Snapshot runtime labels outside the known set become `unknown`, and malformed counters that violate parser invariants are ignored.
   - **Assistant skill (`skills/model-vitals/SKILL.md`)**: tells the assistant when and how to call the three read-only tools and preserves the metric honesty rules (estimated step TPS is not measured decode TPS; explicit reasoning and visible thinking proxy stay separate; overlap rate is null when not measurable; no fabricated baselines).

All three tool schemas reject unknown fields, duplicate keys, nested values, invalid enums, overlong strings, path-like machine filters, and out-of-range limits with friendly errors that never echo input values or file paths.

## Testing

```bash
go -C extensions/model-vitals test -race -count=1 ./...
TZ=UTC go -C extensions/model-vitals test -race -count=1 ./...
scripts/extensions/ci.sh pkg model-vitals
```

See [the extension guide](../../docs/extensions/model-vitals.md) for privacy boundaries, metric definitions, and settings.
