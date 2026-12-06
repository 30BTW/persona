# Isolated-hub verification of the iMessage hand-off to the official package (Linux), December 6, 2026

Point-in-time Linux verification record for #16271 (`T16271-V1`): hand-off of the built-in `imessage` extension to the signed official `imessage 1.0.0` package across isolated hubs, without touching any production hub or real user data.

**No real Messages data was used.** Every hub ran on a throwaway PostgreSQL 18 cluster and temporary `HOME`, paired only with isolated Linux `persona-node` instances and one synthetic Markdown fixture for the module-switch preservation check (Step 7). Real macOS `chat.db` reading, Contacts filtering, and macOS Full Disk Access inheritance are out of scope on Linux and belong to the Mac verification runs.

## Setup, builds and signed package

- **Source commit:** `1ef2e3e1d9b6abef7fd635c787bb2e456d0da93d` (`1ef2e3e1d9`), exported via `git archive` into an empty temporary directory.
- **Toolchain and builds:** Go 1.27.3 (`linux/amd64`), building `personad`, `persona-hub`, `persona-manager`, and `persona-node` (plus `persona-link` for loopback TLS node pairing on Hubs A and C) in three variants:
  - default (full build, Hub A, Steps 3–8 and Step 11);
  - `-tags persona_without_imessage` (Hub B, Step 9);
  - `-tags persona_core_only` (Hub C, Step 10 and Step 11).
