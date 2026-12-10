# UI placement fixtures

These synthetic cases pin the Phase 0-b contract of [#28869](https://github.com/nwverse/persona/issues/28869) for every client. The region and entry IDs are sample domain declarations.

| File | What to replay |
| --- | --- |
| [wire.json](wire.json) | A canonical request and receipt cover every named operation, including an explicit zero limit. The invalidation and conflict show the values a client uses to reread. |
| [upgrades.json](upgrades.json) | Evaluate the same accepted layout and overrides against both recommendations. Each expected projection is a server result. The host filters that result by its implementation ID and compares visible IDs, region, order, group and variant. |
| [writes.json](writes.json) | Submit the steps in order, carrying the row forward only after a successful write. Omitted input layout or recommendation uses the canonical example in `wire.json`. An omitted expected layout means the input row must survive unchanged. The original writer knows the Phase 0-b contract and writes named leaves of a row from a simulated newer writer. Compare the full stored JSON, including unrecognized fields, enums and array order. |
| [activation.json](activation.json) | Apply two candidate initializations to one existing Hub. The first supplied baseline wins. The retired mode appears only in the old navigation input. A separate explicitly created Hub starts with the current recommendation. For reconnect, replay the old client's write on its navigation row and compare both records, including the explicit empty phone pins. |

Go runs the domain and preserving storage adapter against the same rows. A database-gated Go test also runs first initialization through `db.UpdateSetting` using independent connections. The Web tests consume the canonical projection and request types and exercise the existing reconnect writer. Translation of older layout contracts, transport delivery and tests with previously shipped binaries are tracked in subsequent phases.
