package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type conversationFixture struct {
	rows     []wire.AssistantConversation
	messages []wire.AssistantMessage
}

func (h conversationFixture) AssistantConversations(_ context.Context, p wire.AssistantConversationsParams) (wire.AssistantConversationsResult, error) {
	if p.Since == "" {
		return wire.AssistantConversationsResult{}, errors.New("missing history start")
	}
	n := 1
	if p.Offset == 0 {
		return wire.AssistantConversationsResult{NextOffset: &n}, nil
	}
	return wire.AssistantConversationsResult{Items: h.rows}, nil
}

func (h conversationFixture) AssistantMessages(_ context.Context, p wire.AssistantMessagesParams) (wire.AssistantMessagesResult, error) {
	n := 1
	if p.AfterSeq == nil && len(h.messages) > 1 {
		return wire.AssistantMessagesResult{Messages: h.messages[:1], NextSeq: &n}, nil
	}
	if p.AfterSeq != nil {
		return wire.AssistantMessagesResult{Messages: h.messages[1:]}, nil
	}
	return wire.AssistantMessagesResult{Messages: h.messages}, nil
}

func TestConversationPagesAndIdentity(t *testing.T) {
	h := conversationFixture{rows: []wire.AssistantConversation{
		{ID: "root", Origin: "user", Project: "atlas", Archived: true},
		{ID: "personal", Origin: "user", Project: "other"},
		{ID: "group", Origin: "user", Project: "atlas", Space: "space"},
		{ID: "task", Origin: "task", Project: "atlas"},
		{ID: "external", Origin: "channel", Project: "atlas"},
	}, messages: []wire.AssistantMessage{
		{Role: "user", SenderKind: "human", Text: "card"},
		{Role: "user", SenderKind: "human", Origin: "channel_human", Text: "external"},
		{Role: "user", Text: "history after receipt expiry"},
		{Role: "user", Origin: "cron", SenderKind: "system", Text: "automatic"},
		{Role: "user", SenderKind: "human", Origin: "human_direct", Text: "direct"},
		{Role: "assistant", SenderKind: "agent", Truncated: true, Text: "available"},
		{Role: "user", SenderKind: "bot"},
		{Role: "user", SenderKind: "system"},
		{Role: "user", SenderKind: "agent"},
	}}
	var sent []conversationRow
	c := conversations{input: conversationInput{Projects: []string{"atlas"}}, run: func(_ context.Context, in conversationInput) ([]labeledEntry, error) { sent = in.Rows; return nil, nil }}
	err := c.sync(t.Context(), h)
	if err != nil || len(sent) != 1 || sent[0].ID != "root" || !reflect.DeepEqual(sent[0].Messages, []wire.AssistantMessage{h.messages[0], h.messages[2], h.messages[4], h.messages[5]}) {
		t.Fatalf("projection: %v %v", sent, err)
	}
	if err = c.sync(t.Context(), h); err != nil || len(sent) != 0 {
		t.Fatal("unchanged rows resent")
	}
}

