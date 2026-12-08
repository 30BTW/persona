//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

func TestTerminalCodexAnswerQueue(t *testing.T) {
	for _, finish := range []string{"confirmed", "session ended", "unconfirmed", "interrupt"} {
		t.Run(finish, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { // retry timers use the bubble's clock
				ft, node := bubbleCardFleet(t)
				s := ft.s
				ix := proto.Interaction{
					ID: "cxq_queue", SessionID: "s1", Kind: proto.IxQuestion, Agent: "codex", CanQueueAnswer: true, CanAnswerWorking: true, CanInterruptAnswer: true,
					ToolName: "request_user_input_async", Questions: []proto.Question{{Question: "Color?"}},
					CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Minute),
				}
				node.err = &rpc.Error{Code: proto.CodexAnswerBusy, Data: json.RawMessage(`{"reason":"native_unavailable"}`)}
				listCodex(s, ix)
				h := s.fleetHandler(http.NotFoundHandler())
				post := func(answer string) (int, string) {
					req := httptest.NewRequest("POST", "/api/v1/interactions/"+ix.ID+"/resolve",
						strings.NewReader(`{"answers":{"Color?":"`+answer+`"}}`))
					req.Header.Set("Prefer", "respond-async")
					out := httptest.NewRecorder()
					h.ServeHTTP(out, req)
					return out.Code, out.Body.String()
				}
				for _, answer := range []string{"Green", "Red", "Green"} {
					if code, body := post(answer); code != http.StatusAccepted || !strings.Contains(body, `"status":"queued"`) {
						t.Fatalf("submit %s = %d %s, want queued", answer, code, body)
					}
				}
				attempts := func() int { node.mu.Lock(); defer node.mu.Unlock(); return len(node.answers) }
				waitForCondition(t, 4*time.Second, "the busy answer attempt", func() bool { return attempts() >= 1 })
				if current, ok := s.pendingIx(ix.ID); !ok || !current.AnswerState.IsQueued() || current.AnswerState.QueuedAt().IsZero() {
					t.Fatalf("question should remain pending: %+v", current)
				}
				listCodex(s) // the inventory withdrawal can race the answer receipt
				synctest.Wait()
				if current, ok := s.pendingIx(ix.ID); !ok || !current.AnswerState.IsQueued() || attempts() != 2 {
					t.Errorf("inventory withdrawal must recheck the queued question immediately: pending=%v attempts=%d", ok, attempts())
				}
				if finish == "interrupt" {
					node.mu.Lock()
					for i := 0; i < 2; i++ {
						req := httptest.NewRequest("POST", "/api/v1/interactions/"+ix.ID+"/resolve", strings.NewReader(`{"action":"interrupt_and_deliver","answers":{"Color?":"Red"}}`))
						req.Header.Set("Prefer", "respond-async")
						out := httptest.NewRecorder()
						h.ServeHTTP(out, req)
						if out.Code != http.StatusAccepted {
							t.Fatalf("interrupt action: %d %s", out.Code, out.Body.String())
						}
					}
					node.err = nil
					node.mu.Unlock()
				}
				node.mu.Lock()
				switch finish {
				case "confirmed":
					node.err = nil
				case "session ended":
					node.err = &rpc.Error{Code: proto.CodexAnswerGone}
				case "unconfirmed":
					node.err = &rpc.Error{Code: proto.AnswerUnconfirmed}
				}
				node.mu.Unlock()
				waitForCondition(t, 4*time.Second, "the queued answer delivery result", func() bool {
					current, ok := s.pendingIx(ix.ID)
					if finish == "unconfirmed" {
						return ok && current.AnswerState.IsUnconfirmed()
					}
					return !ok
				})
				if finish == "confirmed" {
					listCodex(s, ix)
					if _, ok := s.pendingIx(ix.ID); ok {
						t.Fatal("an in-flight inventory brought back a confirmed question")
					}
				}
				if finish == "unconfirmed" {
					if code, body := post("Green"); code != http.StatusConflict || !strings.Contains(body, "unconfirmed") {
						t.Fatalf("repeat after an unconfirmed write = %d %s", code, body)
					}
				}
				node.mu.Lock()
				defer node.mu.Unlock()
				if len(node.answers) != 3 {
					t.Fatalf("expected a busy probe, a recheck and a delivery attempt, got %d", len(node.answers))
				}
				interrupts := 0
				for _, req := range node.answers {
					var resolution proto.Resolution
					raw, _ := json.Marshal(req["resolution"])
					_ = json.Unmarshal(raw, &resolution)
					if resolution.Action == "interrupt_and_deliver" {
						interrupts++
					}
					res, _ := json.Marshal(req["resolution"])
					if req["wait_until_idle"] != true || req["allow_native_question"] != true || !strings.Contains(string(res), `"Color?":"Green"`) {
						t.Fatalf("the first queued answer must win: %v", req)
					}
				}
				if finish == "interrupt" && interrupts != 1 {
					t.Fatalf("interrupt deliveries=%d", interrupts)
				}
			})
		})
	}
}

