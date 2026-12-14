# Android client

## Must

- Connect optional modules through `:core:moduleapi`. Only `:app` may depend on `:module:*`, and only
  `Modules.kt` in the app may name module code. Keep the app working with no modules.
- Register optional Core UI actions under one stable ID in the Go catalog, `spec/ui-governance/core/` and
  Android bindings. Use the registered slot and start every new placement scope `hidden`.
- Ship `en`, `zh-Hans` and `ja` together in the owning module's `strings.xml` resources under `values`,
  `values-zh` and `values-ja`. Keep Assistant copy free of jargon.

## Must Not

- Never depend on `:feature:*`, `:platform:*` or `:app` from `:core:*`.
- Never bypass the placement registry or override a user's choices.
- Never raise lint, module guard or UI baselines. Fix new violations and remove obsolete allowances.

## Verify

Inspect changed screens in light and dark mode. From the repository root, check the committed change.

```sh
python3 scripts/ci/changed_ratchets.py --ui-only --base origin/main --head HEAD &&
cd android && ./gradlew test lint :app:moduleGuard &&
./gradlew -Ppersona.modules= :app:testDebugUnitTest :app:lintDebug
```

## Docs

- [Module boundaries](../docs/android/android.md#modules)
- [Core UI registration](../docs/architecture/core-ui-governance.md#maintaining-a-change)