func TestConversationLegacyIsolation(t *testing.T) {
	f, e := newFake(t)
	e.mu = &sync.RWMutex{}
	seedReadDocs(t, f, e, []seedReadDoc{{source: "project:atlas", text: "standing"}})
	p := entriesV2Params("", []string{"atlas"}, "question")
	p.Scope, p.Visibility, p.Project, p.CallerScene = "owner", "private", "atlas", "owner_leader"
	read := func() string {
		raw, _ := json.Marshal(p)
		a, err := e.handleMemory(t.Context(), "entries", raw)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	old := read()
	if len(old) == 0 {
		t.Fatal("missing baseline")
	}
	var baseline wire.MemoryEntriesResult
	if json.Unmarshal([]byte(old), &baseline) != nil || len(baseline.Entries) != 1 {
		t.Fatal("empty legacy fixture")
	}
	c := &conversations{input: conversationInput{Projects: []string{"atlas"}}}
	e.conversations = c
	c.run = func(context.Context, conversationInput) ([]labeledEntry, error) {
		return nil, errors.New("unavailable")
	}
	if read() != old {
		t.Error("error changed original answer")
	}
	c.run = func(ctx context.Context, _ conversationInput) ([]labeledEntry, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if read() != old {
		t.Error("timeout changed original answer")
	}
	c.run = func(ctx context.Context, in conversationInput) ([]labeledEntry, error) {
		return []labeledEntry{{MemoryEntry: wire.MemoryEntry{Text: "new", SourceRef: "conversation:root"}, entryLabels: entryLabels{"main", "atlas", "private"}}}, nil
	}
	var got wire.MemoryEntriesResult
	if json.Unmarshal([]byte(read()), &got) != nil || len(got.Entries) != 2 || got.Entries[1].Text != "standing" || got.Entries[0].SourceRef != "conversation:root" {
		t.Error("conversation must precede the original answer")
	}
	if got.Entries[0].Rank <= got.Entries[1].Rank {
		t.Errorf("host rank reverses the conversation and legacy entry: %d <= %d", got.Entries[0].Rank, got.Entries[1].Rank)
	}
	p.Limit = 1
	pages := readLikeHost(t, e, p)
	if len(pages) != 2 || len(pages[0].Entries) != 1 || len(pages[1].Entries) != 1 || pages[0].Entries[0].Text != "new" || pages[1].Entries[0].Text != "standing" || pages[1].After != "" {
		t.Fatal("cursor lost or repeated entries")
	}
}

func TestConversationAccessBoundary(t *testing.T) {
	c := &conversations{input: conversationInput{Projects: []string{"atlas"}}, run: func(ctx context.Context, in conversationInput) ([]labeledEntry, error) { return nil, nil }}
	p := entriesV2Params("", []string{"atlas"}, "query")
	p.Scope, p.Visibility, p.CallerScene, p.Project = "worker", "shared", "work_space", "atlas"
	if c.lookup(t.Context(), p) == nil {
		t.Fatal("missing authorized request")
	}
	for _, id := range []string{"", "other"} {
		p.Project = id
		if c.lookup(t.Context(), p) != nil {
			t.Error("invalid scope")
		}
	}
	p.Project = "atlas"
	p.CallerScene = "outward"
	if c.lookup(t.Context(), p) != nil {
		t.Fatal("outward")
	}
	if startConversations(t.Context(), config{Enabled: true, ConversationBank: "sample"}, "http://127.0.0.1:1", t.TempDir(), nil) != nil {
		t.Fatal("default on")
	}
}

func TestConversationByteCursor(t *testing.T) {
	f, e := newFake(t)
	e.mu = &sync.RWMutex{}
	seedReadDocs(t, f, e, []seedReadDoc{{source: "project:atlas", text: "standing"}})
	p := entriesV2Params("", []string{"atlas"}, "question")
	p.Scope, p.Visibility, p.Project, p.CallerScene = "owner", "private", "atlas", "owner_leader"
	p.Limit = 20
	rows := make([]labeledEntry, 10)
	for i := range rows {
		rows[i] = labeledEntry{wire.MemoryEntry{ID: string(rune('a' + i)), Text: strings.Repeat("界", 4000)}, entryLabels{"main", "atlas", "private"}}
	}
	e.conversations = &conversations{input: conversationInput{Projects: []string{"atlas"}}, run: func(context.Context, conversationInput) ([]labeledEntry, error) { return rows, nil }}
	pages := readLikeHost(t, e, p)
	if len(pages) != 2 || recallCount(f) != 1 {
		t.Fatal("expected two pages from one recall")
	}
	all := append(pages[0].Entries, pages[1].Entries...)
	if len(all) != 11 || all[10].Text != "standing" {
		t.Fatal("missing original entry")
	}
	for i, r := range rows {
		if all[i].ID != r.ID || all[i].Rank <= all[i+1].Rank {
			t.Fatal("conversation order changed")
		}
	}
}

func TestConversationDeadline(t *testing.T) {
	f, e := newFake(t)
	e.mu = &sync.RWMutex{}
	seedReadDocs(t, f, e, []seedReadDoc{{source: "project:atlas", text: "standing"}})
	p := entriesV2Params("", []string{"atlas"}, "question")
	p.Scope, p.Visibility, p.Project, p.CallerScene = "owner", "private", "atlas", "owner_leader"
	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{})
	e.conversations = &conversations{input: conversationInput{Projects: []string{"atlas"}}, run: func(context.Context, conversationInput) ([]labeledEntry, error) {
		close(started)
		<-release
		return nil, nil
	}}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := e.handleMemory(t.Context(), "entries", raw)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-started:
		default:
			t.Fatal("conversation lookup never started")
		}
	case <-time.After(entriesInteractiveTimeout):
		t.Fatal("blocked conversation lookup exceeded the read deadline")
	}
}

