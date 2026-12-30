#!/bin/bash
set -euo pipefail
source "$(dirname "$0")/common.sh"

# Bounded parallel execution for independent read-only repository guards.
# Every guard runs even when another fails, so one failure never hides the next; logs are replayed in declaration
# order and the script exits nonzero if any guard failed.
if [ -n "${CI_GUARDS_JOBS:-}" ]; then
  max_jobs="$CI_GUARDS_JOBS"
else
  detected_cpus="$(nproc 2>/dev/null || getconf _NPROCESSORS_ONLN 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null || printf '4')"
  if [ "$detected_cpus" -gt 6 ]; then
    max_jobs=6
  elif [ "$detected_cpus" -lt 1 ]; then
    max_jobs=1
  else
    max_jobs="$detected_cpus"
  fi
fi
case "$max_jobs" in
  ''|*[!0-9]*|0)
    printf 'guards: CI_GUARDS_JOBS must be a positive integer; got %s\n' "$max_jobs" >&2
    exit 2
    ;;
esac

# Cap inner privacy_check.py worker fan-out when running alongside other parallel guards so
# concurrent CPU-heavy ratchets (sleep_ratchet, everyday_copy_ratchet) never get starved on shared runners.
if [ "$max_jobs" -gt 1 ] && [ -z "${PERSONA_PRIVACY_JOBS:-}" ]; then
  export PERSONA_PRIVACY_JOBS=4
fi

log_dir="$(mktemp -d "${TMPDIR:-/tmp}/persona-ci-guards.XXXXXX")"
cleanup() {
  rm -rf "${log_dir:?}"
}
trap cleanup EXIT
trap 'jobs -rp | xargs -r kill 2>/dev/null || true; exit 130' INT

guard_labels=()
guard_idx=0

wait_slot() {
  local limit="$1"
  while [ "$(jobs -rp | wc -l | tr -d ' ')" -ge "$limit" ]; do
    sleep 0.05
  done
}

run_guard_task() {
  local idx="$1" label="$2" timeout="$3"
  shift 3
  local log_file="${log_dir}/${idx}.log"
  local rc_file="${log_dir}/${idx}.rc"
  local rc=0
  ci_run_step "$label" "$timeout" "$@" >"$log_file" 2>&1 || rc=$?
  printf '%s\n' "$rc" >"$rc_file"
}

ci_run() {
  local label="$1" timeout="$2"
  shift 2
  local idx
  idx="$(printf '%04d' "$guard_idx")"
  guard_labels+=("$label")
  guard_idx=$((guard_idx + 1))
  if [ "$max_jobs" -eq 1 ]; then
    run_guard_task "$idx" "$label" "$timeout" "$@"
  else
    wait_slot "$max_jobs"
    run_guard_task "$idx" "$label" "$timeout" "$@" &
  fi
}

# The full-tree scan grows with the tracked tree (60,423 files measured clean in
# 628s on the 0.25.0-beta.3 source in the Android release lane; ~61.9k by
# 2026-12-23) and the old 180s cap kills it deterministically (issue #39447).
# 900s matches the container lane (#38947); the scan rules are unchanged.
# Declared first so heavy checks start immediately in parallel with the rest.
ci_run 'Repository privacy' 900 python3 scripts/privacy_check.py
# Fixed time.Sleep calls in Go tests may stay or fall, never rise. A // sleep-ok: <reason> line does not count.
ci_run 'Fixed sleeps' 120 python3 scripts/ci/sleep_ratchet.py
# Engineering jargon and UI anti-patterns in everyday web copy may stay or fall, never rise (#18027).
ci_run 'Everyday web copy' 120 python3 scripts/ci/everyday_copy_ratchet.py
# Cross-client public placement parity, shared slots and legacy defaults (#28869).
ci_run 'UI placement ratchet' 60 python3 scripts/ci/ui_placement_ratchet.py
# Generated wire types (schema/extension, schema/wire) match their schemas; fixture samples hold to schema/wire; no
# hand-written copy of a generated type returns (#7891 stage 5).
ci_run 'Generated wire types' 120 python3 scripts/test/test_wire_schema.py
# Hex colors, arbitrary radii, shadows and motion past the web tokens, and sticky beside overflow-hidden, may stay or
# fall, never rise; so may networkidle waits in the browser end-to-end scripts (#22564).
ci_run 'Web design tokens' 60 python3 scripts/ci/web_token_ratchet.py
# Standalone extensions under extensions/<id>/ may only depend on sdk/go, sdk/ts, and pluginkit —
# never outer repository directories or sibling extensions.
ci_run 'Extension import isolation' 60 python3 scripts/extensions/check-isolation.py
# Weak types in the contract packages and the hub's handlers may stay or fall, never rise, and with a base no
# exception may add room (docs/operations/testing.md "Count ratchets", #15397). Needs Go: the hosted runner's go fetches
# the toolchain server/go.mod names; without go the step fails, it is never skipped.
ci_run 'Wire types ratchet' 300 python3 scripts/ci/wire_types_ratchet.py
# Hard-coded px font sizes in web/src may stay or fall, never rise (docs/design/task-cards.md 4.1).
ci_run 'Web font sizes' 60 python3 scripts/ci/web_font_ratchet.py
ci_run 'External service references' 180 python3 scripts/test/test_external_service_refs.py
ci_run 'Case-sensitive paths' 60 python3 scripts/test/test_path_case.py
if [ -n "${CI_BASE_SHA:-}" ]; then
  ci_run 'Commit and changed-file privacy' 180 python3 scripts/privacy_check.py --range "${CI_BASE_SHA}..HEAD"
