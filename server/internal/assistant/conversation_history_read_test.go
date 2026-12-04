//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// An active conversation's durable copy is behind on every read. The reader gets the source's page as soon as it is
// read; storing it (here held up in a full-text upgrade, as a slow node holds it for seconds) happens after the answer.
func TestStaleHistoryReadAnswersBeforeStoring(t *testing.T) {
	gate := make(chan struct{})
	var upgrades atomic.Int64
	// The fake hub answers node calls under its own lock, so a slow node is held up in front of it.
	s, _, database, rt := historyFixtureWithHub(t, testLogf(t), func(inner Hub) Hub {
		return &firstToolsTimingHub{Hub: inner, beforeCall: func(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
			if call.Method != "session.item" {
				return inner.DeviceCall(ctx, call)
			}
			upgrades.Add(1)
			select {
			case <-gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return json.Marshal(proto.Item{ID: "a4", Seq: 7, Role: "assistant", Kind: proto.KindText, Text: "the whole answer"})
		}}
	})
	s.historySweep(t.Context(), database)

	rt.mu.Lock()
	rt.items = append(rt.items, proto.Item{ID: "a4", Seq: 7, Role: "assistant", Kind: proto.KindText, Text: "cut", FullSize: 4096})
	rt.mu.Unlock()
	s.historySignal("server", "session.items", json.RawMessage(`{"session_id":"main-chat"}`)) // the durable copy is stale

	stored := make(chan error, 4)
	s.history.mu.Lock()
	s.history.remembered = func(_ searchKey, err error) { stored <- err }
	s.history.mu.Unlock()

	answered := make(chan historyPage, 1)
	go func() { answered <- readHistory(t, s, "main-chat", map[string]any{"turns": 2, "lazy_images": true}) }()
	select {
	case page := <-answered:
		if n := len(page.Items); n == 0 || page.Items[n-1].ID != "a4" {
			t.Fatalf("stale read did not answer from the source: %+v", page.Items)
		}
	case <-time.After(5 * time.Second):
		close(gate)
		t.Fatal("the read waited for its page to be stored")
	}
	waitFor(t, "the upgrade", func() bool { return upgrades.Load() == 1 })

	// A second read while the first page is still being stored does not start another store.
	_ = readHistory(t, s, "main-chat", map[string]any{"turns": 2, "lazy_images": true})
	if n := upgrades.Load(); n != 1 {
		t.Fatalf("%d upgrades with one store running, want 1", n)
	}

	close(gate)
	select {
	case err := <-stored:
		if err != nil {
			t.Fatalf("background store: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the page was never stored")
	}
	h, err := database.ConversationHistory(t.Context(), "server", "main-chat")
	if err != nil || h == nil {
		t.Fatalf("history: %+v %v", h, err)
	}
	row, err := database.ConversationItem(t.Context(), "server", "main-chat", h.History, "a4")
	if err != nil || row == nil || !row.Complete || row.Item.Text != "the whole answer" {
		t.Fatalf("stored row: %+v %v", row, err)
	}
	s.history.mu.Lock()
	persisting := len(s.history.persisting)
	s.history.mu.Unlock()
	if persisting != 0 {
		t.Fatalf("%d stores still marked running", persisting)
	}
}

// Readers asking for the same page at once share one source read; each still gets its own copy.
func TestHistorySharedReadReadsOnce(t *testing.T) {
	gate := make(chan struct{})
	var reads atomic.Int64
	s, _, _, _ := historyFixtureWithHub(t, testLogf(t), func(inner Hub) Hub {
		return &firstToolsTimingHub{Hub: inner, beforeCall: func(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
			if call.Method == DeviceSessionItems {
				reads.Add(1)
				select {
				case <-gate:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return inner.DeviceCall(ctx, call)
		}}
	})
	params := map[string]any{"session_id": "main-chat", "turns": 2, "lazy_images": true}
	var wg sync.WaitGroup
	pages := make([]historyPage, 4)
	errs := make([]error, 4)
	for i := range pages {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pages[i], errs[i] = s.historySharedRead(t.Context(), "server", params)
		}()
	}
	waitFor(t, "the first read", func() bool { return reads.Load() == 1 })
	waitFor(t, "every reader waiting for it", func() bool { return sharedReadersWaiting() == len(pages) })
	close(gate)
	wg.Wait()
	if n := reads.Load(); n != 1 {
		t.Fatalf("%d source reads for one page asked four times, want 1", n)
	}
	for i := range pages {
		if errs[i] != nil || len(pages[i].Items) != 4 {
			t.Fatalf("reader %d: %+v %v", i, pages[i], errs[i])
		}
	}
	pages[0].Items[0].Text = "changed by one reader"
	if pages[1].Items[0].Text == "changed by one reader" {
		t.Fatal("readers share one page's items")
	}
}

// sharedReadersWaiting counts the goroutines parked in historySharedRead's select, each waiting for the read in
// flight: once all of them are, none can start a read of its own. It reads the goroutine list, as pushesUnderWay does
// (docs/lessons/testing.md), instead of guessing with a fixed sleep how long the others take to join.
func sharedReadersWaiting() int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	waiting := 0
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "[select") && strings.Contains(g, ").historySharedRead(") {
			waiting++
		}
	}
	return waiting
}