func TestCodexRequeuedAnswerRestoresInterruptRecovery(t *testing.T) {
	for _, parked := range []string{screen.InputDraft, screen.DialogOpen} {
		t.Run(parked, func(t *testing.T) {
			ft, node := newCardFleet(t, false)
			s := ft.s
			ix := proto.Interaction{ID: "cxq_retry", SessionID: "s1", Kind: proto.IxQuestion, Agent: "codex", CanQueueAnswer: true, CanAnswerWorking: true, CanInterruptAnswer: true,
				ToolName: "request_user_input_async", Questions: []proto.Question{{Question: "Color?"}}, CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Minute)}
			node.err = &rpc.Error{Code: proto.CodexAnswerBusy}
			listCodex(s, ix)
			h := s.fleetHandler(http.NotFoundHandler())
			post := func(action string) {
				t.Helper()
				raw, _ := json.Marshal(proto.Resolution{Action: action, Answers: map[string]string{"Color?": "Green"}})
				req := httptest.NewRequest("POST", "/api/v1/interactions/"+ix.ID+"/resolve", strings.NewReader(string(raw)))
				req.Header.Set("Prefer", "respond-async")
				out := httptest.NewRecorder()
				h.ServeHTTP(out, req)
				if out.Code != http.StatusAccepted {
					t.Fatalf("action %q: %d %s", action, out.Code, out.Body.String())
				}
			}
			attempts := func() int { node.mu.Lock(); defer node.mu.Unlock(); return len(node.answers) }
			post("")
			waitForCondition(t, 4*time.Second, "first busy probe", func() bool { return attempts() >= 1 })
			node.mu.Lock()
			node.err = &rpc.Error{Code: parked}
			post("interrupt_and_deliver")
			node.mu.Unlock()
			waitForCondition(t, 4*time.Second, "parked interrupt", func() bool { current, ok := s.pendingIx(ix.ID); return ok && current.AnswerState.Code() == parked })
			node.mu.Lock()
			node.err = &rpc.Error{Code: proto.CodexAnswerBusy}
			node.mu.Unlock()
			before := attempts()
			post("")
			waitForCondition(t, 4*time.Second, "replacement busy probe", func() bool { return attempts() > before })
			current, ok := s.pendingIx(ix.ID)
			if !ok || !current.CanInterruptAnswer {
				t.Fatalf("replacement lost interrupt recovery: %+v", current)
			}
			node.mu.Lock()
			node.err = nil
			post("interrupt_and_deliver")
			post("interrupt_and_deliver")
			node.mu.Unlock()
			waitForCondition(t, 4*time.Second, "replacement delivered", func() bool { _, ok := s.pendingIx(ix.ID); return !ok })
			node.mu.Lock()
			defer node.mu.Unlock()
			interrupts := 0
			for _, req := range node.answers {
				raw, _ := json.Marshal(req["resolution"])
				var resolution proto.Resolution
				_ = json.Unmarshal(raw, &resolution)
				if resolution.Action == "interrupt_and_deliver" {
					interrupts++
				}
				if resolution.Answers["Color?"] != "Green" {
					t.Fatalf("changed answer: %+v", resolution)
				}
			}
			if interrupts != 2 {
				t.Fatalf("want one interrupt attempt per delivery, got %d", interrupts)
			}
		})
	}
}
