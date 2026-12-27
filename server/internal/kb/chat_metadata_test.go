package kb

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestChatCompressionPreservesOwnerAndConcurrentArchive(t *testing.T) {
	s, e := replayStore(t)
	at := time.Now().Add(-time.Hour).Truncate(time.Minute)
	ingestMessages(t, e, "example", "thread", 1, editChatMessage(0, at))
	started, resume := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	e.Model = editModel{run: func(_ string, out any) error {
		close(started)
		select {
		case <-resume:
		case <-ctx.Done():
			return ctx.Err()
		}
		return json.Unmarshal([]byte(`{"summary":"Generated summary","one_line":"Generated description","tags":["generated"],"importance":"P3","relevance":10}`), out)
	}}
	chat := mustChat(t, e, editChatID)
	done := make(chan error, 1)
	go func() { done <- e.Compress(ctx, chat) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("compression did not start")
	}
	pinned := "Confirmed owner fact"
	editApply(t, e, KindChat, editChatID, Update{Name: "Owner name", Pinned: &pinned, Summary: "Owner summary", Tags: []string{"owner"}})
	late := editChatMessage(1, at) // another ID in the same minute
	sc := SourceChat{ID: "thread", Name: "Source name", State: "closed", SourceURL: "https://example.com/thread"}
	if n, err := e.Ingest(ctx, named("example"), sc, []SourceMessage{late}); err != nil || n != 1 {
		t.Fatalf("concurrent ingest: %d line(s), %v", n, err)
	}
	close(resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	chat = mustChat(t, e, editChatID)
	if chat.Name != "Owner name" || chat.Pinned != pinned || !slices.Equal(chat.Tags, []string{"owner"}) ||
		chat.SummaryOrigin != OriginHuman || strings.TrimSpace(s.Summary(KindChat, chat.ID)) != "Owner summary" {
		t.Fatalf("owner fields lost: %+v", chat)
	}
	assertArchiveCounts(t, s, chat.ID, 2, 2)
	if chat.State != "closed" || chat.SourceURL != sc.SourceURL || !chat.LastAt.Equal(late.At) ||
		!chat.CoveredUntil.IsZero() || chat.CompressRaced != 2 || chat.OneLine != "Generated description" {
		t.Fatalf("archive and compression results did not merge: %+v", chat)
	}
}

func TestChatCombinedMetadataRoundTripsThroughArchiveAndCompression(t *testing.T) {
	s, e := replayStore(t)
	path := s.Path(KindChat, editChatID, "meta.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const old = `{"id":"example-thread","source":"example","source_id":"thread","connector":"example","kind":"group","name":"Example",
		"cursor":"old cursor","oldest":"old position","backfill_done":true,"messages":0,"pending":0,"one_line":"Old description",
		"pinned":"Owner fact","tags":[],"locked_fields":["tags","summary"],"summary_origin":"human","future_field":{"value":4}}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Path(KindChat, editChatID, "summary.md"), []byte("Kept owner summary\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertMetadata := func(raw []byte, description string, pending int) {
		t.Helper()
		// An older reader sees the same combined file and its normal fields.
		var c Chat
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		if c.Connector != "example" || c.Cursor != "old cursor" || c.Oldest != "old position" || !c.BackfillDone ||
			c.OneLine != description || c.Pinned != "Owner fact" || c.SummaryOrigin != OriginHuman || c.Tags == nil || len(c.Tags) != 0 ||
			!taggingFieldLocked(&c.Tagging, "summary") || c.Pending != pending || !strings.Contains(string(raw), `"future_field"`) {
			t.Fatalf("combined metadata lost a field: %s", raw)
		}
	}
	readCombined := func(description string, pending int) {
		t.Helper()
		c, ok, err := s.ChatStrict(editChatID)
		if err != nil || !ok || c.OneLine != description || c.Cursor != "old cursor" || c.Pinned != "Owner fact" {
			t.Fatalf("compatibility read: %+v, %v, %v", c, ok, err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		assertMetadata(raw, description, pending)
	}
	readCombined("Old description", 0)
	ingestMessages(t, e, "example", "thread", 1, editChatMessage(0, time.Now().Add(-time.Hour)))
	readCombined("Old description", 1)
	e.Model = editModel{run: func(_ string, out any) error {
		return json.Unmarshal([]byte(`{"summary":"Generated summary","one_line":"New description","tags":["generated"]}`), out)
	}}
	if err := e.Compress(t.Context(), mustChat(t, e, editChatID)); err != nil {
		t.Fatal(err)
	}
	readCombined("New description", 0)
	if got := s.Summary(KindChat, editChatID); got != "Kept owner summary\n" {
		t.Fatalf("owner summary changed: %q", got)
	}
}
