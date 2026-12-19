scripts/release/publish.sh writes offsets.json here from the web build it publishes (`PERSONA_WEB_OFFSETS`,
web/source-offsets.ts) before building the programs, and removes it afterwards; any other build carries this README
alone, and every long frame's source is then `unknown` (docs/web/web.md "Telemetry"). The index is built into the
manager only: it is never in web/dist, so no browser is sent it.
