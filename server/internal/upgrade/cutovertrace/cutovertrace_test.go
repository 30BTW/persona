package cutovertrace_test

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/upgrade/cutovertrace"
)

func TestOpenDisabledByDefault(t *testing.T) {
	t.Setenv(cutovertrace.EnvOut, "")
	r := cutovertrace.Open("anything")
	if r.Enabled() {
		t.Fatal("recorder must be disabled when PERSONA_UPGRADE_TRACE_OUT is empty")
	}
	r.Checkpoint(nil, cutovertrace.State{Phase: "prepared"})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRecordsNormalizedCheckpointsOnly(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(cutovertrace.EnvOut, dir)
	r := cutovertrace.Open("claim/rollback scenario")
	defer r.Close()
	guard := true
	r.Checkpoint([]string{"Reserve", "Prepare"}, cutovertrace.State{
		Site: "Hub", Phase: "prepared", Marker: "reserved", Image: "old", Run: "up",
		GuardPrev: &guard, Receipt: "none",
	})
	r.Checkpoint([]string{"Claim"}, cutovertrace.State{
		Site: "Hub", Phase: "rolling_back", Marker: "reserved", Image: "old", Run: "up",
	})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "claim_rollback_scenario.jsonl")
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		line := sc.Text()
		if strings.Contains(line, dir) || strings.Contains(line, "/home/") {
			t.Fatalf("trace leaked a raw path: %s", line)
		}
		var cp cutovertrace.Checkpoint
		if err := json.Unmarshal([]byte(line), &cp); err != nil {
			t.Fatalf("line %d not JSON: %v", n+1, err)
		}
		if cp.Scenario != "claim_rollback_scenario" || cp.Seq != n {
			t.Fatalf("bad checkpoint identity: %+v", cp)
		}
		n++
	}
	if n != 2 {
		t.Fatalf("checkpoints = %d, want 2", n)
	}
}

func TestSingleFileMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.jsonl")
	t.Setenv(cutovertrace.EnvOut, path)
	r := cutovertrace.Open("a")
	r.Checkpoint([]string{"Init"}, cutovertrace.State{Site: "Solo"})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"scenario":"a"`) {
		t.Fatalf("single-file trace missing scenario: %s", b)
	}
}
