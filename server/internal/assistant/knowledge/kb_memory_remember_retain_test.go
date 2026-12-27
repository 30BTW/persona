package knowledge

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestMemoryRetainDeliversRememberDocument(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	now := time.Now().UTC()
	res, err := e.PutUserDoc(kbwire.DocWrite{
		ID: "remember-retain-pref", Title: "Language", Summary: "Chinese",
		Body: "The owner wants Chinese replies.", Tags: kb.RememberTags,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.PublishRemember(string(res.ID)); err != nil {
		t.Fatal(err)
	}
	var got kbwire.RetainMaterial
	p := &retainTestProvider{configured: true, consumer: "writer", allow: func(cats []string) bool { return true },
		write: func(_ kbwire.DurableEvent, m kbwire.RetainMaterial) error { got = m; return nil }}
	c.BindExtensions(p)
	stream := sourceEventHead(t, e, 1)
	n, err := consumeRetainTest(t, c, e, store, p.consumer, now.Add(time.Second))
	if err != nil || n != 1 {
		t.Fatalf("consume n=%d err=%v", n, err)
	}
	if got.Context != "Document: Language" || got.Ref.Kind != kbwire.SourceRemember || string(got.Ref.DocID) != "remember-retain-pref" || got.Ref.Revision != 1 {
		t.Fatalf("material ref = %+v", got.Ref)
	}
	if got.ArchiveSource != kbwire.SourceRemember || got.Content != "The owner wants Chinese replies." {
		t.Fatalf("material source=%q content=%q", got.ArchiveSource, got.Content)
	}
	state, err := store.KBRetainCheckpoint(context.Background(), stream, p.consumer)
	if err != nil || state.Position != 1 {
		t.Fatalf("checkpoint=%+v err=%v", state, err)
	}
}

func TestMemoryRetainRememberSensitiveGrant(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	now := time.Now().UTC()
	res, err := e.PutUserDoc(kbwire.DocWrite{
		ID: "remember-health", Title: "Health", Body: "Private health note.",
		Category: "health", Sensitive: true, Tags: kb.RememberTags,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.ApplyUser(kb.KindDoc, string(res.ID), kb.UserUpdate{SensitiveCategories: []string{"health"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.PublishRemember(string(res.ID)); err != nil {
		t.Fatal(err)
	}
	called := false
	p := &retainTestProvider{configured: true, consumer: "writer",
		allow: func(cats []string) bool { return false },
		write: func(kbwire.DurableEvent, kbwire.RetainMaterial) error { called = true; return nil }}
	c.BindExtensions(p)
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now); n != 1 || err != nil {
		t.Fatalf("denied document blocked the queue: %d, %v", n, err)
	}
	if called {
		t.Fatal("provider received an unauthorized sensitive remember")
	}
}

func TestRememberRelinkConflictAdvancesCheckpoint(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	if err := e.Store.PutProject(&kb.Project{Slug: "atlas", Name: "atlas", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	conflict := kbwire.ErrRetainRememberConflict
	projects := map[kbwire.SourceID]string{}
	calls, later := 0, false
	p := sharedSummaryWriter{&retainTestProvider{configured: true, consumer: "writer", write: func(_ kbwire.DurableEvent, m kbwire.RetainMaterial) error {
		calls++
		if old, ok := projects[m.Ref.SourceID]; ok && old != m.Project {
			return conflict
		}
		projects[m.Ref.SourceID] = m.Project
		later = later || m.Ref.SourceID == "project:later"
		return nil
	}}}
	c.BindExtensions(p)
	put := func(body string, linked ...string) {
		t.Helper()
		id := kbwire.DocID("remember-0123456789abcdef01234567")
		if _, err := e.PutUserDoc(kb.DocWrite{ID: id, Title: "Note", Body: body, Tags: kb.RememberTags, Projects: linked}, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := e.PublishRemember(string(id)); err != nil {
			t.Fatal(err)
		}
	}
	put("first")
	now := time.Now()
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	put("second", "atlas")
	putRetainSummary(t, e, "later", "Unrelated later summary.", nil)
	stream := sourceEventHead(t, e, 3)
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now.Add(time.Minute)); err != nil || n != 2 {
		t.Fatalf("consumed %d: %v", n, err)
	}
	state, err := store.KBRetainCheckpoint(t.Context(), stream, p.consumer)
	if err != nil || state.Position != 3 || !later || calls != 3 {
		t.Fatalf("checkpoint=%d later=%v calls=%d err=%v", state.Position, later, calls, err)
	}
}
