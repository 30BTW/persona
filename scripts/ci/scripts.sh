#!/bin/bash
set -euo pipefail
source "$(dirname "$0")/common.sh"
# The Python suites take most of this lane; the other checks, most of them the Apple and Android catalogs, run beside
# them, and their output follows the suites'. Every check runs even when another fails; the lane fails if any did.
# Unsharded runs execute every shared non-Python check; multi-shard runs (N >= 2) split the read-only shared checks
# evenly across shard 0 (Apple catalogs, workflow/shell lint, website, browser extension) and shard 1 (Android
# translations/ratchets/budgets) so neither shard becomes a critical-path outlier while keeping 100% coverage.
# Shards 2..N-1 run only their disjoint Python test partition.
RUN_SHARED_GROUP_A=1
RUN_SHARED_GROUP_B=1
if [ -n "${CI_PYTHON_SHARD_INDEX:-}" ]; then
  shard_count="${CI_PYTHON_SHARD_COUNT:-1}"
  if [ "$shard_count" -ge 2 ] 2>/dev/null; then
    case "${CI_PYTHON_SHARD_INDEX}" in
      0)
        RUN_SHARED_GROUP_A=1
        RUN_SHARED_GROUP_B=0
        ;;
      1)
        RUN_SHARED_GROUP_A=0
        RUN_SHARED_GROUP_B=1
        ;;
      *)
        RUN_SHARED_GROUP_A=0
        RUN_SHARED_GROUP_B=0
        ;;
    esac
  elif [ "${CI_PYTHON_SHARD_INDEX}" != "0" ]; then
    RUN_SHARED_GROUP_A=0
    RUN_SHARED_GROUP_B=0
  fi
fi
others=""
others_pid=""
if [ "$RUN_SHARED_GROUP_A" -eq 1 ] || [ "$RUN_SHARED_GROUP_B" -eq 1 ]; then
  others="$(mktemp "${TMPDIR:-/tmp}/persona-ci-scripts.XXXXXX")"
  trap 'rm -f "$others"' EXIT
  (
    rc=0
    if [ "$RUN_SHARED_GROUP_A" -eq 1 ]; then
      ci_run 'Issue-link workflow tests' 120 node scripts/test/pr_needs_issue_test.mjs || rc=1
      ci_run 'Apple catalogs and localization source' 180 python3 scripts/i18n/apple_l10n.py check || rc=1
      ci_run 'Workflow syntax and shell lint' 180 actionlint || rc=1
      # One file per step: bash -n reads only its first file, the rest become that script's arguments.
      ci_run 'Site language check shell syntax' 30 bash -n scripts/release/site_language_check.sh || rc=1
      ci_run 'Publish script shell syntax' 30 bash -n scripts/release/publish.sh || rc=1
      ci_run 'Extension package script syntax' 30 bash -n scripts/extensions/package.sh || rc=1
      ci_run 'Website worker, release and bilingual page tests' 180 node --test site/worker.test.mjs site/releases.test.mjs site/i18n.test.mjs site/home-layout.test.mjs || rc=1
      ci_run 'Browser extension unit tests' 60 node --test browser-extension/test/*.test.mjs || rc=1
    fi
    if [ "$RUN_SHARED_GROUP_B" -eq 1 ]; then
      ci_run 'Android translations' 180 python3 scripts/app/android_i18n_check.py || rc=1
      ci_run 'Android token ratchet' 180 python3 scripts/app/android_token_baseline.py || rc=1
      ci_run 'Android motion ratchet' 180 python3 scripts/app/android_motion_baseline.py || rc=1
      ci_run 'Android design-system slot order' 180 python3 scripts/app/android_slot_order.py || rc=1
      ci_run 'Android Compose size budget' 60 python3 scripts/app/android_compose_budget.py || rc=1
      ci_run 'Android nested Throwable name rules' 60 python3 scripts/app/android_nested_throwables.py || rc=1
    fi
    exit "$rc"
  ) > "$others" 2>&1 &
  others_pid=$!
fi
suites_rc=0
ci_run 'Python script suites and repository source/doc guards' 900 python3 scripts/ci/python-tests.py || suites_rc=$?
others_rc=0
if [ -n "$others_pid" ]; then
  wait "$others_pid" || others_rc=$?
  cat "$others"
fi
[ "$suites_rc" -eq 0 ] || exit "$suites_rc"
exit "$others_rc"
