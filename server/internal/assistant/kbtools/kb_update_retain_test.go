package kbtools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestKBUpdatePublishesCurrentProjectSummaryRevision(t *testing.T) {
	h := newHost(t)
	h.e.Store.RecordSourceEvents = func() bool { return true }
	tool := New(h)
	ctx := kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true})
	const first = `{"kind":"projects","id":"transport","summary":"Desk testing is underway.","op_id":"transport-desk-test"}`
	const second = `{"kind":"projects","id":"transport","summary":"Field testing has started."}`
	journal := filepath.Join(h.e.Store.Dir, ".source-event-receipts")
	if err := os.WriteFile(journal, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Tool(ctx, "kb_update", []byte(first)); err == nil || !strings.Contains(err.Error(), "durable memory event failed") {
		t.Fatalf("missing failure for an unavailable receipt store: %v", err)
	}
	if got := h.e.Store.Summary(kb.KindProject, "transport"); got != "Desk testing is underway.\n" {
		t.Fatalf("first summary did not commit: %q", got)
	}
	if err := os.Remove(journal); err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{first, first, second, second, first} {
		if _, err := tool.Tool(ctx, "kb_update", []byte(args)); err != nil {
			t.Fatal(err)
		}
	}
	events, err := h.e.Store.SourceEventReceipts(0, 8)
	if err != nil || len(events) != 2 {
		t.Fatalf("expected two revisions after retries, got %d: %v", len(events), err)
	}
	previous, latest := events[0].SourceRefs[0], events[1].SourceRefs[0]
	if latest.Kind != kbwire.SourceSummary || latest.SourceID != "project:transport" || latest.SourceID != previous.SourceID ||
		latest.SourceEpoch != previous.SourceEpoch || latest.SourceRevision == previous.SourceRevision {
		t.Fatalf("unexpected project revision: %+v, previous %+v", latest, previous)
	}
	if _, state, err := h.e.Store.ReadSummaryRef(previous); err != nil || state != kbwire.SourceSuperseded {
		t.Fatalf("old summary is still available: %s, %v", state, err)
	}
	material, state, err := h.e.Store.ReadSummaryRef(latest)
	if err != nil || state != kbwire.SourceAvailable || material.Content != "Field testing has started.\n" {
		t.Fatalf("latest project summary missing: %q, %s, %v", material.Content, state, err)
	}
}

func TestKBUpdatePrivateArchiveOnlyPublishesFromMainSpace(t *testing.T) {
	for _, tt := range []struct {
		name    string
		caller  kbrel.Caller
		outward bool
	}{
		{name: "other space", caller: kbrel.Caller{Known: true, Space: "studio"}},
		{name: "unknown", caller: kbrel.Caller{}},
		{name: "guest", caller: kbrel.Caller{Known: true, Guest: true}},
		{name: "write restricted", caller: kbrel.Caller{Known: true, NoKBWrite: true}},
		{name: "outward", caller: kbrel.Caller{Known: true}, outward: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHost(t)
			h.e.Store.RecordSourceEvents = func() bool { return true }
			h.outward = tt.outward
			ctx := kbrel.WithCaller(t.Context(), tt.caller)
			if _, err := New(h).Tool(ctx, "kb_update", []byte(`{"kind":"projects","id":"transport","summary":"A local summary."}`)); err != nil {
				t.Fatal(err)
			}
			if _, head, err := h.e.Store.SourceEventHead(); err != nil || head != 0 {
				t.Fatalf("caller published a main-space receipt: position %d, %v", head, err)
			}
		})
	}
}

func TestKBUpdateRetainUsesPersistedSensitivity(t *testing.T) {
	h := newHost(t)
	h.e.Store.RecordSourceEvents = func() bool { return true }
	ctx := WithWriteInspect(t.Context(), func(string) ([]string, error) { return []string{"health"}, nil })
	if _, err := New(h).Tool(ctx, "kb_update", []byte(`{"kind":"projects","id":"classified","summary":"A classified summary."}`)); err != nil {
		t.Fatal(err)
	}
	events, err := h.e.Store.SourceEventReceipts(0, 4)
	if err != nil || len(events) != 1 {
		t.Fatalf("expected one reference-only receipt, got %d: %v", len(events), err)
	}
	material, status, err := h.e.Store.ReadSummaryRef(events[0].SourceRefs[0])
	if err != nil || status != kbwire.SourceAvailable || len(material.Categories) != 1 || material.Categories[0] != "health" {
		t.Fatalf("summary lost its sensitivity classification: %+v, %s, %v", material.Categories, status, err)
	}
}

func TestPartitionedEditWithdrawsProjectRecall(t *testing.T) {
	h := newHost(t)
	h.e.Store.RecordSourceEvents = func() bool { return true }
	ctx := kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true, Space: "other"})
	if _, err := New(h).Tool(ctx, "kb_update", []byte(`{"kind":"projects","id":"orchard","summary":"Local notes."}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok := (workerScope{project: "orchard"}).source(h.e, "project:orchard"); ok || workerProject(h.e, "orchard") {
		t.Error("partitioned project still eligible for worker recall")
	}
	if searchEntityVisible(h.e, kb.KindProject, "orchard") {
		t.Error("partitioned project still eligible for semantic recall")
	}
}

func TestKBUpdateNoWriterLeavesJournalOff(t *testing.T) {
	h := newHost(t)
	ctx := kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true})
	if _, err := New(h).Tool(ctx, "kb_update", []byte(`{"kind":"projects","id":"orchard","summary":"Local notes.","log":"Local decision."}`)); err != nil {
		t.Fatal(err)
	}
	if _, head, err := h.e.Store.SourceEventHead(); err != nil || head != 0 {
		t.Fatal(head, err)
	}
}
