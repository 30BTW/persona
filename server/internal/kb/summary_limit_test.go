package kb

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

//persona:layer testkit

func TestSummaryMDSizeLimitAcceptsAtLimit(t *testing.T) {
	e := editEngine(t)
	if err := e.Store.PutProject(&Project{Slug: "project", Name: "Project", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	// saveSummary trims and appends one newline, so the final file is exactly the limit.
	text := strings.Repeat("a", SummaryMaxBytes-1)
	editApply(t, e, KindProject, "project", Update{Summary: text})

	raw, err := os.ReadFile(filepath.Join(e.Store.Dir, KindProject, "project", "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != SummaryMaxBytes {
		t.Fatalf("summary bytes = %d, want %d", len(raw), SummaryMaxBytes)
	}
}

func TestSummaryMDSizeLimitRejectsOversizedManualWrite(t *testing.T) {
	e := editEngine(t)
	if err := e.Store.PutProject(&Project{Slug: "project", Name: "Project", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	editApply(t, e, KindProject, "project", Update{Summary: "kept current state"})
	old, err := os.ReadFile(filepath.Join(e.Store.Dir, KindProject, "project", "summary.md"))
	if err != nil {
		t.Fatal(err)
	}

	text := strings.Repeat("界", SummaryMaxBytes/3) + strings.Repeat("a", SummaryMaxBytes)
	_, err = e.Apply(KindProject, "project", Update{Summary: text})
	if err == nil {
		t.Fatal("oversized summary.md write was accepted")
	}
	for _, want := range []string{"14336", "14 KB", "log.md", "subdocument"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q missing %q", err.Error(), want)
		}
	}

	got, err := os.ReadFile(filepath.Join(e.Store.Dir, KindProject, "project", "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(old) {
		t.Fatalf("rejected write replaced the previous summary:\nold=%q\nnew=%q", old, got)
	}
}

func TestSummaryMDSizeLimitDoesNotBoundOtherFiles(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(&Project{Slug: "project", Name: "Project", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	logPath := st.path(KindProject, "project", "log.md")
	if err := writeFile(logPath, []byte(strings.Repeat("b", SummaryMaxBytes*2))); err != nil {
		t.Fatalf("log.md must not be size-bounded: %v", err)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != SummaryMaxBytes*2 {
		t.Fatalf("log.md bytes = %d, want %d", len(raw), SummaryMaxBytes*2)
	}
}

func TestSummaryMDAutoWriteIsClippedInsteadOfFailing(t *testing.T) {
	e := editEngine(t)
	if err := e.Store.PutProject(&Project{Slug: "project", Name: "Project", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	// PutSummary is the background/agent path (manual=false); it must land a bounded file, not fail and retry.
	if err := e.Store.PutSummary(KindProject, "project", strings.Repeat("x", SummaryMaxBytes+5000)); err != nil {
		t.Fatalf("automatic summary write should be clipped, got %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(e.Store.Dir, KindProject, "project", "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > SummaryMaxBytes {
		t.Fatalf("automatic summary bytes = %d, over %d", len(raw), SummaryMaxBytes)
	}
}
