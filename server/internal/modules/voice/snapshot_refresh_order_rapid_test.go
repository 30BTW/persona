package voice

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

var snapSeqTitleRE = regexp.MustCompile(`snap-seq-([0-9]+)`)

func TestQuietRefreshStaleOrderProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(2, 6).Draw(rt, "n")
		wireKind := rapid.IntRange(0, 2).Draw(rt, "wireKind")
		fails := make([]bool, n)
		for i := range n {
			fails[i] = rapid.Bool().Draw(rt, fmt.Sprintf("fail_%d", i))
		}
		// Draw a permutation of 0..n-1 for completion order.
		order := make([]int, n)
		for i := range n {
			order[i] = i
		}
		for i := n - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, fmt.Sprintf("swap_%d", i))
			order[i], order[j] = order[j], order[i]
		}

		entered := make([]chan struct{}, n)
		release := make([]chan struct{}, n)
		done := make([]chan struct{}, n)
		for i := range n {
			entered[i] = make(chan struct{})
			release[i] = make(chan struct{})
			done[i] = make(chan struct{})
		}

		var nextIdx atomic.Int32
		hub := &hubClient{
			url:   "http://hub.invalid",
			token: "tok",
			http: &http.Client{
				Transport: snapRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					switch {
					case strings.HasPrefix(r.URL.Path, "/api/v1/sessions") && !strings.Contains(r.URL.Path, "/items"):
						idx := int(nextIdx.Add(1)) - 1
						close(entered[idx])
						select {
						case <-release[idx]:
						case <-r.Context().Done():
							return nil, r.Context().Err()
						}
						if fails[idx] {
							return snapJSONResp(http.StatusInternalServerError, `{"error":"fail"}`), nil
						}
						title := fmt.Sprintf("snap-seq-%d", idx+1)
						b, _ := json.Marshal(struct {
							Sessions []proto.Session `json:"sessions"`
						}{Sessions: []proto.Session{{MachineID: "m", SessionID: "a1", Status: "idle", Title: title}}})
						return snapJSONResp(http.StatusOK, string(b)), nil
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

		var w wire
		switch wireKind {
		case 0:
			w = realtimeWire{}
		case 1:
			w = pipelineWire{}
		default:
			w = liveWire{}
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
			w:       w,
			up:      up,
			ready:   true,
			target:  &boundTarget{MachineID: "m", SessionID: "a1", Kind: "agent", Label: "Codex"},
		}
		c.snapToldAt(up, prompts.VoiceInstructions{Lang: "en"}, nil)

		// Launch each quietRefresh sequentially so start order strictly equals 0..n-1.
		for i := range n {
			idx := i
			go func() {
				defer close(done[idx])
				c.quietRefresh()
			}()
			select {
			case <-entered[idx]:
			case <-time.After(2 * time.Second):
				rt.Fatalf("refresh %d never entered hub.session", idx)
			}
		}

		// Release them one by one in the drawn completion permutation and wait for each to finish.
		for _, idx := range order {
			close(release[idx])
			select {
			case <-done[idx]:
			case <-time.After(2 * time.Second):
				rt.Fatalf("refresh %d did not finish", idx)
			}
		}

		wantHighest := 0
		for i := range n {
			if !fails[i] {
				wantHighest = i + 1
			}
		}

		c.mu.Lock()
		gotSnap := c.snap
		c.mu.Unlock()
		if wantHighest == 0 {
			if gotSnap != nil {
				rt.Fatalf("all refreshes failed, yet c.snap = %+v", gotSnap)
			}
		} else {
			wantTitle := fmt.Sprintf("snap-seq-%d", wantHighest)
			if gotSnap == nil || gotSnap.Title != wantTitle {
				rt.Fatalf("order=%v fails=%v: c.snap = %+v, want Title=%q", order, fails, gotSnap, wantTitle)
			}
		}

		// Every emitted upstream frame must have strictly monotonic snap-seq numbers (never regress).
		if wireKind != 2 {
			up.mu.Lock()
			frames := append([]map[string]any(nil), up.frames...)
			up.mu.Unlock()
			lastSeen := 0
			for i, f := range frames {
				raw, _ := json.Marshal(f)
				m := snapSeqTitleRE.FindStringSubmatch(string(raw))
				if len(m) != 2 {
					rt.Fatalf("frame[%d] missing snap-seq marker: %s", i, raw)
				}
				v, _ := strconv.Atoi(m[1])
				if v <= lastSeen {
					rt.Fatalf("order=%v fails=%v: upstream snapshot regressed at frame[%d]: got %d after %d", order, fails, i, v, lastSeen)
				}
				lastSeen = v
			}
			if lastSeen != wantHighest {
				rt.Fatalf("order=%v fails=%v: last upstream snapshot = %d, want %d", order, fails, lastSeen, wantHighest)
			}
		}
	})
}
