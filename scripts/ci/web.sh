#!/bin/bash
set -euo pipefail
source "$(dirname "$0")/common.sh"
# Give the prebuild's privacy step the same change range as the guards. Without a base, its wrapper
# keeps the full tracked-tree scan; an already-passed gate may name a range through PRIVACY_GATE_RANGE.
if [ -z "${PRIVACY_CHECK_RANGE:-}" ] && [ -z "${PRIVACY_GATE_RANGE:-}" ] && [ -n "${CI_BASE_SHA:-}" ]; then
  export PRIVACY_CHECK_RANGE="${CI_BASE_SHA}..HEAD"
fi
# Unsharded runs and hosted shard 1/N run lint, typecheck, and both builds (full + core-only).
# Shards 2/N..N/N skip duplicate lint/typecheck/build work and execute only their disjoint Vitest slices.
RUN_SHARED_CHECKS=1
if [ -n "${PERSONA_WEB_TEST_SHARD:-}" ]; then
  case "${PERSONA_WEB_TEST_SHARD}" in
    1/*) RUN_SHARED_CHECKS=1 ;;
    *) RUN_SHARED_CHECKS=0 ;;
  esac
fi
ci_run 'Web install' 600 bash -c 'cd web && npm ci --no-audit --no-fund'
if [ "$RUN_SHARED_CHECKS" -eq 1 ]; then
  ci_run 'Web lint' 300 bash -c 'cd web && npm run lint'
  # The typecheck and the build (whose own tsc -b then has the typecheck's build info) run beside the tests rather than
  # after them: neither reads what the other writes (the build writes web/dist, ../dist/public-share and public/pake,
  # which npm test does not read). Their output follows the tests'; the exit code is the first failed step's, in this order.
  log="$(mktemp "${TMPDIR:-/tmp}/persona-web-build.XXXXXX")"
  trap 'rm -f "$log"' EXIT
  (
    set -e
    ci_run 'Web typecheck' 300 bash -c 'cd web && npm run typecheck'
    ci_run 'Web build and privacy' 600 bash -c 'cd web && npm run build'
  ) > "$log" 2>&1 &
  build_pid=$!
  tests_rc=0
  # The inner watchdog stops and reports its own processes first; the outer runner leaves 20 seconds for that cleanup.
  ci_run 'Web tests' 920 bash -c 'cd web && PERSONA_WEB_TEST_TIMEOUT_MS=900000 npm test' || tests_rc=$?
  build_rc=0
  wait "$build_pid" || build_rc=$?
  cat "$log"
  if [ "$build_rc" -ne 0 ]; then exit "$build_rc"; fi
  if [ "$tests_rc" -ne 0 ]; then exit "$tests_rc"; fi
  # Persona Core alone (#13932, docs/web/web.md "Modules"): built and tested with zero feature modules. Fails when a file
  # outside web/src/modules reaches a module's files, or a core test only passes with a module registered.
  ci_run 'Web core-only build' 600 bash -c 'cd web && npm run build:core-only'
  ci_run 'Web core-only tests' 920 bash -c 'cd web && PERSONA_WEB_TEST_TIMEOUT_MS=900000 npm run test:core-only'
else
  # Non-first hosted shards validate PERSONA_WEB_TEST_SHARD inside npm test (web/scripts/test-shard.mjs) and run only
  # their disjoint full and core-only Vitest partitions; shard 1 owns lint, typecheck, and both builds.
  ci_run 'Web tests' 920 bash -c 'cd web && PERSONA_WEB_TEST_TIMEOUT_MS=900000 npm test'
  ci_run 'Web core-only tests' 920 bash -c 'cd web && PERSONA_WEB_TEST_TIMEOUT_MS=900000 npm run test:core-only'
fi
