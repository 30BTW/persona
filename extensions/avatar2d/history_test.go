package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testHistoryKeep     = 50
	testHistoryMaxBytes = 8 << 20
)

func TestHistoryPersistenceSizeCapSymmetry(t *testing.T) {
	svc := &service{app: &app{ctx: t.Context(), data: t.TempDir()}}
	dir := filepath.Join(svc.app.data, "stats")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "calls.jsonl")
	newEntry := Doc{"call": "abcdef", "end": "ended", "duration_s": 1.0, "pack": "placeholder", "pad": strings.Repeat("y", 200)}
	newLine, err := json.Marshal(newEntry)
	if err != nil {
		t.Fatal(err)
	}
	newLen := len(newLine) + 1
	// The fixture is readable (<= testHistoryMaxBytes) but one record with a tiny
	// oldest entry replaced by the new entry pushes it over the cap.
	maxLine := (testHistoryMaxBytes - 3) / 49
	padLen := maxLine - 11
	largeLine, err := json.Marshal(Doc{"pad": strings.Repeat("x", padLen)})
	if err != nil {
		t.Fatal(err)
	}
	if len(largeLine)+1 != maxLine {
		t.Fatalf("large line = %d, want %d", len(largeLine)+1, maxLine)
	}
	var fixture strings.Builder
	fixture.WriteString("{}\n")
	for i := 0; i < 49; i++ {
		fixture.Write(largeLine)
		fixture.WriteByte('\n')
	}
	if fixture.Len() > testHistoryMaxBytes || fixture.Len()-3+newLen <= testHistoryMaxBytes {
		t.Fatalf("fixture %d + new line %d does not straddle the %d cap", fixture.Len(), newLen, testHistoryMaxBytes)
	}
	if err := os.WriteFile(path, []byte(fixture.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	svc.readHistory()
	if got := len(svc.history(testHistoryKeep)); got != testHistoryKeep {
		t.Fatalf("read history entries = %d, want %d", got, testHistoryKeep)
	}
	svc.record(newEntry)
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() > testHistoryMaxBytes {
		t.Fatalf("record wrote %d bytes, over the %d read cap", st.Size(), testHistoryMaxBytes)
	}
	fresh := &service{app: svc.app}
	fresh.readHistory()
	hist := fresh.history(testHistoryKeep)
	if len(hist) == 0 || len(hist) >= testHistoryKeep {
		t.Fatalf("fresh history entries = %d, want trimmed newest entries", len(hist))
	}
	if hist[0]["call"] != "abcdef" || hist[0]["pad"] != newEntry["pad"] {
		t.Fatalf("fresh read lost the newest call: %v", hist[0])
	}
}

func TestHistoryKeepsNewestCallsWithinLimit(t *testing.T) {
	svc := &service{app: &app{ctx: t.Context(), data: t.TempDir()}}
	svc.readHistory()
	for i := 0; i < testHistoryKeep+10; i++ {
		svc.record(Doc{"call": strings.Repeat("a", 8) + string(rune('a'+i%26)), "end": "ended", "n": i})
	}
	fresh := &service{app: svc.app}
	fresh.readHistory()
	hist := fresh.history(testHistoryKeep + 10)
	if len(hist) != testHistoryKeep {
		t.Fatalf("history entries = %d, want %d", len(hist), testHistoryKeep)
	}
	if hist[0]["n"] != float64(testHistoryKeep+9) || hist[testHistoryKeep-1]["n"] != float64(10) {
		t.Fatalf("history bounds = %v..%v", hist[testHistoryKeep-1]["n"], hist[0]["n"])
	}
}
