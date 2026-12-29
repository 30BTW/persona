package voice

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type tier1RoundTripFunc func(*http.Request) (*http.Response, error)

func (f tier1RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func tier1JSONResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestTier1AutoResolveQueueProgressProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nCards := rapid.IntRange(1, 8).Draw(rt, "nCards")
		type spec struct {
			id      string
			isTier1 bool
			outcome int // 0=ok, 1=503 fail, 2=409 input_draft, 3=410 gone
		}
		specs := make([]spec, nCards)
		for i := range nCards {
			specs[i] = spec{
				id:      fmt.Sprintf("card_%d", i),
				isTier1: rapid.Bool().Draw(rt, fmt.Sprintf("tier1_%d", i)),
				outcome: rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("outcome_%d", i)),
			}
		}

		var mu sync.Mutex
		pending := map[string]proto.Interaction{}
		outcomeByID := map[string]int{}
		attempts := map[string]int{}
		baseTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		for i, sp := range specs {
			outcomeByID[sp.id] = sp.outcome
			var ix proto.Interaction
			if sp.isTier1 {
				ix = proto.Interaction{
					ID:        sp.id,
					MachineID: "m",
					SessionID: "a1",
					Kind:      proto.IxPermission,
					ToolName:  "Read",
					ToolInput: json.RawMessage(`{"file_path":"server/main.go"}`),
					CreatedAt: baseTime.Add(time.Duration(i) * time.Second),
				}
			} else {
				ix = dbQuestion(sp.id, "a1")
				ix.CreatedAt = baseTime.Add(time.Duration(i) * time.Second)
			}
			pending[sp.id] = ix
		}

		hub := &hubClient{
			url:   "http://hub.invalid",
			token: "tok",
			http: &http.Client{
				Transport: tier1RoundTripFunc(func(r *http.Request) (*http.Response, error) {
					mu.Lock()
					defer mu.Unlock()
					if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/interactions") {
						list := make([]proto.Interaction, 0, len(pending))
						for _, ix := range pending {
							list = append(list, ix)
						}
						b, _ := json.Marshal(struct {
							Interactions []proto.Interaction `json:"interactions"`
						}{Interactions: list})
						return tier1JSONResponse(http.StatusOK, string(b)), nil
					}
					if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/interactions/") && strings.HasSuffix(r.URL.Path, "/resolve") {
						trimmed := strings.TrimSuffix(r.URL.Path, "/resolve")
						id := trimmed[strings.LastIndex(trimmed, "/")+1:]
						attempts[id]++
						switch outcomeByID[id] {
						case 0:
							delete(pending, id)
							return tier1JSONResponse(http.StatusOK, `{"ok":true,"status":"resolved"}`), nil
						case 1:
							return tier1JSONResponse(http.StatusServiceUnavailable, `{"error":"assistant offline","code":"assistant_offline"}`), nil
						case 2:
							return tier1JSONResponse(http.StatusConflict, `{"error":"unsent draft","code":"input_draft"}`), nil
						default:
							delete(pending, id)
							return tier1JSONResponse(http.StatusGone, `{"error":"no longer pending"}`), nil
						}
					}
					return tier1JSONResponse(http.StatusNotFound, `{"error":"not found"}`), nil
				}),
			},
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		c := &conversation{
			pl:           &Plugin{hub: hub},
			p:            &Provider{},
			ctx:          ctx,
			cancel:       cancel,
			out:          make(chan outFrame, 128),
			lang:         i18n.En,
			version:      2,
			outboundCall: &outboundCallState{packet: &outboundCallPacket{Call: "call_prop"}},
			target:       &boundTarget{MachineID: "m", SessionID: "a1"},
		}
		// Mark owner as having spoken so Tier-1 permissions auto-resolve directly.
		c.userText("go ahead", true, true, baseTime)
		tr := &tracker{c: c, ops: make(chan func(), 32), every: time.Hour}
		k := newAsker(tr, true)
		k.armed, k.v2, k.target = true, true, linkKey{"m", "a1"}
		tr.asks = k

		// Poll all cards into the queue and start processing.
		k.look(ctx)

		reachedQuestions := map[string]bool{}
		for step := 0; step < nCards*4+4; step++ {
			if k.cur == nil {
				break
			}
			cur := k.cur
			if cur.resolving {
				select {
				case fn := <-tr.ops:
					fn()
				case <-time.After(2 * time.Second):
					rt.Fatalf("timed out waiting for auto-resolve op for %s", cur.ix.ID)
				}
				continue
			}
			// If k.cur is non-nil and not resolving, it MUST be a non-Tier-1 question card!
			if cur.ix.Kind == proto.IxPermission {
				rt.Fatalf("deadlock: auto-resolved Tier-1 card %s remained stuck in k.cur after resolve finished", cur.ix.ID)
			}
			reachedQuestions[cur.ix.ID] = true
			// Release the question card cleanly (simulating user/screen completion) so queue advances.
			mu.Lock()
			delete(pending, cur.ix.ID)
			mu.Unlock()
			k.end(askAnswered, byVoice, false)
			k.next()
		}

		if k.cur != nil {
			rt.Fatalf("asker ended with non-nil k.cur=%s (resolving=%v)", k.cur.ix.ID, k.cur.resolving)
		}
		for _, sp := range specs {
			if !sp.isTier1 && !reachedQuestions[sp.id] {
				rt.Fatalf("queued question %s never became active", sp.id)
			}
			if sp.isTier1 && attempts[sp.id] != 1 {
				rt.Fatalf("Tier-1 card %s resolve attempts = %d, want 1", sp.id, attempts[sp.id])
			}
		}

		// Subsequent poll while failed Tier-1 cards remain pending must NOT re-attempt them.
		k.look(ctx)
		if k.cur != nil {
			rt.Fatalf("re-poll re-queued already-seen failed Tier-1 card %s", k.cur.ix.ID)
		}
		for _, sp := range specs {
			if sp.isTier1 && attempts[sp.id] != 1 {
				rt.Fatalf("Tier-1 card %s re-attempted after subsequent look: attempts=%d", sp.id, attempts[sp.id])
			}
		}
	})
}
