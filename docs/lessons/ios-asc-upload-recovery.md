# Lessons: iOS App Store Connect upload timeouts and IPA recovery

## `buildUploadFiles` reservation timeout signature (#33470)

- An iOS TestFlight release run can pass the entire ~5-hour Xcode archive, signing, entitlements, and bundle-privacy checks and still fail at the first App Store Connect (ASC) control-plane upload reservation request:

  ```text
  Error: builds upload: failed to create file reservation:
  Post "https://api.appstoreconnect.apple.com/v1/buildUploadFiles":
  context deadline exceeded
  ```

- The ASC CLI defaults to a ~30 s control-plane timeout, which the runner-to-ASC path intermittently exceeds. When this failure happens at the reservation step, ASC creates no build record and no duplicate build cleanup is needed.
- Never couple archive/export with the ASC upload step without persisting the exported IPA first; otherwise a transient network timeout destroys the signed IPA when the ephemeral macOS runner exits.

## Explicit `ASC_TIMEOUT` and bounded upload retries

- `scripts/release/asc_cli.py` sets `ASC_TIMEOUT=180s` by default for `builds upload` and `upload-ipa` (honoring any non-empty `ASC_TIMEOUT` override from the caller environment). Both `.github/workflows/ios-release.yml`, `.github/workflows/release-pr.yml`, and `scripts/release/release.sh` pass `ASC_TIMEOUT` explicitly.
- On transient control-plane, reservation, or transport timeout errors (such as `context deadline exceeded`, `i/o timeout`, `failed to create file reservation` timeouts, connection resets, or 429/5xx responses), `asc_cli.py` retries with bounded exponential backoff:
  - `ASC_UPLOAD_MAX_ATTEMPTS` (default `3`)
  - `ASC_UPLOAD_BACKOFF_SECONDS` (default `15`, sleeping `15s`, `30s`, ...)
- Non-transient failures stop immediately with zero retries: 401/403 authentication or permission errors, invalid or malformed IPA archives, bundle identifier or code-signing errors, and 409/422 duplicate build versions.

## Persisted IPA artifacts before upload

- Both `.github/workflows/ios-release.yml` and `.github/workflows/release-pr.yml` run `NO_ASC_UPLOAD=1 scripts/release/release.sh <build>` first (keeping dSYM upload enabled while skipping ASC upload), stage the signed `Persona.ipa` together with `ipa-export.json` (`build`, `marketing_version`, `bundle_id`, `checkout_sha`, `ipa_bytes`, `sha256`), and upload that artifact with `overwrite: true` (safe on reruns) **before** calling ASC:
  - `ios-release.yml`: `ios-exported-ipa-<build>-<run-id>` (14-day retention)
  - `release-pr.yml`: `release-pr-apple-ipa-<pr>-<commit>` (7-day retention)
- If the ASC upload step fails after retries, the signed IPA remains downloadable on the failed run, and `ios-release.yml` also preserves `release-evidence/asc-upload.log` in `ios-testflight-failure-log-<run-id>` without altering the success-path `ios-testflight-evidence-<run-id>` artifact contract.

## Recovering an upload without re-archiving

### Option 1: Re-upload in GitHub Actions (`ios-release.yml`)

Trigger `ios-release.yml` via `workflow_dispatch` (authorized for `chyroc` only) with the failed same-repository run ID:

```bash
gh workflow run ios-release.yml \
  -f source_ref=<checkout-sha> \
  -f ipa_artifact_run_id=<failed-run-id>
```

- Pass `-f ipa_artifact_name=<artifact-name>` only when the source run contains more than one IPA artifact.
- The recovery run skips the multi-hour Rust build, signing-keychain import, Xcode archive, and export. It verifies that the source run belongs to the same repository, an authorized Apple release workflow, and `chyroc`, downloads the persisted artifact, checks the IPA byte size, SHA-256, `CFBundleVersion`, `aps-environment=production`, bundle privacy, push relay, debug switches, and `entitlements.py check`, then uploads with `ASC_TIMEOUT=180s` and bounded retry, waits for `VALID`, and records `ios-testflight-evidence-<run-id>`.

### Option 2: Download and upload locally

1. Download the persisted IPA artifact from the failed run into a fresh directory outside the checkout:

   ```bash
   gh run download <failed-run-id> \
     --name ios-exported-ipa-<build>-<failed-run-id> \
     --dir /tmp/ios-ipa-recovery
   ```

2. Run the verified IPA-only upload entry point (either directly via `asc_cli.py` or through `release.sh`):

   ```bash
   python3 scripts/release/asc_cli.py upload-ipa \
     --ipa /tmp/ios-ipa-recovery/Persona.ipa \
     --metadata /tmp/ios-ipa-recovery/ipa-export.json \
     --build-number <build>
   ```

   Or equivalently:

   ```bash
   IPA_PATH=/tmp/ios-ipa-recovery/Persona.ipa \
     IPA_METADATA=/tmp/ios-ipa-recovery/ipa-export.json \
     scripts/release/release.sh <build>
   ```

3. Wait for TestFlight processing and group attachment:

   ```bash
   python3 scripts/release/asc_testflight.py wait 45 <build>
   ```
