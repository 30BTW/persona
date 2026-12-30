#!/usr/bin/env bash
# Local opt-in formal verification lane for the Persona Input arbiter
# (spec/formal/inputarbiter, PR1 of the unified Computer Use / Skydive base).
#
# Gates:
#   1. real Go arbiter trace export (JSONL) + rapid property suite (-race);
#   2. fresh traces match the committed corpus byte-for-byte;
#   3. Python trace alignment against the TLA+ action names and the eight invariants;
#   4. TLC model check of InputArbiterU1 (normal.cfg, bounded constants);
#   5. mutation-probe matrix: every guard mutation is killed by an invariant.
#
# This lane is deliberately NOT wired into hosted CI. It needs Java (TLC 2.19
# runs on JDK 11+) and the SHA-256-pinned tla2tools.jar, fetched on first use
# through spec/formal/harness/common.sh, or supplied via TLA2TOOLS_JAR.
#
# Usage:
#   /bin/bash scripts/ci/verify_formal_inputarbiter.sh
#   /bin/bash scripts/ci/verify_formal_inputarbiter.sh --skip-mutants
#   TLA2TOOLS_JAR=/path/to/tla2tools.jar /bin/bash scripts/ci/verify_formal_inputarbiter.sh
#   SKIP_TLC=1 /bin/bash scripts/ci/verify_formal_inputarbiter.sh   # Go/trace gates only
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
HERE="$REPO_ROOT/spec/formal/inputarbiter"
HARNESS_DIR="$REPO_ROOT/spec/formal/harness"

SKIP_MUTANTS=0
SKIP_TLC="${SKIP_TLC:-0}"
while [ "$#" -gt 0 ]; do
  case "$1" in
    --skip-mutants) SKIP_MUTANTS=1 ;;
    --skip-tlc) SKIP_TLC=1 ;;
    -h|--help) sed -n '2,24p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) printf 'unknown argument: %s\n' "$1" >&2; exit 2 ;;
  esac
  shift
done

# shellcheck source=../../spec/formal/harness/common.sh
. "$HARNESS_DIR/common.sh"

say()  { printf '\n== %s ==\n' "$*"; }
ok()   { printf '  PASS %s\n' "$*"; }
bad()  { printf '  FAIL %s\n' "$*" >&2; FAILURES=$((FAILURES + 1)); }

FAILURES=0
START_EPOCH="$(date +%s)"
BUILD="$(mktemp -d "${TMPDIR:-/tmp}/persona-formal-inputarbiter.XXXXXX")"
FRESH_TRACES="$BUILD/traces-fresh"
MODULE_DIR="$BUILD/module"
mkdir -p "$FRESH_TRACES" "$MODULE_DIR"
harness_register_cleanup_path "$BUILD"
harness_register_tlc_dir "$MODULE_DIR"

