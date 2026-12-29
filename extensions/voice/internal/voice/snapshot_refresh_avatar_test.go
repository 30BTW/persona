package voice

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/i18n"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/prompts"
	"pgregory.net/rapid"
)

// blockingWriteLink blocks the first Write until release closes, then succeeds.
type blockingWriteLink struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	writes  atomic.Int32
}

func (l *blockingWriteLink) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	<-ctx.Done()
	return 0, nil, ctx.Err()
}

func (l *blockingWriteLink) Write(ctx context.Context, _ websocket.MessageType, _ []byte) error {
	l.writes.Add(1)
	l.once.Do(func() { close(l.entered) })
	select {
	case <-l.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *blockingWriteLink) Close(websocket.StatusCode, string) error { return nil }
func (l *blockingWriteLink) CloseNow() error                          { return nil }

func snapshotHubClient(title string) *hubClient {
	return &hubClient{
		url:   "http://hub.invalid",
		token: "tok",
		http: &http.Client{
			Transport: snapRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case strings.HasPrefix(r.URL.Path, "/api/v1/sessions") && !strings.Contains(r.URL.Path, "/items"):
					b, _ := json.Marshal(struct {
						Sessions []proto.Session `json:"sessions"`
					}{Sessions: []proto.Session{{MachineID: "m", SessionID: "a1", Status: "idle", Title: title}}})
					return snapJSONResp(http.StatusOK, string(b)), nil
				case strings.Contains(r.URL.Path, "/items"):
					b, _ := json.Marshal(itemsPage{Items: []proto.Item{{Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "done"}}})
					return snapJSONResp(http.StatusOK, string(b)), nil
				case r.URL.Path == "/api/v1/interactions":
					return snapJSONResp(http.StatusOK, `{"interactions":[]}`), nil
				default:
					return snapJSONResp(http.StatusNotFound, `{}`), nil
				}
			}),
		},
	}
}

func newSnapshotRefreshConversation(t *testing.T, up upLink) *conversation {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	return &conversation{
		pl:      &Plugin{hub: snapshotHubClient("title-1")},
		p:       &Provider{},
		ctx:     ctx,
		cancel:  cancel,
		lang:    i18n.En,
		version: 2,
		w:       realtimeWire{},
		up:      up,
		ready:   true,
		out:     make(chan outFrame, 8),
		target:  &boundTarget{MachineID: "m", SessionID: "a1", Kind: "agent", Label: "Codex"},
		av:      &avatarStage{state: avatarLive, view: true},
	}
}

// A quietRefresh writing to an old session must not overwrite the face state
// recorded for a newer session that started while its write was in flight.
func TestQuietRefreshDoesNotClobberNewerSessionFaceTold(t *testing.T) {
	up1 := &blockingWriteLink{entered: make(chan struct{}), release: make(chan struct{})}
	up2 := &recLink{left: -1}
	c := newSnapshotRefreshConversation(t, up1)
	c.snapToldAt(up1, prompts.VoiceInstructions{Lang: "en"}, nil)

	done := make(chan struct{})
	go func() {
		defer close(done)
		c.quietRefresh()
	}()
	select {
	case <-up1.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("quietRefresh never wrote to the old session")
	}

	c.mu.Lock()
	c.up, c.ready, c.gen = up2, true, c.gen+1
	c.mu.Unlock()
	c.snapToldAt(up2, prompts.VoiceInstructions{Lang: "en"}, nil)
	c.avatarToldAt(up2, realtimeWire{}, prompts.VoiceInstructions{Lang: "en", Avatar: true}, nil, "fresh session instructions")

	close(up1.release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("quietRefresh did not finish")
	}

	c.mu.Lock()
	got := c.faceTold
	c.mu.Unlock()
	if got.up != up2 || got.with != "fresh session instructions" {
		t.Fatalf("faceTold = {up old=%v shown=%v with=%q}, want the new session's instructions", got.up == up1, got.shown, got.with)
	}
}

// With no session switch, a quietRefresh still records what the current
// session was told, so later avatar state changes compare against it.
func TestQuietRefreshUpdatesCurrentSessionFaceTold(t *testing.T) {
	up := &blockingWriteLink{entered: make(chan struct{}), release: make(chan struct{})}
	close(up.release)
	c := newSnapshotRefreshConversation(t, up)
	c.snapToldAt(up, prompts.VoiceInstructions{Lang: "en"}, nil)
	c.quietRefresh()
	c.mu.Lock()
	got := c.faceTold
	c.mu.Unlock()
	if got.up != up || !got.shown || got.with == "" || got.without == "" {
		t.Fatalf("faceTold = {up=%v shown=%v with=%q without=%q}", got.up == up, got.shown, got.with, got.without)
	}
}

// Bounded seeded property: concurrent quietRefreshes with or without a
// session switch always leave faceTold on the session that is current, and
// every run exercises both an in-flight write and a recorded face state.
func TestQuietRefreshSessionSwitchProperty(t *testing.T) {
	var switchedRuns, currentRuns atomic.Int32
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 4).Draw(rt, "n")
		for _, doSwitch := range []bool{true, false} {
			up1 := &blockingWriteLink{entered: make(chan struct{}), release: make(chan struct{})}
			up2 := &recLink{left: -1}
			c := newSnapshotRefreshConversation(t, up1)
			c.snapToldAt(up1, prompts.VoiceInstructions{Lang: "en"}, nil)
			var wg sync.WaitGroup
			for range n {
				wg.Add(1)
				go func() {
					defer wg.Done()
					c.quietRefresh()
				}()
			}
			select {
			case <-up1.entered:
			case <-time.After(5 * time.Second):
				rt.Fatal("quietRefresh never wrote to the old session")
			}
			if doSwitch {
				c.mu.Lock()
				c.up, c.ready, c.gen = up2, true, c.gen+1
				c.mu.Unlock()
				c.snapToldAt(up2, prompts.VoiceInstructions{Lang: "en"}, nil)
				c.avatarToldAt(up2, realtimeWire{}, prompts.VoiceInstructions{Lang: "en", Avatar: true}, nil, "fresh session instructions")
			}
			close(up1.release)
			done := make(chan struct{})
			go func() {
				wg.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				rt.Fatal("quietRefreshes did not finish")
			}
			c.mu.Lock()
			got := c.faceTold
			c.mu.Unlock()
			if doSwitch {
				switchedRuns.Add(1)
				if got.up != up2 || got.with != "fresh session instructions" {
					rt.Fatalf("n=%d: stale quietRefresh clobbered newer session faceTold (up old=%v with=%q)", n, got.up == up1, got.with)
				}
			} else {
				currentRuns.Add(1)
				if got.up != up1 || got.with == "" || got.without == "" {
					rt.Fatalf("n=%d: current session faceTold not recorded: up old=%v with=%q without=%q", n, got.up == up1, got.with, got.without)
				}
			}
		}
	})
	if switchedRuns.Load() == 0 || currentRuns.Load() == 0 {
		t.Fatalf("anti-vacuity: switched=%d current=%d", switchedRuns.Load(), currentRuns.Load())
	}
}
