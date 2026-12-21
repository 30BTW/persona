package summarywriter_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	sw "github.com/nwverse/persona/server/extensions/recording/summarywriter"
)

type hookModel struct {
	fn func(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error)
}

func (m hookModel) CompleteJSON(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
	return m.fn(ctx, purpose, system, user, maxTokens)
}

func updateMetaInStore(t *testing.T, ctx context.Context, st *fakeStore, id string, mutate func(map[string]any)) {
	t.Helper()
	did := kbdoc.DomainID(id)
	snap, err := st.ReadSnapshot(ctx, did)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	meta := st.meta(did)
	mutate(meta)
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Commit(ctx, kbdoc.Commit{
		DomainID:     did,
		BaseRevision: snap.Revision,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: append(raw, '\n')}},
	}); err != nil {
		t.Fatalf("update meta: %v", err)
	}
}

func TestTitleRecordingsDoesNotClobberConcurrentlySettledTitle(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	const id = "00000000-0000-4000-8000-000000000031"
	seedMeeting(t, st, id, func(m map[string]any) {
		m["title"] = ""
		m["chars"] = 500
		m["complete"] = false
		m["ended_at"] = "0001-01-01T00:00:00Z"
	})

	model := hookModel{fn: func(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
		// Simulate WriteMinutes settling the title while the live-title LLM call is in flight.
		updateMetaInStore(t, ctx, st, id, func(m map[string]any) {
			m["ai_title"] = "Minutes settled title"
			m["ai_title_from"] = "minutes"
			m["name"] = "Minutes settled title"
		})
		return []byte(`{"title":"Stale live title","keep":false}`), nil
	}}

	svc := sw.New(st, model, sw.WithClock(func() time.Time { return fixedNow }))
	if _, err := svc.TitleRecordings(ctx, 5); err != nil {
		t.Fatalf("TitleRecordings: %v", err)
	}
	meta := st.meta(kbdoc.DomainID(id))
	if meta["ai_title"] != "Minutes settled title" {
		t.Fatalf("ai_title = %q, want %q", meta["ai_title"], "Minutes settled title")
	}
	if meta["ai_title_from"] != "minutes" {
		t.Fatalf("ai_title_from = %q, want %q", meta["ai_title_from"], "minutes")
	}
	if meta["name"] != "Minutes settled title" {
		t.Fatalf("name = %q, want %q", meta["name"], "Minutes settled title")
	}
}

func TestTitleRecordingsSkipsConcurrentlyTrimmedRecording(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	const id = "00000000-0000-4000-8000-000000000032"
	seedMeeting(t, st, id, func(m map[string]any) {
		m["title"] = ""
		m["chars"] = 500
		m["complete"] = false
		m["ended_at"] = "0001-01-01T00:00:00Z"
	})

	model := hookModel{fn: func(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
		// Simulate transcript expiration trimming the recording while the LLM call is in flight.
		updateMetaInStore(t, ctx, st, id, func(m map[string]any) {
			m["trimmed_at"] = fixedNow.Format(time.RFC3339Nano)
		})
		return []byte(`{"title":"Late title","keep":false}`), nil
	}}

	svc := sw.New(st, model, sw.WithClock(func() time.Time { return fixedNow }))
	if _, err := svc.TitleRecordings(ctx, 5); err != nil {
		t.Fatalf("TitleRecordings: %v", err)
	}
	meta := st.meta(kbdoc.DomainID(id))
	if meta["ai_title"] != nil && meta["ai_title"] != "" {
		t.Fatalf("trimmed recording received ai_title = %q, want empty", meta["ai_title"])
	}
	if got, _ := meta["live_titles"].(float64); got != 0 {
		t.Fatalf("trimmed recording live_titles = %v, want 0", meta["live_titles"])
	}
}

func TestTitleRecordingsDoesNotThrottleOnModelOutage(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	const id = "00000000-0000-4000-8000-000000000033"
	seedMeeting(t, st, id, func(m map[string]any) {
		m["title"] = ""
		m["chars"] = 500
		m["complete"] = false
		m["ended_at"] = "0001-01-01T00:00:00Z"
	})

	model.setError(sw.PurposeMeetingTitle, sw.ErrModelPaused)
	svc := newTestService(t, st, model, nil)
	n, err := svc.TitleRecordings(ctx, 5)
	if err != nil {
		t.Fatalf("TitleRecordings on model outage: %v", err)
	}
	if n != 0 {
		t.Fatalf("TitleRecordings calls on outage = %d, want 0", n)
	}
	meta := st.meta(kbdoc.DomainID(id))
	if got, _ := meta["live_titles"].(float64); got != 0 {
		t.Fatalf("live_titles after model outage = %v, want 0", meta["live_titles"])
	}

	// Once the model recovers, the very next round (at the same clock time) must title immediately.
	model.setResponse(sw.PurposeMeetingTitle, `{"title":"Recovered title","keep":false}`)
	n, err = svc.TitleRecordings(ctx, 5)
	if err != nil {
		t.Fatalf("TitleRecordings after recovery: %v", err)
	}
	if n != 1 {
		t.Fatalf("TitleRecordings calls after recovery = %d, want 1", n)
	}
	meta = st.meta(kbdoc.DomainID(id))
	if meta["ai_title"] != "Recovered title" || meta["ai_title_from"] != "live" {
		t.Fatalf("title not written after recovery: %+v", meta)
	}
}