fi
# CI_BASE_SHA when the workflow set it, otherwise the clone's default branch. A migration already on that base
# cannot be edited, deleted or renamed (comment- and whitespace-only edits pass), and a new one is named by the UTC
# second it was written (YYYYMMDDHHMMSS_<name>.sql), not a hand-picked number.
ci_run 'Frozen migrations' 60 python3 scripts/ci/migration_freeze.py
# Every SQL migration must stay expand-only so N-1 can keep running on the new schema during blue-green cutover.
ci_run 'Migration expand-only contract DDL' 60 python3 scripts/ci/migration_contract_check.py
# How often non-test Core Go code names an official extension id as a string literal may stay or fall, never rise
# (#45033). Ids come from extensions/; the merge base and the change are counted with the same ids, no baseline file.
ci_run 'Core extension name references' 60 python3 scripts/ci/extension_name_ratchet.py
ci_run 'Web e2e networkidle waits' 60 python3 scripts/ci/web_e2e_wait_ratchet.py
# Disables of web/src's feature-module boundary (web/eslint.modules.config.mjs) may stay or fall, never rise (#13434).
ci_run 'Web module boundary disables' 60 python3 scripts/ci/web_module_boundary_ratchet.py
ci_run 'Core UI governance registry' 60 python3 scripts/ci/ui_governance/registry.py
# Lines of Chinese, Japanese or Korean text in docs/, and CLAUDE.md's length, may stay or fall, never rise (#22564).
ci_run 'Docs English only' 60 python3 scripts/ci/docs_english_ratchet.py
ci_run 'CLAUDE.md size' 60 python3 scripts/ci/claude_md_size_ratchet.py
# Enum-like text columns without a CHECK and JSON columns with neither a shape CHECK nor an "opaque: <reason>" note
# may only go, never come: a new one fails (docs/operations/testing.md "Count ratchets", #15397). No Go needed.
ci_run 'Migration enum and JSON checks' 60 python3 scripts/ci/migration_enum_check.py
ci_run 'Prompt language migration' 60 python3 scripts/ci/prompt_language_ratchet.py
# Model-facing prompts and built-in skills are English single-source; CJK may only disappear (#31001).
ci_run 'Prompt English single source' 60 python3 scripts/ci/prompt_english_ratchet.py
# A change to the voice module's code raises the official voice package version it records (#28665); with no
# CI_BASE_SHA there is nothing to compare and it passes.
ci_run 'Voice package record' 60 python3 scripts/ci/voice_package_record.py
# No Apple source imports CallKit and no build setting links it: App Review rejects that for China (#9290,
# docs/operations/release.md "No CallKit"). scripts/ci/apple.sh checks the built apps' binaries too.
ci_run 'No CallKit in Apple sources and build settings' 120 python3 scripts/test/test_apple_no_callkit.py

wait

failed=()
for ((i = 0; i < guard_idx; i++)); do
  idx="$(printf '%04d' "$i")"
  cat "${log_dir}/${idx}.log"
  rc="$(cat "${log_dir}/${idx}.rc")"
  if [ "$rc" -ne 0 ]; then
    failed+=("${guard_labels[$i]}")
  fi
done

if [ "${#failed[@]}" -gt 0 ]; then
  printf '\nRepository guards: %d failed\n' "${#failed[@]}"
  printf '  %s\n' "${failed[@]}"
  exit 1
fi
