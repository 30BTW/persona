package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Synthetic English fixtures for kb.recent's optional by_observed mode.
func seedObservedDoc(t *testing.T, e *kb.Engine, id string, at, seen time.Time) {
	t.Helper()
	it := &kb.Item{
		Kind:    kb.KindDoc,
		ID:      id,
		Title:   "Synthetic doc " + id,
		Content: "Synthetic body stored for " + id,
		At:      at,
		Seen:    seen,
	}
	if err := e.Store.PutItem(it); err != nil {
		t.Fatalf("put %s: %v", id, err)
	}
}

func recentIDs(t *testing.T, out any) []string {
	t.Helper()
	res, ok := out.(assistantwire.KBRecentResult)
	if !ok {
		t.Fatalf("result type %T", out)
	}
	ids := make([]string, 0, len(res.Items))
	for _, en := range res.Items {
		ids = append(ids, en.Kind+"/"+en.ID)
	}
	return ids
}

func callRecent(t *testing.T, s *Component, raw string) (assistantwire.KBRecentResult, error) {
	t.Helper()
	out, ok, err := s.Request(context.Background(), assistantwire.MethodKBRecent, json.RawMessage(raw))
	if err != nil {
		return assistantwire.KBRecentResult{}, err
	}
	if !ok {
		t.Fatal("kb.recent was not handled")
	}
	return out.(assistantwire.KBRecentResult), nil
}

