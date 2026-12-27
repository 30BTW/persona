# Model Vitals

Model Vitals compares local model speed, reasoning behavior, and tool usage across `Codex`, `Claude Code`, and `Antigravity` on the Linux and macOS computers you choose in extension settings.

## What it measures

Metrics are separated by `(model, runtime, effort)` and kept on a rolling 30-day window:

- **Speed**: turn TTFT (time to first token) when explicit first-token timing exists, and step-level estimated TPS (`est`, output tokens divided by total step elapsed time including queueing and setup). The supported transcripts do not record decode-only streaming timing, so no measured decode TPS is reported.
- **Reasoning**: reasoning-token trigger rate, conditional mean over active reasoning steps, and long reasoning step counts (`>=4k` and `>=8k` tokens). When a runtime or gateway omits reasoning token counts or reports placeholder zeros alongside thinking blocks, a visible-thinking proxy rate is reported separately and never mixed with token-counted metrics.
- **Tool use**: tool-using step ratio, tools per tool step, multi-tool step rate (`>=2` tools in one step), and measurable parallel overlap rate (reported only when every tool call in a multi-tool step carries independent trusted start and completion timestamps whose intervals strictly overlap).

## Privacy and security boundary

- **Explicit computer consent**: the read-only collector (`model-vitals node`) runs over Persona Link only on computers you explicitly select and approve via the settings confirmation prompt.
- **Derived numeric aggregates only**: each computer parses local JSONL traces incrementally and returns only daily numeric counters, runtime freshness timestamps, and parse error counts. Raw prompts, replies, session identifiers, and file paths never leave the computer.
- **Read-only UI**: the privileged web page declares only the read-only `snapshot` query with zero write actions and no external network access. Clients without custom web views automatically receive the declarative `summary` fallback page.

## Configuration

- **Computers to monitor (`machines`)**: select one or more Linux or macOS computers. Removing a computer immediately prunes its cached aggregates from the Hub.
- **Display timezone (`timezone`, optional)**: optional IANA timezone name (for example `UTC` or `America/Los_Angeles`) for daily bucketing. When left empty, the Hub resolves one explicit timezone (an IANA name from its local zone when available, otherwise a fixed canonical offset such as `UTC+08:00`) and sends that exact zone to every selected computer; Hub day filtering and node bucketing therefore never diverge across computers with different local zones. The snapshot reports the resolved zone as `zone`, and the web view formats timestamps in that zone.

[Extension source and tests](../../extensions/model-vitals/README.md)
