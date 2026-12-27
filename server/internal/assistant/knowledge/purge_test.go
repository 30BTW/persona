package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Exercise the same bus deletion and pushed items path used by the manager.
func TestKBPurgeFencesReadsAndLateRetain(t *testing.T) {
	ctx := t.Context()
	st := newKBStore()
	s := kbServiceOn(t, newFakeHub(), st, t.TempDir(), nil)
	e := kbEng(t, s)
	for _, source := range []string{"erase", "keep"} {
		id := source + "-chat"
		if err := e.Store.PutChat(&kb.Chat{ID: id, Name: source, Source: source}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Get(kb.KindChat, id, 0); err != nil {
			t.Fatalf("read fixture %s: %v", id, err)
		}
	}
	var old assistantwire.PolicyEpoch
	i, err := memorypurge.Accept(ctx, st, "request", assistantwire.PurgeSelector{Source: "erase"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := s.Get(ctx)
	if err != nil {
		t.Fatalf("archive unavailable during source purge: %v", err)
	}
	if _, err := opened.Get(kb.KindChat, "erase-chat", 0); !errors.Is(err, kb.ErrNotFound) {
		t.Fatalf("selected chat visible behind fence: %v", err)
	}
	if _, err := opened.Get(kb.KindChat, "keep-chat", 0); err != nil {
		t.Fatalf("unselected chat unavailable during source purge: %v", err)
	}
	raw, _ := json.Marshal(assistantwire.KBForget{Source: "erase", PurgeID: i.Tombstone.ID})
	out, _, err := s.Request(ctx, assistantwire.MethodKBForget, raw)
	if err != nil || out.(assistantwire.KBForgotten).Chats != 1 {
		t.Fatalf("legacy bus deletion: %v %v", out, err)
	}
	l, err := memorypurge.Load(ctx, st)
	if err != nil || l.Intents["request"].Phase != assistantwire.PurgeComplete {
		t.Fatalf("local receipt: %+v %v", l, err)
	}
	if _, ok := e.Store.Chat("erase-chat"); ok {
		t.Fatal("selected chat remained after local deletion")
	}
	late := assistantwire.KBItemsPutParams{
		Connector: "erase", PolicyEpoch: &old, Items: []kbwire.Item{{Kind: kb.KindDoc, ID: "stale", Title: "Stale"}},
	}
	if _, err := s.PutItems(ctx, late); !errors.Is(err, memorypurge.ErrRevoked) {
		t.Fatalf("late retain: %v", err)
	}
	if _, ok := e.Store.Item(kb.KindDoc, "stale"); ok {
		t.Fatal("late result wrote an item")
	}
	if _, err := opened.Get(kb.KindChat, "keep-chat", 0); err != nil {
		t.Fatalf("unselected chat unavailable after source purge: %v", err)
	}
	again, _, err := s.Request(ctx, assistantwire.MethodKBForget, raw)
	if err != nil || again != out {
		t.Fatalf("same request lost its result: %v %v", again, err)
	}
}

func TestKBPurgeRejectsLateReplacementCompression(t *testing.T) {
	for _, scenario := range []struct {
		name string
		err  error
	}{{"digest", nil}, {"refusal", aiwire.ErrRefused}} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := t.Context()
			st := newKBStore()
			c := kbServiceOn(t, newFakeHub(), st, t.TempDir(), nil)
			e := kbEng(t, c)
			src := ConnectorSource{id: "keep", connector: "keep"}
			n, err := e.Ingest(ctx, src, kb.SourceChat{ID: "thread", Name: "Example", Kind: "pr"}, []kb.SourceMessage{{
				ID: "line", SenderID: "example", SenderName: "Example", Type: "TEXT", Text: "Retained source", At: time.Now().Add(-time.Hour),
			}})
			if err != nil || n != 1 {
				t.Fatalf("archive: %d lines, %v", n, err)
			}
			work, err := memorypurge.CaptureWork(ctx, st)
			if err != nil {
				t.Fatal(err)
			}
			id := kb.ChatID("keep", "thread")
			chat, ok := e.Store.Chat(id)
			if !ok || chat.Pending != 1 {
				t.Fatalf("expected a pending chat: %+v", chat)
			}
			calls := 0
			compressor := chatCompressorFunc(func(ctx context.Context, _ prompts.KBCompressInput) (kbwire.ChatDigest, error) {
				calls++
				if _, err := memorypurge.Accept(ctx, st, "request", assistantwire.PurgeSelector{Source: "erase"}, nil); err != nil {
					return kbwire.ChatDigest{}, err
				}
				return kbwire.ChatDigest{Summary: "Revoked digest"}, scenario.err
			})
			if err := e.CompressWith(work, chat, compressor); !errors.Is(err, memorypurge.ErrRevoked) {
				t.Fatalf("late compression returned %v", err)
			}
			if err := e.CompressWith(work, chat, compressor); !errors.Is(err, memorypurge.ErrRevoked) || calls != 1 {
				t.Fatalf("revoked work reached the compressor: %d calls, %v", calls, err)
			}
			fresh, ok := e.Store.Chat(id)
			if !ok || fresh.Pending != 1 || fresh.CompressFailures != 0 || !fresh.CoveredUntil.IsZero() ||
				e.Store.Summary(kb.KindChat, id) != "" {
				t.Fatalf("revoked compression changed the retained chat: %+v", fresh)
			}
		})
	}
}