- **Build flags:** `-trimpath -ldflags "-X main.version=e2e-16271 -X main.build=202612061221 -X main.commit=1ef2e3e1d9"` (`202612061221 >= 202612060546`, above the package's `engines.persona` floor).
- **Hub isolation:** Each hub (A, B, C) used its own PostgreSQL 18.6 cluster (`initdb -A trust`, `listen_addresses=127.0.0.1`, free loopback port, `fsync=off`), its own `HOME`, `hub.json` on random loopback HTTP/TLS ports with a random token, a clean environment (`PERSONA_LOCAL_NODE=0`), and an outbound proxy used only for official catalog and GHCR downloads (`NO_PROXY=127.0.0.1,localhost,::1`).
- **Signed official package:** `imessage` `1.0.0` from the official signed catalog (`engines.persona: ">=202612060546"`, `market_signature: official`, key id `3cce0f471911a1cf`):
  - OCI reference: `oci:ghcr.io/nwverse/persona-extensions/imessage@sha256:ff7153f08f1b03a39de492ca9ab243c354e00f8346051d836ee4619baf00d025`
  - Layer SHA-256: `2804dea415df33b03cf9c8aa7c95a63cb583b69c24939cac6339770e843e44fd` (15,327,182 bytes, matched against Hub A's cached package tarball)
- **Browser:** Headless Chromium 158.0.8127.18 via `playwright-core` serving the `1ef2e3e1d9` web build in light and dark themes. Before- and after-handoff screenshots of the Messages detail page are attached to the PR rather than committed to the repository.

### Host defect uncovered during the run

An initial run at `5660f54e67` failed at Step 5 confirmation (`POST /api/v1/extensions/imessage/-/upgrade`) with HTTP `409 needs_triage_model`. Although `server/internal/extmgr/extensions.go` admitted the official `imessage` package like the built-in (`extensionConnectors.Delete`) and exempted it from the `triage_rules` manifest gate, `canEnableExtension` and `extensionsNeedingTriage` in `server/internal/extmgr/extension_inbox.go` exempted only `SourceBuiltin` (missed in unit tests because `server/internal/extmgr/harness_test.go` defaulted `ModelsUsable` to `true`). The defect was filed as #24357, fixed in #24387, and all steps below were re-run cleanly on `1ef2e3e1d9`.

## Step-by-step results (Steps 3–11)

| Step | Scope | Result | Verified evidence |
| --- | --- | --- | --- |
| 3 | Hub A (`full`): pair Linux node, configure built-in `imessage`, toggle `ai`, snapshot state and `pg_dump` | PASS | Paired isolated Linux `persona-node` (`linux-node-a`, display name `Linux Test Node`) in its own `HOME`. `PUT /api/v1/extensions/imessage/-/config` accepted `{"machines":["linux-node-a"]}` with HTTP `200` (no SQL workaround needed). Switched extension on (`200`); `PUT /api/v1/imessage/settings` toggled `ai: false` then `ai: true` (`200`). `GET /api/v1/imessage` returned `200` `status: not_configured` with the built-in non-Mac error text; `/api/v1/connectors?all=1` had 1 `imessage` row; `/api/v1/health` features included `modules` and `module.imessage`; `plugins` row recorded `source=builtin`, `enabled=true`, `installed_at=2026-12-06T20:29:24.167502+08:00`; `settings` had `imessage.ai=true` (and no `imessage.migrated_to_extension` row, as `hub.json` had no legacy `imessage.machine`). Captured `pg_dump` of `persona` and `persona_manager` plus light/dark screenshots before hand-off. |
| 4 | Hub A: stop node, check offline Detail (`zh-Hans` and `en`), restart | PASS | Stopping `linux-node-a` switched `GET /api/v1/imessage` to `200` `status: error` with the built-in offline error text for both `Accept-Language: zh-Hans` and `en` (the built-in module hard-codes Chinese). Restarting the node restored the exact Step 3 `not_configured` Detail. |
| 5 | Hub A: official catalog preview, permission rows, confirm upgrade, post-handoff comparison | PASS | Catalog listed `imessage 1.0.0` with `upgradable: true` and `installed_source: builtin`. Preview returned `200` (`upgrade: true`, `permissions_digest: ee02e4dd...`, `added_permissions`: `runs_code`, `hub` (`machines.read`), `node_runs_code`, `node_files`, `node_macos_privacy`). Confirming via `POST /api/v1/extensions/imessage/-/upgrade` completed with operation state `succeeded`. Verified: `plugins` row `source=installed`, `builtin_predecessor=true`, `previous_origin=builtin:imessage`, `previous_version=e2e-16271`, identical `config` (`{"machines":["linux-node-a"]}`), `enabled=true`, identical `installed_at`; `settings` `imessage.ai=true` and migration-marker state unchanged; 1 `imessage` connector; `module.imessage` present; `GET /api/v1/imessage` `zh-Hans` status and error byte-equal to Step 3 and `en` localized to `"Linux Test Node isn’t a Mac, or has no Messages data"`; post-handoff offline stop/start check returned `zh-Hans` offline text byte-equal to Step 4 and `en` localized to `"Linux Test Node is offline"`; Linux node program was not started (`node` rows empty). Light/dark after-handoff screenshots captured and inspected. |
| 6 | Hub A: Hand to Persona off hold and restore | PASS (with Linux boundary) | `PUT /api/v1/imessage/settings {"ai":false}` held the package connector off in the registry while `/api/v1/connectors?all=1` kept `enabled: true` and `status: not_configured` (never `disabled`, via `presentIMessageHold`). `GET /api/v1/subscriptions/catalog?connector=imessage` returned `status: disabled` with `sources: []` and `/api/v1/subscriptions/catalog` omitted `imessage`. Hub logs recorded the `ai` toggle with zero message content. Direct `nodes.call` `not_handed` refusal on `1ef2e3e1d9` was additionally verified via `TestIMessageProviderAINodesCallGate` and `TestIMessageProviderAIHoldOff` (`go test ./internal/extmgr/`, see deviations below). Switching `ai: true` restored the active state. |
| 7 | Hub A: `modules` row `{"disabled":["imessage"]}` + restart, then delete + restart | PASS | Seeded one synthetic knowledge-base file (`synthetic-16271.md`, SHA-256 recorded) and recorded `inbox_items` count (`0`) and `plugins` row. With `modules={"disabled":["imessage"]}` after restart: `imessage` absent from `modules: loaded`, `/api/v1/extensions`, `/api/v1/connectors?all=1`, and hello features (while the `modules` marker remained); `GET /api/v1/imessage` returned `404 not_configured`; synthetic KB file SHA-256, `inbox_items` count, and `plugins` row were unchanged. Deleting the `modules` row and restarting restored the `installed` provider, `module.imessage`, connector, and identical Detail. |
| 8 | Hub A: rollback to built-in | PASS | `POST /api/v1/extensions/imessage/-/rollback` returned `200`; `plugins` row reverted to `source=builtin`, `enabled=true`, identical `config` (`{"machines":["linux-node-a"]}`), and identical `installed_at`; `/api/v1/connectors?all=1` had 1 `imessage` connector (built-in module `Remote`, `auth_mode: none`); `module.imessage` remained set; `GET /api/v1/imessage` matched Step 3. |
| 9 | Hub B (`persona_without_imessage`): restore Step 3 `pg_dump`, dormant row, local upload refusal, catalog adoption | PASS (with two-stage upload note) | Restored Hub A's Step 3 dump (`persona`, `persona_manager`). Built-in `imessage` row stayed dormant (not in `modules: loaded`, `/api/v1/extensions`, or hello features; `GET /api/v1/imessage` returned `404`; DB row kept `source=builtin` and `config`). Local upload of the verbatim official `imessage 1.0.0` tarball was refused at `preview` with `400 invalid_plugin` (missing `triage_rules`); a second local directory upload with `triage_rules` added cleared `preview` (`200`) and was refused at `install` with `400 install_failed` (`"Invalid extension identity transition."`), leaving the dormant row unchanged. Installing official `imessage 1.0.0` from the catalog adopted the dormant row (`source=installed`, `builtin_predecessor=true`, `previous_origin=builtin:imessage`, `config={"machines":["linux-node-a"]}`, `enabled=true`, `module.imessage` on). Rollback on `persona_without_imessage` was refused (`400 rollback_failed`). |
| 10 | Hub C (`persona_core_only`): fresh catalog install | PASS | Started with `modules: loaded none` and no `module.imessage`, paired isolated Linux node `linux-node-c` (`Linux Core Node`), installed official `imessage 1.0.0` from the catalog without a triage model, set `machines: ["linux-node-c"]` via `PUT /api/v1/extensions/imessage/-/config` (`200`), and enabled it. `module.imessage` turned on, 1 `imessage` connector registered, and `GET /api/v1/imessage` answered `200` (`not_configured` in both `zh-Hans` and localized `en`). |
| 11 | `core-only-smoke.py` and `module-e2e.py --modules imessage` | PARTIAL (`core-only-smoke` PASS; `module-e2e` 43/43 `imessage` PASS, overall gate FAIL 142/152 on unrelated core selector) | `scripts/ci/core-only-smoke.py` printed `PASS` (61s). `scripts/ci/module-e2e.py --modules imessage` passed all 43/43 `imessage` checks across `on`, `off`, `back-on`, `older-hub`, and `mock-flags-off` in light and dark themes (zero page/console errors, zero leaked chunks) and 99/99 other core checks, but exited `FAIL` (`142 passed, 10 failed, 0 warnings`) solely on the pre-existing stale selector `[data-settings-group='outward-confirmation']` on `/settings?tab=advanced` in `web/e2e/module-gate.mjs:32`. |

## Deviations and verification boundaries

1. **Pre-existing stale core selector in `module-e2e.py` (Step 11):** All 10 failures out of 152 checks in `scripts/ci/module-e2e.py --modules imessage` came from `web/e2e/module-gate.mjs:32` waiting for `[data-settings-group='outward-confirmation']` on `/settings?tab=advanced` across the five phases in light and dark themes. On `1ef2e3e1d9`, `web/src/views/Settings.groups.test.tsx:173` asserts that `outward-confirmation` is no longer rendered under Advanced, and the captured browser screenshot confirmed the Advanced page itself rendered cleanly. No `imessage` check failed (43/43 PASS).
2. **Connector status line vs. `/api/v1/imessage` Detail on a Linux node (Step 5):** After hand-off, `GET /api/v1/imessage` queries the Linux node through the host bridge (`providerReader`), producing the exact non-Mac state (`zh-Hans` byte-equal to Step 3; `en` localized). Meanwhile, the official package's own `nodes.call` to `linux-node-a` receives `permission_denied` because `nodeRunsOn` excludes non-darwin machines (the package declares a darwin-only node program), so `/api/v1/connectors` — and therefore the Web `Account & connection` card while Hand to Persona is on — displays the package's pick-a-Mac setup sentence until a Mac is selected. When Hand to Persona is turned off in Step 6, `presentIMessageHold` projects `providerReader`'s last check onto `/api/v1/connectors`.
3. **Live `nodes.call` `not_handed` trigger on Linux (Step 6):** Because `linux-node-a` is not a Mac, the official package's `Watch` loop never observes `StateOK` and does not poll content reads on its own, while the host registry hold blocks manager-initiated tool, catalog, inbox, and archive calls. Live Hub A verified the registry hold, truthful connector presentation (`enabled: true`, status not `disabled`), catalog withholding, and zero content in hub logs; direct `nodes.call` `not_handed` refusal on `1ef2e3e1d9` was additionally verified via `go test -v -count=1 -run 'TestIMessageProviderAI|TestIMessageNodesCall|TestIMessageTriage|TestIMessageBuiltinMarketHandoff' ./internal/extmgr/` (all passed in 2.2s).
4. **Two-stage local upload refusal over the dormant orphan (Step 9):** Because the source-aware `triage_rules` exemption applies only to the verified official market, locally previewing the verbatim `imessage 1.0.0` tarball stops first at the connector admission gate (`400 invalid_plugin`, missing `triage_rules`). Adding `triage_rules` to a local copy of the same package cleared preview (`200`) and directly exercised the dormant-slot identity guard at install (`400 install_failed`: `"Invalid extension identity transition."`).
5. **Migration marker absence (Steps 3 and 5):** Hub A had no legacy `hub.json` `imessage.machine` entry, so `imessage.migrated_to_extension` was absent both before and after hand-off (confirmed unchanged across the swap).
6. **Mac-only checks remain out of scope:** Reading a Mac's `~/Library/Messages/chat.db` and Contacts through `/usr/bin/sqlite3`, TCC Full Disk Access attribution across fork/exec, and darwin `PERSONA_NODE_VIA` / `PERSONA_NODE_PRIVACY_PROGRAM` values require a Mac node and are verified separately.

## Mac node

Point-in-time Mac node parity run for #16271 (`T16271-V2`), December 6, 2026: starting the official `imessage 1.0.0` darwin node program through the real `server/internal/node` plugin host on a test Mac and comparing every wire-reachable reader answer against the built-in reader through `/usr/bin/sqlite3` on the synthetic fixture home.

**No real Messages data was read.** Only an isolated copy of `server/internal/modules/imessage/testdata/home` in a fresh temporary working directory was passed via `PERSONA_IMESSAGE_HOME`; `~/Library/Messages` on the test Mac was never read, listed, or touched, no software was installed, and all temporary directories and transferred files were removed after the run.

### Environment, build and package

- **Test Mac:** Apple Silicon test Mac (Apple M6, model class `Mac18,5`, `darwin/arm64`), macOS 27.0 (build `26A425`).
- **System SQLite:** `/usr/bin/sqlite3 --version` reported `3.54.0 2026-04-09 12:25:13 8fa8248e303219400c646a885e36dfc52eae33d83f4412e3f369b2be5373aapl (64-bit)`.
- **Node test binary:** Built from `origin/main` commit `d020f0f4c323571c2c1bbacbe703e223c29e8fab` (`d020f0f4c3`) with Go 1.27.3 (`CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go test -c -ldflags="-s -w" -o node-darwin-arm64.test ./internal/node` in `server/`); SHA-256 `ecb1198081f8079c314f28f653b899450d6d7238d68db94956f45e1f3ee8d41a`, verified on the test Mac before execution.
- **Official package:** `imessage` `1.0.0` fetched anonymously from GHCR by the signed catalog digest:
  - OCI reference: `oci:ghcr.io/nwverse/persona-extensions/imessage@sha256:ff7153f08f1b03a39de492ca9ab243c354e00f8346051d836ee4619baf00d025`
  - Layer SHA-256: `2804dea415df33b03cf9c8aa7c95a63cb583b69c24939cac6339770e843e44fd` (15,327,182 bytes, verified on both build host and test Mac before execution).
- **Synthetic fixture home:** Unmodified copy of `server/internal/modules/imessage/testdata/home` (`chat.db` SHA-256 `acf7027ca6bc75dbae3ace22cecf70324069c646b3b6181db67a909f5a7708d9`; `AddressBook-v22.abcddb` SHA-256 `e40fbfa2187c8a2878e42e9a71653d56321d84370261ed7e8daf0eaf091b2b84`).

### Harness result (`TestIMessagePackageAnswersLikeTheBuiltin`)

- **Command:** `PERSONA_IMESSAGE_PACKAGE=<tar.gz> PERSONA_IMESSAGE_HOME=<synthetic home> ./node-darwin-arm64.test -test.run '^TestIMessagePackageAnswersLikeTheBuiltin$' -test.v` (with `PERSONA_IMESSAGE_REAL_HOME_STATUS` explicitly unset).
- **Outcome:** Exit code `0`, `PASS` in `1.12s`.
  - The node's `pluginHost` unpacked, platform-repacked (`darwin-arm64`), installed (`plugin.node.put`), and started (`plugin.node.start`) the official `imessage 1.0.0` darwin program under id `imessage`, with a non-empty `PERSONA_NODE_PRIVACY_PROGRAM` confirmed in the started process's host spec environment.
  - All 31/31 wire-reachable reader parity cases matched the built-in reader after `plugin.node.sync` handed back to `localConnector` on the same synthetic home: `list_mac` (1), `chats` pagination and contact filtering (4), `older` unfiltered and `keep=contacts` across all 5 synthetic conversations (10, including `no_chat` for the non-contact conversation under `keep=contacts`), `changes` pagination (3), `search` queries (10, including empty-query error parity on `search_04`), and coded/plain error cases (`err_no_chat`, `err_unknown_method`, `err_other_id`).

```text
=== RUN   TestIMessagePackageAnswersLikeTheBuiltin
    imessage_package_darwin_test.go:228: the package process host spec contains a non-empty PERSONA_NODE_PRIVACY_PROGRAM
    imessage_package_darwin_test.go:327: case list_mac                     answers equal
    imessage_package_darwin_test.go:327: case chats_all                    answers equal
    imessage_package_darwin_test.go:327: case chats_small                  answers equal
    imessage_package_darwin_test.go:327: case chats_small_next             answers equal
    imessage_package_darwin_test.go:327: case chats_contacts               answers equal
    imessage_package_darwin_test.go:327: case older_imessage-6d07330f7a00  answers equal
    imessage_package_darwin_test.go:327: case older_contacts_imessage-6d07330f7a00 answers equal
    imessage_package_darwin_test.go:327: case older_imessage-977aee10ba29  answers equal
    imessage_package_darwin_test.go:327: case older_contacts_imessage-977aee10ba29 error code="no_chat" message="no such conversation" matches
    imessage_package_darwin_test.go:327: case older_imessage-c10388222af3  answers equal
    imessage_package_darwin_test.go:327: case older_contacts_imessage-c10388222af3 answers equal
    imessage_package_darwin_test.go:327: case older_imessage-e3726f993b78  answers equal
    imessage_package_darwin_test.go:327: case older_contacts_imessage-e3726f993b78 answers equal
    imessage_package_darwin_test.go:327: case older_imessage-a37ddf0b269b  answers equal
    imessage_package_darwin_test.go:327: case older_contacts_imessage-a37ddf0b269b answers equal
    imessage_package_darwin_test.go:327: case changes_first                answers equal
    imessage_package_darwin_test.go:327: case changes_small                answers equal
    imessage_package_darwin_test.go:327: case changes_small_next           answers equal
    imessage_package_darwin_test.go:327: case search_00                    answers equal
    imessage_package_darwin_test.go:327: case search_01                    answers equal
    imessage_package_darwin_test.go:327: case search_02                    answers equal
    imessage_package_darwin_test.go:327: case search_03                    answers equal
    imessage_package_darwin_test.go:327: case search_04                    error code="" message="empty query" matches
    imessage_package_darwin_test.go:327: case search_05                    answers equal
    imessage_package_darwin_test.go:327: case search_06                    answers equal
    imessage_package_darwin_test.go:327: case search_07                    answers equal
    imessage_package_darwin_test.go:327: case search_08                    answers equal
    imessage_package_darwin_test.go:327: case search_09                    answers equal
    imessage_package_darwin_test.go:327: case err_no_chat                  error code="no_chat" message="no such conversation" matches
    imessage_package_darwin_test.go:327: case err_unknown_method           error code="" message="unknown method connector.nope" matches
    imessage_package_darwin_test.go:327: case err_other_id                 error code="" message="no connector other on this machine" matches
--- PASS: TestIMessagePackageAnswersLikeTheBuiltin (1.12s)
PASS
```

### Real-home macOS privacy verdict

- **Status:** `not run: awaiting approval` (no maintainer approval for `PERSONA_IMESSAGE_REAL_HOME_STATUS=1` is recorded on #16271).
- **Privacy-grant inheritance:** `privacy-grant inheritance unverified`. While `PERSONA_NODE_PRIVACY_PROGRAM` presence in the started child's host spec environment is verified above, live macOS TCC responsible-process attribution on a real `~/Library/Messages` database remains unverified until maintainer approval is granted.
