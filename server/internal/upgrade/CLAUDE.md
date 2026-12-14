# Upgrade policy

## Must

- Preserve N-1 and bridge compatibility. Keep generation 1 readable and writable on both tracks.
- Register controlled steps separately from activation. Reserve cutover for a dedicated review with evidence
  from the stable bridge release, N-1 tests and a recovery drill.
- Call `db.ApplyControlledMigration` only from `internal/upgrade` after preflight and explicit permission.

## Must Not

- Never activate a cutover in `hub-preflight.json` in an ordinary PR. Keep format 1 for legacy launchers.
- Never raise the minimum database generation and `MinClientProtocol` in the same PR or release.

## Verify

From the repository root, run the caller guard and the race suite, including `TestPublishedHubPolicy`,
`TestPublishedPolicyAndCandidateAgree` and `TestBridgePolicyFloors`. Set `PERSONA_TEST_DATABASE_URL` for database cases.

```sh
cd server &&
go test ./internal/archguard -run TestControlledMigration &&
go test -race ./internal/upgrade/...
```

## Docs

- [Hub preflight](../../../docs/operations/hub-update.md#opt-in-hub-preflight)
- [Controlled cutover drill](../../../docs/operations/testing.md#controlled-upgrade-cutover-drill)