func TestKBRPCRecentByObservedFiltersSortsAndPaginates(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	since := now.Add(-24 * time.Hour)
	oldSource := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	// Written at the source weeks ago but first stored inside the window.
	seedObservedDoc(t, e, "late-stored-10", oldSource, now.Add(-2*time.Hour))
	seedObservedDoc(t, e, "late-stored-09", oldSource, now.Add(-3*time.Hour))
	// Inclusive lower boundary: Seen exactly at since.
	seedObservedDoc(t, e, "boundary-in", oldSource, since)
	// Exclusive upper boundary: observed exactly at until.
	seedObservedDoc(t, e, "boundary-out", oldSource, now.Add(-1*time.Hour))
	// Old in both source and observed time.
	seedObservedDoc(t, e, "old-everywhere", oldSource, oldSource)

	sinceJSON := since.Format(time.RFC3339)

	// Default mode stays source-time based: every doc has an old At.
	def, err := callRecent(t, s, `{"since":"`+sinceJSON+`","kinds":["docs"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(def.Items) != 0 || def.Total != 0 {
		t.Fatalf("default recent must keep source-time behavior, got %v total=%d", recentIDs(t, def), def.Total)
	}

	// by_observed keeps the stored-time pickups, newest observed first.
	obs, err := callRecent(t, s, `{"since":"`+sinceJSON+`","kinds":["docs"],"by_observed":true}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"docs/boundary-out", "docs/late-stored-10", "docs/late-stored-09", "docs/boundary-in"}
	if got := recentIDs(t, obs); strings.Join(got, ",") != strings.Join(want, ",") || obs.Total != 4 {
		t.Fatalf("observed ids = %v total=%d, want %v", got, obs.Total, want)
	}
	if obs.NextOffset != nil {
		t.Fatalf("no paging expected, next=%v", *obs.NextOffset)
	}

	// The upper bound is exclusive on observed time: the entry at exactly until
	// drops out and the rest keep observed order.
	untilJSON := now.Add(-1 * time.Hour).Format(time.RFC3339)
	bounded, err := callRecent(t, s, `{"since":"`+sinceJSON+`","until":"`+untilJSON+`","kinds":["docs"],"by_observed":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := recentIDs(t, bounded); strings.Join(got, ",") != "docs/late-stored-10,docs/late-stored-09,docs/boundary-in" {
		t.Fatalf("observed until boundary ids = %v", got)
	}

	// Paging follows the observed ordering.
	p1, err := callRecent(t, s, `{"since":"`+sinceJSON+`","kinds":["docs"],"by_observed":true,"limit":2,"offset":0}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := recentIDs(t, p1); strings.Join(got, ",") != "docs/boundary-out,docs/late-stored-10" {
		t.Fatalf("page 1 = %v", got)
	}
	if p1.Total != 4 || p1.NextOffset == nil || *p1.NextOffset != 2 {
		t.Fatalf("page 1 total/next = %d/%v", p1.Total, p1.NextOffset)
	}
	p2, err := callRecent(t, s, `{"since":"`+sinceJSON+`","kinds":["docs"],"by_observed":true,"limit":2,"offset":2}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := recentIDs(t, p2); strings.Join(got, ",") != "docs/late-stored-09,docs/boundary-in" {
		t.Fatalf("page 2 = %v", got)
	}
	if p2.NextOffset != nil {
		t.Fatalf("last page must not offer another offset: %v", *p2.NextOffset)
	}
}

// An explicit false keeps the old source-time behavior; an unknown field is
// still rejected by strict decoding.
func TestKBRPCRecentByObservedFalseAndStrictDecoding(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	oldSource := now.Add(-30 * 24 * time.Hour)
	seedObservedDoc(t, e, "late", oldSource, now.Add(-time.Hour))
	since := now.Add(-24 * time.Hour).Format(time.RFC3339)

	explicitFalse, err := callRecent(t, s, `{"since":"`+since+`","kinds":["docs"],"by_observed":false}`)
	if err != nil {
		t.Fatal(err)
	}
	if explicitFalse.Total != 0 {
		t.Fatalf("by_observed:false must preserve source-time behavior, got %d", explicitFalse.Total)
	}

	_, err = callRecent(t, s, `{"since":"`+since+`","kinds":["docs"],"by_observd":true}`)
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != bus.CodeInvalidParams {
		t.Fatalf("unknown field must be invalid_params, got %v", err)
	}
}

// Conflicting explicit modes are rejected instead of silently choosing one.
func TestKBRPCRecentConflictingModesInvalidParams(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	since := time.Now().Add(-time.Hour).Format(time.RFC3339)
	_, err := callRecent(t, s, `{"since":"`+since+`","by_observed":true,"by_modified":true}`)
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != bus.CodeInvalidParams {
		t.Fatalf("both modes = %v, want invalid_params", err)
	}
	if err != nil && !strings.Contains(err.Error(), "by_observed") {
		t.Fatalf("error should name the conflict: %v", err)
	}
}

// Entry kinds without a first-seen timestamp fall back to their update time.
// Chats carry no Seen, so observed mode behaves like the source feed for them.
func TestKBRPCRecentByObservedFallsBackWithoutFirstSeen(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	if err := e.Store.PutChat(&kb.Chat{ID: "synthetic-chat", Name: "Synthetic Chat", LastAt: now.Add(-30 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	since := now.Add(-24 * time.Hour).Format(time.RFC3339)
	obs, err := callRecent(t, s, `{"since":"`+since+`","kinds":["chats"],"by_observed":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := recentIDs(t, obs); strings.Join(got, ",") != "chats/synthetic-chat" {
		t.Fatalf("chat fallback ids = %v", got)
	}

	def, err := callRecent(t, s, `{"since":"`+since+`","kinds":["chats"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := recentIDs(t, def); strings.Join(got, ",") != "chats/synthetic-chat" {
		t.Fatalf("default chat ids = %v", got)
	}
}

// The recent-read cache key separates the observed mode from the source-time
// and modified modes so a cached page can never be served for another mode.
func TestKBRecentParamsKeyIncludesObservedMode(t *testing.T) {
	since := "2026-12-19T12:00:00Z"
	base := assistantwire.KBRecentParams{Since: since, Kinds: []string{"docs"}, Limit: 50}
	sourceKey := kbRecentParamsKey(base)
	observed := base
	observed.ByObserved = true
	observedKey := kbRecentParamsKey(observed)
	modified := base
	modified.ByModified = true
	modifiedKey := kbRecentParamsKey(modified)

	if sourceKey == observedKey || sourceKey == modifiedKey || observedKey == modifiedKey {
		t.Fatalf("keys must differ: source=%q observed=%q modified=%q", sourceKey, observedKey, modifiedKey)
	}
	if !strings.Contains(observedKey, "o=true") {
		t.Fatalf("observed key missing flag: %q", observedKey)
	}
	if !strings.Contains(sourceKey, "o=false") {
		t.Fatalf("source key missing explicit false flag: %q", sourceKey)
	}
}

// Date-only recordings carry a civil RecordingDate and no Seen timestamp. Under
// by_observed they keep the civil-date day-range fallback in the store's zone.
func TestKBRPCRecentByObservedDateOnlyRecordingFallback(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	zone, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Store.Rezone(zone); err != nil {
		t.Fatal(err)
	}
	const recID = "66666666-6666-4666-8666-666666666666"
	dayAt := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	w := kb.RecordingWrite{
		ID:        recID,
		StartedAt: dayAt,
		Minutes:   &recordingwire.RecordingWriteMinutes{Markdown: "# Synthetic civil-date minutes"},
	}
	if _, err := e.PutExtensionRecording(w, "synthetic-ext", dayAt.Add(36*time.Hour)); err != nil {
		t.Fatalf("seed date-only recording: %v", err)
	}

	dayStart, dayEnd, ok := recordingwire.DayStart("2026-12-18", zone)
	if !ok {
		t.Fatal("DayStart failed")
	}

	fullDay, err := callRecent(t, s, `{"since":"`+dayStart.Format(time.RFC3339)+`","until":"`+dayEnd.Format(time.RFC3339)+`","kinds":["recordings"],"by_observed":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := recentIDs(t, fullDay); strings.Join(got, ",") != "recordings/"+recID {
		t.Fatalf("full local day observed recordings = %v, want [recordings/%s]", got, recID)
	}

	partialDay, err := callRecent(t, s, `{"since":"`+dayStart.Add(6*time.Hour).Format(time.RFC3339)+`","until":"`+dayEnd.Format(time.RFC3339)+`","kinds":["recordings"],"by_observed":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(partialDay.Items) != 0 {
		t.Fatalf("partial local day must exclude date-only recording, got %v", recentIDs(t, partialDay))
	}
}

// Context cancellation during startup step 6 (legacy item metadata reconciliation)
// preserves startupStep and leaves kb.passed false so a subsequent archive round
// resumes the step and writes the completion marker.
func TestKBStartupMetadataPassCancellationRetainsStepForRetry(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	docsDir := filepath.Join(e.Store.Dir, kb.KindDoc)
	if err := os.MkdirAll(docsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"alpha", "beta"} {
		raw, err := json.Marshal(map[string]any{
			"kind":    kb.KindDoc,
			"id":      id,
			"title":   "Synthetic " + id,
			"content": "Synthetic body for " + id,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(docsDir, id+".json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var canceled atomic.Bool
	var metadataWrites atomic.Int64
	prevChanged := e.Changed
	e.Changed = func(ch kb.Change) {
		if prevChanged != nil {
			prevChanged(ch)
		}
		if ch.Kind == kb.KindDoc && ch.What == "metadata" {
			metadataWrites.Add(1)
			if canceled.CompareAndSwap(false, true) {
				cancel()
			}
		}
	}
	e.ObserveChanges()

	// Step 6 is the legacy metadata reconciliation pass; the loop stops at 7.
	s.kb.startupStep = 6
	s.kb.passed = false
	s.kbStartupPasses(ctx, e)

	if !canceled.Load() {
		t.Fatal("expected mid-pass cancellation after first legacy item write")
	}
	if got := metadataWrites.Load(); got != 1 {
		t.Fatalf("metadata writes before cancellation = %d, want exactly 1", got)
	}
	if s.kb.passed {
		t.Fatal("kb.passed must stay false when step 6 is interrupted by context cancellation")
	}
	if s.kb.startupStep != 6 {
		t.Fatalf("startupStep = %d, want 6 preserved for retry", s.kb.startupStep)
	}
	markerPath := filepath.Join(e.Store.Dir, ".item-metadata-reconciled")
	if _, err := os.Stat(markerPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("completion marker must stay absent after cancellation: %v", err)
	}
	// Exactly the first entry was repaired; the sibling still awaits its metadata pass. Read the raw JSON because
	// ItemStrict normalizes a missing body_state to BodyComplete when content is present.
	rawAlpha, err := os.ReadFile(filepath.Join(docsDir, "alpha.json"))
	if err != nil {
		t.Fatalf("read alpha after cancellation: %v", err)
	}
	var alphaFields map[string]any
	if err := json.Unmarshal(rawAlpha, &alphaFields); err != nil {
		t.Fatal(err)
	}
	if alphaFields["body_state"] != kbwire.BodyComplete {
		t.Fatalf("alpha body_state = %v, want %q after its write", alphaFields["body_state"], kbwire.BodyComplete)
	}
	rawBeta, err := os.ReadFile(filepath.Join(docsDir, "beta.json"))
	if err != nil {
		t.Fatalf("read beta after cancellation: %v", err)
	}
	var betaFields map[string]any
	if err := json.Unmarshal(rawBeta, &betaFields); err != nil {
		t.Fatal(err)
	}
	if _, repaired := betaFields["body_state"]; repaired {
		t.Fatalf("beta must still be pending after cancellation, got body_state=%v", betaFields["body_state"])
	}

	// Next round with a fresh context resumes step 6, finishes it and marks startup passed at 7.
	s.kbStartupPasses(context.Background(), e)
	if !s.kb.passed || s.kb.startupStep != 7 {
		t.Fatalf("retry state passed=%v startupStep=%d, want true / 7", s.kb.passed, s.kb.startupStep)
	}
	if _, err := os.Stat(markerPath); err != nil {
		t.Fatalf("completion marker missing after retry: %v", err)
	}
	for _, id := range []string{"alpha", "beta"} {
		it, ok, err := e.Store.ItemStrict(kb.KindDoc, id)
		if err != nil || !ok || it.BodyState != kbwire.BodyComplete {
			t.Fatalf("doc %s after retry = %+v ok=%v err=%v", id, it, ok, err)
		}
	}
}