cleanup() {
  harness_cleanup || true
  rm -rf "$BUILD" || true
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

say "InputArbiterU1 formal suite (local opt-in)"
printf '  repo: %s\n' "$REPO_ROOT"

if ! command -v go >/dev/null 2>&1; then
  printf 'FAIL: go not found\n' >&2
  exit 1
fi

###############################################################################
say "Gate 1: Go trace export and rapid property suite (-race)"
GO_LOG="$BUILD/go-test.log"
set +e
( cd "$REPO_ROOT/server" && \
  PERSONA_CONTROL_TRACE_DIR="$FRESH_TRACES" \
  go test -race -p 1 -gcflags=-c=1 -count=1 \
    ./internal/modules/computer-use/nodecua/ \
    -run '^(TestPersonaControlTraceExport|TestRapidArbiterInvariants)$' ) \
  >"$GO_LOG" 2>&1
GO_RC=$?
set -e
cat "$GO_LOG"
if [ "$GO_RC" -ne 0 ]; then
  bad "Go trace/property tests failed (rc=$GO_RC)"
else
  ok "Go trace export and rapid invariants passed"
fi

FRESH_COUNT="$(find "$FRESH_TRACES" -name '*.jsonl' | wc -l | tr -d ' ')"
if [ "$FRESH_COUNT" -lt 9 ]; then
  bad "expected at least 9 regenerated traces, found $FRESH_COUNT"
fi

###############################################################################
say "Gate 2: fresh traces match the committed corpus byte-for-byte"
if diff -ru "$HERE/traces" "$FRESH_TRACES" >"$BUILD/trace-diff.log" 2>&1; then
  ok "$FRESH_COUNT traces match spec/formal/inputarbiter/traces"
else
  bad "committed trace corpus differs from fresh Go output"
  cat "$BUILD/trace-diff.log" >&2 || true
fi

###############################################################################
say "Gate 3: trace alignment and eight-invariant checker"
set +e
python3 -I -B "$HERE/tools/trace_check.py" \
  --spec "$HERE/InputArbiterU1.tla" \
  --trace-dir "$HERE/traces" \
  --json "$BUILD/trace-report-committed.json"
TC1=$?
python3 -I -B "$HERE/tools/trace_check.py" \
  --spec "$HERE/InputArbiterU1.tla" \
  --trace-dir "$FRESH_TRACES" \
  --json "$BUILD/trace-report-fresh.json"
TC2=$?
set -e
if [ "$TC1" -ne 0 ] || [ "$TC2" -ne 0 ]; then
  bad "trace alignment/invariant check failed (committed=$TC1 fresh=$TC2)"
else
  ok "committed and fresh traces align with the TLA+ actions and invariants"
fi

###############################################################################
say "Gate 4: TLC base model"
if [ "$SKIP_TLC" = "1" ]; then
  printf '  SKIP TLC (SKIP_TLC=1)\n'
else
  if ! command -v java >/dev/null 2>&1; then
    bad "java not found; install JDK 11+ or set SKIP_TLC=1"
  else
    java -version 2>&1 | sed 's/^/  /'
    if ! ensure_tla2tools "$BUILD/tla2tools.jar" >/dev/null; then
      bad "cannot resolve pinned tla2tools.jar (set TLA2TOOLS_JAR)"
    else
      JAR="$HARNESS_TLA2TOOLS_JAR"
      cp "$HERE/InputArbiterU1.tla" "$MODULE_DIR/"
      cp "$HERE/cfg/normal.cfg" "$MODULE_DIR/"
      set +e
      ( cd "$MODULE_DIR" && \
        java -XX:+UseParallelGC -XX:TieredStopAtLevel=1 -jar "$JAR" \
          -config normal.cfg InputArbiterU1.tla ) >"$BUILD/tlc.log" 2>&1
      TLC_RC=$?
      set -e
      grep -E "states generated|distinct states|depth of the complete" "$BUILD/tlc.log" | sed 's/^/  /'
      if [ "$TLC_RC" -ne 0 ]; then
        bad "TLC model check failed (rc=$TLC_RC); see $BUILD/tlc.log"
        tail -30 "$BUILD/tlc.log" >&2 || true
      else
        ok "TLC checked InputArbiterU1 with no invariant violation"
      fi

      ###########################################################################
      say "Gate 5: mutation-probe matrix"
      if [ "$SKIP_MUTANTS" = "1" ]; then
        printf '  SKIP mutants (--skip-mutants)\n'
      else
        set +e
        python3 -I -B "$HERE/tools/mutants.py" \
          --spec-dir "$HERE" --jar "$JAR" \
          --json "$BUILD/mutants.json"
        MUT_RC=$?
        set -e
        if [ "$MUT_RC" -ne 0 ]; then
          bad "mutation matrix had a surviving probe (rc=$MUT_RC)"
        else
          ok "all mutation probes were killed"
        fi
      fi
    fi
  fi
fi

###############################################################################
say "Summary"
printf '  total %ss\n' "$(( $(date +%s) - START_EPOCH ))"
if [ "$FAILURES" -gt 0 ]; then
  printf '\nSUITE FAILED (%d gate(s))\n' "$FAILURES" >&2
  exit 1
fi
printf '\nALL GATES GREEN\n'