func TestConversationSelectionAndRemoval(t *testing.T) {
	h := conversationFixture{rows: []wire.AssistantConversation{
		{ID: "root", Origin: "user", Project: "atlas"},
		{ID: "unselected", Origin: "user", Project: "atlas"},
		{ID: "home", Origin: "user", Main: true},
	}, messages: []wire.AssistantMessage{{Role: "user", SenderKind: "human", Text: "card"}}}
	var sent conversationInput
	c := conversations{input: conversationInput{IDs: []string{"root", "home"}, Projects: []string{"atlas"}}, run: func(_ context.Context, in conversationInput) ([]labeledEntry, error) { sent = in; return nil, nil }}
	err := c.sync(t.Context(), h)
	if err != nil || len(sent.Rows) != 2 || c.seen["home"].ID != "home" || c.seen["root"].ID != "root" {
		t.Fatal("selection mismatch")
	}
	// A configuration change starts a fresh bridge with the new grants.
	c = conversations{input: conversationInput{IDs: c.input.IDs}, run: c.run}
	err = c.sync(t.Context(), h)
	if err != nil || len(c.seen) != 1 || len(sent.Projects) != 0 || len(sent.Rows) != 1 || sent.Rows[0].ID != "home" {
		t.Fatal("revocation was not forwarded")
	}
	if err = c.sync(t.Context(), h); err != nil || len(sent.Rows) != 0 || len(sent.Projects) != 0 {
		t.Fatal("revoked or unchanged conversation resent")
	}
}

type activeConversation struct{ conversationFixture }

func (h *activeConversation) AssistantMessages(ctx context.Context, p wire.AssistantMessagesParams) (wire.AssistantMessagesResult, error) {
	page, err := h.conversationFixture.AssistantMessages(ctx, p)
	if len(h.messages) == 1 {
		h.rows[0].Updated = h.rows[0].Updated.Add(time.Minute)
		h.messages = append(h.messages, wire.AssistantMessage{Role: "assistant", SenderKind: "agent", Text: "second"})
	}
	return page, err
}

func TestConversationUpdatedDuringRead(t *testing.T) {
	start := time.Unix(100, 0)
	h := &activeConversation{conversationFixture{
		rows:     []wire.AssistantConversation{{ID: "root", Origin: "user", Project: "atlas", Updated: start}},
		messages: []wire.AssistantMessage{{Role: "user", SenderKind: "human", Text: "first"}},
	}}
	var sent []conversationRow
	c := conversations{input: conversationInput{Projects: []string{"atlas"}}, run: func(_ context.Context, in conversationInput) ([]labeledEntry, error) {
		sent = in.Rows
		return nil, nil
	}}
	err := c.sync(t.Context(), h)
	if err != nil || len(sent) != 1 || !reflect.DeepEqual(sent[0].Messages, h.messages[:1]) || !c.seen["root"].Updated.Equal(start) {
		t.Fatalf("first snapshot dropped or advanced: rows=%d err=%v", len(sent), err)
	}
	err = c.sync(t.Context(), h)
	if err != nil || len(sent) != 1 || !reflect.DeepEqual(sent[0].Messages, h.messages) || !c.seen["root"].Updated.Equal(h.rows[0].Updated) {
		t.Fatalf("next snapshot missed the new message: rows=%d err=%v", len(sent), err)
	}
	if err = c.sync(t.Context(), h); err != nil || len(sent) != 0 {
		t.Fatal("unchanged snapshot resent")
	}
}

type windowFixture struct {
	conversationFixture
	requests              []wire.AssistantConversationsParams
	failPage, omitRecheck bool
}

func (h *windowFixture) AssistantConversations(ctx context.Context, p wire.AssistantConversationsParams) (wire.AssistantConversationsResult, error) {
	h.requests = append(h.requests, p)
	if h.failPage {
		if p.Offset != 0 {
			return wire.AssistantConversationsResult{}, errors.New("second page unavailable")
		}
		n := 1
		return wire.AssistantConversationsResult{Items: h.rows, NextOffset: &n}, nil
	}
	if h.omitRecheck && len(h.requests) == 4 {
		return wire.AssistantConversationsResult{}, nil
	}
	return h.conversationFixture.AssistantConversations(ctx, p)
}

