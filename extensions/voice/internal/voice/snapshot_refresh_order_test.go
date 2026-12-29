package voice

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/i18n"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/prompts"
)

type snapRoundTripFunc func(*http.Request) (*http.Response, error)

func (f snapRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func snapJSONResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestQuietRefreshDropsOutOfOrderStaleSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name string
		w    wire
	}{
		{name: "realtime_instructions", w: realtimeWire{}},
		{name: "pipeline_quiet_context", w: pipelineWire{}},
		{name: "live_snap_owed", w: liveWire{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				sessCall atomic.Int32
				mu       sync.Mutex
				curTitle = "title-1"
			)
			entered1 := make(chan struct{})
			release1 := make(chan struct{})

			hub := &hubClient{
				url:   "http://hub.invalid",
				token: "tok",
				http: &http.Client{
					Transport: snapRoundTripFunc(func(r *http.Request) (*http.Response, error) {
						switch {
						case strings.HasPrefix(r.URL.Path, "/api/v1/sessions") && !strings.Contains(r.URL.Path, "/items"):
							n := sessCall.Add(1)
							mu.Lock()
							title := curTitle
							mu.Unlock()
							if n == 1 {
								close(entered1)
								select {
								case <-release1:
								case <-r.Context().Done():
									return nil, r.Context().Err()
								}
							}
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

			up := &recLink{left: -1}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			c := &conversation{
				pl:      &Plugin{hub: hub},
				p:       &Provider{},
				ctx:     ctx,
				cancel:  cancel,
				lang:    i18n.En,
				version: 2,
				w:       tc.w,
				up:      up,
				ready:   true,
				target:  &boundTarget{MachineID: "m", SessionID: "a1", Kind: "agent", Label: "Codex"},
			}
			c.snapToldAt(up, prompts.VoiceInstructions{Lang: "en"}, nil)

			// Start refresh #1 (captures title-1) and pause it mid-flight.
			done1 := make(chan struct{})
			go func() {
				defer close(done1)
				c.quietRefresh()
			}()
			select {
			case <-entered1:
			case <-time.After(5 * time.Second):
				t.Fatal("refresh #1 never entered hub.session")
			}

			// Start refresh #2 with newer title-2 and let it complete first.
			mu.Lock()
			curTitle = "title-2"
			mu.Unlock()
			c.quietRefresh()

			// Release stale refresh #1; it must NOT overwrite title-2 or emit a stale upstream update.
			close(release1)
			select {
			case <-done1:
			case <-time.After(5 * time.Second):
				t.Fatal("refresh #1 did not finish")
			}

			c.mu.Lock()
			gotSnap := c.snap
			c.mu.Unlock()
			if gotSnap == nil || gotSnap.Title != "title-2" {
				t.Fatalf("c.snap.Title = %v, want title-2 (stale refresh overwrote newer snapshot)", gotSnap)
			}

			up.mu.Lock()
			frames := append([]map[string]any(nil), up.frames...)
			up.mu.Unlock()
			if tc.name != "live_snap_owed" {
				if len(frames) != 1 {
					t.Fatalf("upstream received %d snapshot updates, want 1 (stale refresh leaked to upstream): %v", len(frames), frames)
				}
				raw, _ := json.Marshal(frames[0])
				if !strings.Contains(string(raw), "title-2") || strings.Contains(string(raw), "title-1") {
					t.Fatalf("upstream frame = %s, want title-2 only", raw)
				}
			}
		})
	}
}

func TestQuietRefreshAllowsEarlierSuccessWhenNewerFails(t *testing.T) {
	var sessCall atomic.Int32
	entered1 := make(chan struct{})
	release1 := make(chan struct{})

	hub := &hubClient{
		url:   "http://hub.invalid",
		token: "tok",
		http: &http.Client{
			Transport: snapRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case strings.HasPrefix(r.URL.Path, "/api/v1/sessions") && !strings.Contains(r.URL.Path, "/items"):
					n := sessCall.Add(1)
					if n == 1 {
						close(entered1)
						<-release1
						b, _ := json.Marshal(struct {
							Sessions []proto.Session `json:"sessions"`
						}{Sessions: []proto.Session{{MachineID: "m", SessionID: "a1", Status: "idle", Title: "title-1"}}})
						return snapJSONResp(http.StatusOK, string(b)), nil
					}
					return snapJSONResp(http.StatusInternalServerError, `{"error":"boom"}`), nil
				case strings.Contains(r.URL.Path, "/items"):
					return snapJSONResp(http.StatusOK, `{"items":[]}`), nil
				case r.URL.Path == "/api/v1/interactions":
					return snapJSONResp(http.StatusOK, `{"interactions":[]}`), nil
				default:
					return snapJSONResp(http.StatusNotFound, `{}`), nil
				}
			}),
		},
	}

	up := &recLink{left: -1}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &conversation{
		pl:      &Plugin{hub: hub},
		p:       &Provider{},
		ctx:     ctx,
		cancel:  cancel,
		lang:    i18n.En,
		version: 2,
		w:       pipelineWire{},
		up:      up,
		ready:   true,
		target:  &boundTarget{MachineID: "m", SessionID: "a1", Kind: "agent", Label: "Codex"},
	}
	c.snapToldAt(up, prompts.VoiceInstructions{Lang: "en"}, nil)

	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		c.quietRefresh()
	}()
	<-entered1

	// Refresh #2 fails with HTTP 500 -> returns nil, must NOT suppress refresh #1.
	c.quietRefresh()
	close(release1)
	<-done1

	c.mu.Lock()
	gotSnap := c.snap
	c.mu.Unlock()
	if gotSnap == nil || gotSnap.Title != "title-1" {
		t.Fatalf("earlier refresh suppressed by failed newer refresh: got %+v", gotSnap)
	}
}
