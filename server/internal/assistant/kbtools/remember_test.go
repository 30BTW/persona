package kbtools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
)

var errTestCredential = errors.New("plaintext credential detected")

func jsonRaw(s string) json.RawMessage { return json.RawMessage(s) }

func rememberCtx() context.Context {
	return kbrel.WithCaller(context.Background(), kbrel.Caller{Space: "", Known: true})
}

func TestMemoryRememberWritesPublishesAndDedupes(t *testing.T) {
	h := newHost(t)
	ctx := rememberCtx()
	out := h.tool(t, ctx, "memory_remember", `{"text":"The owner prefers concise answers in Chinese.","operation_id":"op-remember-0001"}`)
	if !strings.Contains(out, "Remembered docs/remember-") || !strings.Contains(out, "revision 1") {
		t.Fatalf("first remember output = %q", out)
	}
	id := strings.TrimSpace(strings.SplitN(strings.TrimPrefix(out, "Remembered docs/"), " ", 2)[0])
	item, ok := h.e.Store.Item(kb.KindDoc, id)
	if !ok {
		t.Fatalf("remember document %s not stored", id)
	}
	if !kb.IsUserRemember(item) || item.Content != "The owner prefers concise answers in Chinese." {
		t.Fatalf("stored item is not an owner remember: %+v", item)
	}
	events, err := h.e.Store.SourceEventReceipts(0, 10)
	if err != nil || len(events) != 1 || len(events[0].SourceRefs) != 1 {
		t.Fatalf("remember source events = %d, err=%v", len(events), err)
	}
	ref := events[0].SourceRefs[0]
	if ref.Kind != "memory_remember" || string(ref.DocID) != id || ref.Revision != 1 {
		t.Fatalf("unexpected remember ref: %+v", ref)
	}

	// Same operation id and text is a replay: no new revision or event.
	out2 := h.tool(t, ctx, "memory_remember", `{"text":"The owner prefers concise answers in Chinese.","operation_id":"op-remember-0001"}`)
	if !strings.Contains(out2, "Already remembered") {
		t.Fatalf("replay output = %q, want Already remembered", out2)
	}
	item2, _ := h.e.Store.Item(kb.KindDoc, id)
	if item2.Revision != 1 {
		t.Fatalf("replay bumped revision to %d", item2.Revision)
	}
	events2, _ := h.e.Store.SourceEventReceipts(0, 10)
	if len(events2) != 1 {
		t.Fatalf("replay added %d events, want 1", len(events2))
	}

	// Revising the returned id creates revision 2 and a second durable event.
	out3 := h.tool(t, ctx, "memory_remember", `{"id":"`+id+`","text":"The owner prefers concise answers in Chinese and short bullets."}`)
	if !strings.Contains(out3, "revision 2") {
		t.Fatalf("revision output = %q", out3)
	}
	events3, _ := h.e.Store.SourceEventReceipts(0, 10)
	if len(events3) != 2 {
		t.Fatalf("revision produced %d events, want 2", len(events3))
	}
}

func TestMemoryRememberRejectsPrivateSpacesAndNonOwners(t *testing.T) {
	cases := []struct {
		name string
		ctx  context.Context
		want string
	}{
		{"health space", kbrel.WithCaller(context.Background(), kbrel.Caller{Space: "health", Known: true}), "main space"},
		{"unknown space caller", kbrel.WithCaller(context.Background(), kbrel.Caller{Space: "", Known: false}), "main space"},
		{"guest", kbrel.WithCaller(context.Background(), kbrel.Caller{Space: "", Known: true, Guest: true}), "main space"},
		{"no kb write", kbrel.WithCaller(context.Background(), kbrel.Caller{Space: "", Known: true, NoKBWrite: true}), "main space"},
		{"not owner", requestrole.WithNotOwner(rememberCtx(), true), "owner"},
		{"outward reader", requestrole.WithOutward(rememberCtx()), "owner"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t)
			_, err := New(h).Tool(tc.ctx, "memory_remember", jsonRaw(`{"text":"A private preference that must not leave the space."}`))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
			if _, pos, err := h.e.Store.SourceEventHead(); err != nil || pos != 0 {
				t.Fatal("a rejected remember published a source event")
			}
		})
	}
}

func TestMemoryRememberSensitiveAndCredentialGates(t *testing.T) {
	t.Run("sensitive categories are stored", func(t *testing.T) {
		h := newHost(t)
		ctx := WithWriteInspect(rememberCtx(), func(text string) ([]string, error) {
			if strings.Contains(text, "medical") {
				return []string{"health"}, nil
			}
			return nil, nil
		})
		out := h.tool(t, ctx, "memory_remember", `{"text":"The owner has a medical appointment every Monday."}`)
		if !strings.Contains(out, "Remembered") {
			t.Fatalf("output = %q", out)
		}
		id := strings.TrimSpace(strings.SplitN(strings.TrimPrefix(out, "Remembered docs/"), " ", 2)[0])
		item, _ := h.e.Store.Item(kb.KindDoc, id)
		if !item.Sensitive || len(item.SensitiveCategories) != 1 || item.SensitiveCategories[0] != "health" {
			t.Fatalf("sensitive tagging = %+v", item.Tagging)
		}
	})

	t.Run("credential check blocks before write", func(t *testing.T) {
		h := newHost(t)
		h.checkErr = errTestCredential
		ctx := rememberCtx()
		_, err := New(h).Tool(ctx, "memory_remember", jsonRaw(`{"text":"api key sk-abcdefghijklmnop123456"}`))
		if err != errTestCredential {
			t.Fatalf("err = %v, want credential refusal", err)
		}
		if _, ok := h.e.Store.Item(kb.KindDoc, "remember-"+strings.Repeat("0", 12)); ok {
			t.Fatal("blocked remember wrote a document")
		}
		if _, pos, err := h.e.Store.SourceEventHead(); err != nil || pos != 0 {
			t.Fatal("blocked remember published a source event")
		}
	})

	t.Run("invalid arguments", func(t *testing.T) {
		h := newHost(t)
		for _, args := range []string{
			`{"text":""}`,
			`{"text":"ok","operation_id":"short"}`,
			`{"text":"ok","id":"not-a-remember-id"}`,
			`{"text":"ok","unknown":1}`,
		} {
			if _, err := New(h).Tool(rememberCtx(), "memory_remember", jsonRaw(args)); err == nil {
				t.Fatalf("args %s accepted", args)
			}
		}
	})
}