func TestConversationInventoryWindow(t *testing.T) {
	old := wire.AssistantConversation{ID: "cold", Main: true, Origin: "user", Updated: time.Now().Add(-9 * 24 * time.Hour)}
	h := &windowFixture{conversationFixture: conversationFixture{rows: []wire.AssistantConversation{old}, messages: []wire.AssistantMessage{{Role: "user", Text: "first"}}}}
	var sent []conversationRow
	c := conversations{run: func(_ context.Context, in conversationInput) ([]labeledEntry, error) { sent = in.Rows; return nil, nil }}
	err := c.sync(t.Context(), h)
	if err != nil || len(sent) != 1 || len(h.requests) != 4 {
		t.Fatalf("initial sync: %v, calls %d", err, len(h.requests))
	}
	for _, p := range h.requests {
		if !p.IncludeArchived || p.Since != "1970-01-01T00:00:00Z" {
			t.Fatalf("incomplete initial window: %+v", p)
		}
	}
	checkRecent := func() {
		t.Helper()
		if len(h.requests) == 0 {
			t.Fatal("no inventory requests")
		}
		for _, p := range h.requests {
			since, e := time.Parse(time.RFC3339Nano, p.Since)
			age := time.Since(since)
			if e != nil || p.IncludeArchived || age > 7*24*time.Hour || age < 7*24*time.Hour-10*time.Minute || p.Since != h.requests[0].Since {
				t.Errorf("unexpected live window: %+v", p)
			}
		}
	}
	h.requests = nil
	h.rows = nil
	err = c.sync(t.Context(), h)
	checkRecent()
	if err != nil || len(sent) != 0 || c.seen[old.ID] != old {
		t.Fatalf("cold entry lost: %v", err)
	}
	active := old
	active.Updated = time.Now()
	h.rows = []wire.AssistantConversation{active}
	h.messages = append(h.messages, wire.AssistantMessage{Role: "user", Text: "second"})
	h.requests = nil
	h.failPage = true
	if err = c.sync(t.Context(), h); err == nil || c.seen[old.ID] != old || len(sent) != 0 {
		t.Fatal("partial page advanced the snapshot")
	}
	h.requests = nil
	h.failPage = false
	h.omitRecheck = true
	err = c.sync(t.Context(), h)
	checkRecent()
	if err != nil || len(sent) != 0 || c.seen[old.ID] != old {
		t.Fatal("missing recheck row removed or advanced the snapshot")
	}
	h.requests = nil
	h.omitRecheck = false
	err = c.sync(t.Context(), h)
	checkRecent()
	if err != nil || len(h.requests) != 4 || len(sent) != 1 || len(sent[0].Messages) != 2 || c.seen[old.ID] != active {
		t.Fatalf("reactivation: %v", err)
	}
}

type interruptedMessages struct {
	conversationFixture
	offline bool
	cancel  context.CancelFunc
	full    []bool
}

func (h *interruptedMessages) AssistantConversations(_ context.Context, p wire.AssistantConversationsParams) (wire.AssistantConversationsResult, error) {
	full := p.IncludeArchived && p.Since == "1970-01-01T00:00:00Z"
	h.full = append(h.full, full)
	rows := h.rows
	if !full {
		rows = rows[1:]
	}
	return wire.AssistantConversationsResult{Items: rows}, nil
}

func (h *interruptedMessages) AssistantMessages(ctx context.Context, p wire.AssistantMessagesParams) (wire.AssistantMessagesResult, error) {
	if p.ID == "cold" && p.AfterSeq != nil && h.offline {
		if h.cancel != nil {
			h.cancel()
		}
		return wire.AssistantMessagesResult{}, errors.New("machine offline")
	}
	return h.conversationFixture.AssistantMessages(ctx, p)
}

func TestConversationInterruptedMessages(t *testing.T) {
	h := &interruptedMessages{offline: true, conversationFixture: conversationFixture{
		rows: []wire.AssistantConversation{
			{ID: "cold", Origin: "user", Project: "atlas", Updated: time.Now().Add(-9 * 24 * time.Hour)},
			{ID: "active", Origin: "user", Project: "atlas", Updated: time.Now()},
		},
		messages: []wire.AssistantMessage{{Role: "user", Text: "first"}, {Role: "user", Text: "second"}},
	}}
	var batches []conversationInput
	c := conversations{input: conversationInput{Projects: []string{"atlas"}, Forget: []string{"removed"}}, run: func(_ context.Context, in conversationInput) ([]labeledEntry, error) {
		batches = append(batches, in)
		return nil, nil
	}}
	check := func(id string, full bool) {
		t.Helper()
		h.full = nil
		batches = nil
		err := c.sync(t.Context(), h)
		if err != nil || len(batches) != 1 || !reflect.DeepEqual(batches[0].Forget, c.input.Forget) {
			t.Fatalf("batch or cleanup lost: %d, %v", len(batches), err)
		}
		for _, v := range h.full {
			if v != full {
				t.Fatalf("wrong inventory window: %v", h.full)
			}
		}
		rows := batches[0].Rows
		if id == "" {
			if len(rows) != 0 {
				t.Fatal("partial or unchanged snapshot submitted")
			}
		} else if len(rows) != 1 || rows[0].ID != id || !reflect.DeepEqual(rows[0].Messages, h.messages) {
			t.Fatalf("expected only the complete %s snapshot", id)
		}
	}
	check("active", true)
	check("", true)
	if _, ok := c.seen["cold"]; ok || c.seen["active"] != h.rows[1] {
		t.Fatal("advanced the wrong snapshot")
	}
	h.offline = false
	check("cold", true)
	check("", false)
	if c.seen["cold"] != h.rows[0] {
		t.Fatal("cold snapshot never caught up")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	h.cancel, h.offline = cancel, true
	c = conversations{input: c.input, run: c.run}
	batches = nil
	if err := c.sync(ctx, h); !errors.Is(err, context.Canceled) || len(batches) != 0 || len(c.seen) != 0 {
		t.Fatalf("cancellation did not abort the pass: %v", err)
	}
}
