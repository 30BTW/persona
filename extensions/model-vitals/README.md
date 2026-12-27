# Model Vitals

Model Vitals is a standalone pure-Go Persona extension that compares how models behave across local coding-agent runtimes (`Codex`, `Claude Code`, and `Antigravity`), grouped by `(model, runtime, effort)`:

- **Speed**: turn TTFT (time to first token) and clearly-labeled estimated step TPS (output tokens divided by total step elapsed time). Transcripts do not carry decode-only streaming timing, so no measured decode TPS is computed.
- **Reasoning**: explicit reasoning-token trigger rate, active conditional mean, and long reasoning counts (`>=4k` / `>=8k`), kept strictly separate from visible thinking proxy ratios when providers omit reasoning token counts or return placeholder zeros.
- **Tools**: tool-using step share, tools per tool step, multi-tool step rate, and measurable parallel tool-call overlap rate (counted only when every tool call in a multi-tool step has independent trusted start and end timestamps).

## Architecture

A single CGO-free Go binary serves both roles:

1. **Computer collector (`model-vitals node`)**: runs over Persona Link only on Linux and macOS computers that the user selects and confirms (`x-confirm`) in extension settings. It incrementally scans local read-only transcripts under `~/.codex/sessions`, `~/.codex/archived_sessions`, `~/.claude/projects`, and `~/.gemini/antigravity-cli/brain`, tracking file offsets and head/tail fingerprints in a local `0700` state directory with `flock` protection and 30-day retention. It refuses symlinks below trace roots, enforces a per-run byte budget, makes no external network calls, and returns only derived numeric aggregates via read-only `vitals.sync` / `vitals.snapshot` RPC.
2. **Hub extension (`model-vitals`)**: periodically pulls derived aggregates from online selected computers over `nodes.call`, persists merged 30-day multi-computer metrics atomically in its Hub data directory, and serves:
   - `overview`: privileged `web_bundle` nav page (read-only `snapshot` query only, zero write actions, Persona `--p-*` theme tokens, responsive light/dark layout, and `en` / `zh-Hans` / `ja` localization).
   - `summary`: declarative fallback page (`fallback_ui`) for clients without custom web views.
   - `overview_card`: compact overview card linking to `overview`.

## Testing

```bash
go -C extensions/model-vitals test -count=1 ./...
scripts/extensions/ci.sh pkg model-vitals
```

See [the extension guide](../../docs/extensions/model-vitals.md) for privacy boundaries, metric definitions, and settings.
