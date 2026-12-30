#!/bin/bash
set -euo pipefail
source "$(dirname "$0")/common.sh"

# Bounded parallel execution for independent runtime and SDK checks.
# Defaults to 3 concurrent suites, and bounds each package's inner `node --test` worker concurrency
# (`CI_RUNTIMES_TEST_CONCURRENCY`, default 3) so concurrent suites never oversubscribe a 6-10 vCPU runner and starve
# load-sensitive timers (such as rapid SIGTERM startup waits and ACP worker recycle windows).
max_jobs="${CI_RUNTIMES_JOBS:-3}"
test_concurrency="${CI_RUNTIMES_TEST_CONCURRENCY:-3}"
case "$max_jobs" in
  ''|*[!0-9]*|0)
    printf 'runtimes: CI_RUNTIMES_JOBS must be a positive integer; got %s\n' "$max_jobs" >&2
    exit 2
    ;;
esac
case "$test_concurrency" in
  ''|*[!0-9]*|0)
    printf 'runtimes: CI_RUNTIMES_TEST_CONCURRENCY must be a positive integer; got %s\n' "$test_concurrency" >&2
    exit 2
    ;;
esac

# Run the two tiny install/build prerequisites first so integrations/antigravity tests never race its build check.
# sdk/ts install and antigravity install+check:build are independent, so run them in parallel with isolated logs.
log_dir="$(mktemp -d "${TMPDIR:-/tmp}/persona-ci-runtimes.XXXXXX")"
cleanup() {
  rm -rf "${log_dir:?}"
}
trap cleanup EXIT

run_task() {
  local idx="$1" name="$2" label="$3" timeout="$4"
  shift 4
  local log_file="${log_dir}/${idx}.log"
  local rc_file="${log_dir}/${idx}.rc"
  local rc=0
  ci_run "$label" "$timeout" "$@" >"$log_file" 2>&1 || rc=$?
  printf '%s\n' "$rc" >"$rc_file"
  printf '%s\n' "$name" >"${log_dir}/${idx}.name"
}

# Wait until fewer than max_jobs background jobs are active.
wait_slot() {
  local limit="$1"
  while [ "$(jobs -rp | wc -l | tr -d ' ')" -ge "$limit" ]; do
    sleep 0.1
  done
}

# Phase 1: fast independent installs and build check (sdk/ts install || antigravity install+build check).
prereq_labels=(
  'TypeScript SDK install'
  'Antigravity runtime TypeScript install, typecheck and build check'
)
run_task 0 'sdk/ts install' "${prereq_labels[0]}" 600 bash -c 'cd sdk/ts && npm ci --no-audit --no-fund' &
run_task 1 'integrations/antigravity check:build' "${prereq_labels[1]}" 300 bash -c 'cd integrations/antigravity && npm ci --no-audit --no-fund && npm run check:build' &
wait

prereq_rc=0
for idx in 0 1; do
  cat "${log_dir}/${idx}.log"
  rc="$(cat "${log_dir}/${idx}.rc")"
  if [ "$rc" -ne 0 ] && [ "$prereq_rc" -eq 0 ]; then
    prereq_rc="$rc"
  fi
done
if [ "$prereq_rc" -ne 0 ]; then
  exit "$prereq_rc"
fi

# Phase 2: run every independent suite concurrently with bounded parallelism:
# - TypeScript SDK tests/typecheck/portability
# - Every integrations/*/package.json npm test
# - Pinned OpenCode MCP isolation and policy contracts (fake model)
# Every suite runs even when another fails: one red package must not hide results of the suites that follow.
# Each suite writes to its own temp log, replayed in deterministic order; failures are aggregated and exit nonzero.
rm -f "${log_dir:?}"/*.log "${log_dir:?}"/*.rc "${log_dir:?}"/*.name

task_names=()
task_idx=0

# Heavy suites first so long tails (antigravity ~180s, opencode-contract ~160s, sdk/ts ~72s, paseo ~60s) start immediately.
launch_suite() {
  local name="$1" label="$2" timeout="$3"
  shift 3
  wait_slot "$max_jobs"
  local idx
  idx="$(printf '%04d' "$task_idx")"
  task_names+=("$name")
  run_task "$idx" "$name" "$label" "$timeout" "$@" &
  task_idx=$((task_idx + 1))
}

# Collect integration directories sorted deterministically, putting antigravity first if present so it starts on slot 1.
integration_dirs=()
if [ -f "integrations/antigravity/package.json" ]; then
  integration_dirs+=("integrations/antigravity")
fi
for package in integrations/*/package.json; do
  [ -f "$package" ] || continue
  directory="${package%/package.json}"
  if [ "$directory" = "integrations/antigravity" ]; then
    continue
  fi
  integration_dirs+=("$directory")
done

# Schedule long-running suites first to minimize wall-clock critical path.
if [ "${#integration_dirs[@]}" -gt 0 ] && [ "${integration_dirs[0]}" = "integrations/antigravity" ]; then
  launch_suite "integrations/antigravity" "integrations/antigravity tests" 300 bash -c 'cd "$1" && npm test -- "--test-concurrency=$2"' bash "integrations/antigravity" "$test_concurrency"
fi
launch_suite "opencode-contract" 'Pinned OpenCode MCP isolation and policy contracts (fake model)' 600 node scripts/ci/opencode-contract.mjs
launch_suite "sdk/ts" 'TypeScript SDK source authoring, portability, types and tests' 600 bash -c 'cd sdk/ts && npm run test:portable && npm run typecheck && bun test'

for directory in "${integration_dirs[@]}"; do
  if [ "$directory" = "integrations/antigravity" ]; then
    continue
  fi
  launch_suite "$directory" "$directory tests" 300 bash -c 'cd "$1" && npm test -- "--test-concurrency=$2"' bash "$directory" "$test_concurrency"
done

wait

# Replay logs in a stable, readable order (sdk/ts, sorted integrations/*, opencode-contract) and aggregate failures.
# Build index lookup from task_names so replay order stays consistent with the historical sequential output.
replay_order=()
find_idx() {
  local target="$1" i
  for ((i = 0; i < ${#task_names[@]}; i++)); do
    if [ "${task_names[$i]}" = "$target" ]; then
      printf '%04d' "$i"
      return 0
    fi
  done
  return 1
}

replay_order+=("$(find_idx "sdk/ts")")
for package in integrations/*/package.json; do
  [ -f "$package" ] || continue
  directory="${package%/package.json}"
  replay_order+=("$(find_idx "$directory")")
done
replay_order+=("$(find_idx "opencode-contract")")

failures=()
for idx in "${replay_order[@]}"; do
  cat "${log_dir}/${idx}.log"
  rc="$(cat "${log_dir}/${idx}.rc")"
  if [ "$rc" -ne 0 ]; then
    failures+=("$(cat "${log_dir}/${idx}.name")")
  fi
done

if [ "${#failures[@]}" -gt 0 ]; then
  printf 'runtimes: %d suite(s) failed: %s\n' "${#failures[@]}" "${failures[*]}" >&2
  exit 1
fi
