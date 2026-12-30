# Lessons index

[Documentation](../README.md) · [Repository layout](../README.md#layout) · [Common pitfalls](common.md)

Read the topics that apply to your change. Add a short lesson to the closest section. Register new topic files here
and keep feature decisions in their module guides. Follow the current guide when a dated lesson describes an older design.

## Development and verification

- [`common.md`](common.md) Cross-module pitfalls to check first
- [`workflow.md`](workflow.md) Claims, parallel worktrees, migrations, scripts and release checks
- [`testing.md`](testing.md) Test isolation, simulators, screenshots, mocks, timing and flaky checks
- [`delivery.md`](delivery.md) Delegation, acceptance, deployment and unfinished work
- [`domain-modeling.md`](domain-modeling.md) Value objects, typed boundaries, builders and domain checks
- [`source-anonymization.md`](source-anonymization.md) Privacy scans, example data and public history
- [`readme-assets.md`](readme-assets.md) Product names, bilingual copy and generated assets
- [`rename.md`](rename.md) Historical cutover pitfalls. Use the [naming contract](../operations/rename.md) for upgrades.

## Server, Assistant and extensions

- [`server.md`](server.md) Hub and node lifecycles, networking, storage, updates and delivery
- [`resident-handover.md`](resident-handover.md) Resident process handover, acknowledgments and preflight failures
- [`assistant.md`](assistant.md) Headless conversations, tools, permissions, delegation and supervision
- [`scheduled-execution.md`](scheduled-execution.md) Scheduled work, execution directories and model choices
- [`voice.md`](voice.md) Live voice, delegation and upstream behavior
- [`extensions.md`](extensions.md) Extension lifecycle, settings, permission boundaries and stream handling
- [`lark-mail.md`](lark-mail.md) Lark, mail and document notifications

## Agents and runtimes

- [`agents.md`](agents.md) Claude Code, Codex, herdr and how nodes drive sessions
- [`dsh.md`](dsh.md) DeepSeek Harness and the runtime protocol
- [`paseo.md`](paseo.md) Paseo bridge, node integration and tests
- [`tern.md`](tern.md) Tern host and engine behavior
- [`terminal.md`](terminal.md) Terminal observation, input, scrolling, wide characters and Orca
- [`transcript.md`](transcript.md) Parsing, session lists, paging, sync and folding
- [`model-display.md`](model-display.md) Display names, model IDs, aliases and search

## Clients and platforms

- [`ios.md`](ios.md) Apple layouts, gestures, performance, accessibility, localization and watchOS
- [`ios-asc-upload-recovery.md`](ios-asc-upload-recovery.md) App Store Connect reservation timeouts, persisted IPA artifacts and recovery uploads
- [`macos.md`](macos.md) Mac behavior, screen sharing, Electron windows and earlier native clients
- [`extension-stream-apple.md`](extension-stream-apple.md) Apple extension stream reduction, routing and evidence
- [`android.md`](android.md) Compose, large screens, services, emulators and release builds
- [`harmony.md`](harmony.md) ArkUI controls, reconnects, storage, native fixtures and packaging
- [`web.md`](web.md) React events, browser interactions, xterm, scrolling and startup performance
- [`windows.md`](windows.md) Windows process management, paths, pipes, scheduled tasks and node behavior
