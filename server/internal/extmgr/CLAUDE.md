# Extension manager

## Must

- Keep Core minimal. Extensions use only the public SDK, manifest and granted capabilities.
- On disable, stop the runtime, pause jobs and withdraw all entries, tools and prompts. Keep settings, grants,
  secrets and data for re-enable.
- On uninstall, also remove the package, computer installs, schedules, grants and secret bindings.
  Retain business data, backups and plain preferences by default.
- On explicit owner request, purge the retained data, storage spaces, backups and preferences too.

## Must Not

- Never add extension-specific glue to Core, including hardcoded IDs, imports or special routes.
- Never leave active contributions after disable or uninstall. Never infer consent to purge from uninstall.

## Verify

Run from the repository root. Set `PERSONA_TEST_DATABASE_URL` to a test Postgres instance for database cases.

```sh
cd server &&
go test ./internal/archguard -run Extension &&
go test -race ./internal/extmgr/...
```

## Docs

- [Public extension contracts](../../../docs/extensions/core-only-features.md#what-an-extension-can-add-to-core)
- [Disable, uninstall and purge](../../../docs/extensions/extensions.md#install-upgrade-roll-back-uninstall)
