package codexqtest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

func postArchiveHTTP(h http.Handler, machine, session, query string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+machine+"/"+session+"/archive"+query, nil)
	req.Header.Set(assistantwire.RoleHeader, "full")
	h.ServeHTTP(w, req)
	return w
}

// CheckForceArchiveDeadlock drives the real assistant manager through the #47087 deadlock:
// a resting Codex session with a residual composer draft and a pending cxq_ question card where
// answering fails with input_draft and plain archive?close=1 refuses agent_busy, verifying that
// archive?force=1 closes the terminal via session.close(force=true), cancels/clears the cxq_ card,
// unblocks task settlement, persists across restart, and never bypasses working/terminal-only/refused-close guards.
func CheckForceArchiveDeadlock(t *testing.T, boot func(*testing.T) func(*Node) SkipFleet) {
	t.Run("draft-blocked skippable cxq_ force archive closes, cancels card, and unblocks settle", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			start := boot(t)
			node := NewNode()
			defer node.Close()
			fleet := start(node)
			defer fleet.Stop()
			stop, err := fleet.Manager.sweeping(t)
			if err != nil {
				t.Fatal(err)
			}
			defer stop()

			row := proto.Session{
				MachineID: overMachine, SessionID: overSession, Agent: "codex",
				Status: proto.StatusIdle, PaneID: "herdr-core:t1",
				UpdatedAt: time.Now().UTC().Add(-time.Hour),
			}
			fleet.Manager.sessions(overMachine, row)
			ix := overQuestion("cxq_draft_deadlock", "call_draft_deadlock")
			fleet.List(proto.CodexInteractions{
				Interactions:       []proto.Interaction{ix},
				NativeEvidence:     true,
				SkippableQuestions: []proto.CodexQuestionID{proto.CodexQuestionID(ix.ID)},
			})
			synctest.Wait()

			// Answering fails with input_draft and keeps the cxq_ card pending.
			PostQueuedAnswer(t, fleet.HTTP, ix.ID, "Green", "", http.StatusAccepted)
			synctest.Wait()
			node.Settle(&rpc.Error{Code: screen.InputDraft, Message: "composer has an unsent draft"})
			synctest.Wait()
			gotIx, pending := fleet.Pending(ix.ID)
			if !pending || gotIx.AnswerState.Code() != screen.InputDraft {
				t.Fatalf("after input_draft: pending=%v code=%q, want pending input_draft", pending, gotIx.AnswerState.Code())
			}

			// Before force archive, plain archive?close=1 is refused and task settlement is vetoed by needs_you.
			if w := postArchiveHTTP(fleet.HTTP, overMachine, overSession, "?close=1"); w.Code != http.StatusConflict {
				t.Fatalf("plain archive?close=1 = %d %s, want 409", w.Code, w.Body.String())
			}
			stuckRow := row
			stuckRow.State, stuckRow.PendingInteractions = proto.StateNeedsYou, 1
			if taskapp.AgentSettled(stuckRow, false, time.Time{}, false) {
				t.Fatal("stuck row with pending cxq_ card unexpectedly settled before force archive")
			}

			// Force archive closes through session.close(force=true, interaction_id=cxq_...) and cancels the card.
			if w := postArchiveHTTP(fleet.HTTP, overMachine, overSession, "?force=1"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"closed":true`) {
				t.Fatalf("archive?force=1 = %d %s, want 200 closed:true", w.Code, w.Body.String())
			}
			synctest.Wait()

			closes := node.CloseCalls()
			if len(closes) != 1 {
				t.Fatalf("session.close calls = %d, want 1", len(closes))
			}
			var cp struct {
				SessionID     string `json:"session_id"`
				Force         bool   `json:"force"`
				InteractionID string `json:"interaction_id"`
			}
			if err := json.Unmarshal(closes[0], &cp); err != nil || !cp.Force || cp.SessionID != overSession || cp.InteractionID != ix.ID {
				t.Fatalf("session.close params = %s, want force=true session=%s interaction_id=%s", closes[0], overSession, ix.ID)
			}
			if _, stillPending := fleet.Pending(ix.ID); stillPending {
				t.Fatal("force archive left cxq_ card pending")
			}
			status, kept, err := fleet.Outcome(t.Context(), ix.ID)
			if err != nil || status != "cancelled" || kept == nil || !kept.Cancel || len(kept.Answers) != 0 {
				t.Fatalf("stored outcome = (%q, %+v, %v), want cancelled with Cancel=true and no answers", status, kept, err)
			}

			// Once the cxq_ card is cleared and the session settles to idle/done without pending cards, task settlement passes.
			clearedRow := row
			clearedRow.State, clearedRow.PendingInteractions = proto.StateIdle, 0
			if !taskapp.AgentSettled(clearedRow, false, time.Time{}, false) {
				t.Fatal("settled check still blocked after cxq_ card cleared")
			}

			// Restarting the manager on the same store keeps the card ended and absent from the reconnect snapshot.
			stop()
			fleet.Stop()
			node2 := NewNode()
			defer node2.Close()
			fleet2 := start(node2)
			defer fleet2.Stop()
			stop2, err := fleet2.Manager.sweeping(t)
			if err != nil {
				t.Fatal(err)
			}
			defer stop2()
			fleet2.Manager.sessions(overMachine, row)
			synctest.Wait()
			if _, stillPending := fleet2.Pending(ix.ID); stillPending {
				t.Fatal("restarted manager reopened force-cancelled cxq_ card")
			}
			for _, card := range fleet2.Manager.snapshot(t.Context()) {
				if card.ID == ix.ID {
					t.Fatal("reconnect snapshot still contains force-cancelled cxq_ card")
				}
			}
		})
	})

	t.Run("non-skippable draft-blocked cxq_ and queued-on-draft cxq_ both clear cleanly", func(t *testing.T) {
		for _, mode := range []string{"input_draft_unskippable", "queued_waiting_draft"} {
			t.Run(mode, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					node := NewNode()
					defer node.Close()
					fleet := boot(t)(node)
					defer fleet.Stop()
					stop, err := fleet.Manager.sweeping(t)
					if err != nil {
						t.Fatal(err)
					}
					defer stop()

					row := proto.Session{
						MachineID: overMachine, SessionID: overSession, Agent: "codex",
						Status: proto.StatusDone, PaneID: "herdr-core:t1",
						UpdatedAt: time.Now().UTC().Add(-time.Hour),
					}
					fleet.Manager.sessions(overMachine, row)
					ix := overQuestion("cxq_"+mode, "call_"+mode)
					// Omit SkippableQuestions so CanCancel stays false.
					fleet.List(proto.CodexInteractions{Interactions: []proto.Interaction{ix}, NativeEvidence: true})
					synctest.Wait()

					PostQueuedAnswer(t, fleet.HTTP, ix.ID, "Green", "", http.StatusAccepted)
					synctest.Wait()
					if mode == "input_draft_unskippable" {
						node.Settle(&rpc.Error{Code: screen.InputDraft, Message: "draft"})
					} else {
						node.Settle(&rpc.Error{Code: proto.CodexAnswerBusy, Data: json.RawMessage(`{"reason":"draft"}`)})
					}
					synctest.Wait()

					if mode == "input_draft_unskippable" {
						// For unskippable non-queued cards, CancelCapturedConfirmations sends Dismiss to codex.answer;
						// settle that post-close RPC as CodexAnswerGone just as a closed node responds.
						done := make(chan struct{})
						defer close(done)
						go node.SettleOrDone(&rpc.Error{Code: proto.CodexAnswerGone, Message: "closed"}, done)
					}
					if w := postArchiveHTTP(fleet.HTTP, overMachine, overSession, "?force=1"); w.Code != http.StatusOK {
						t.Fatalf("%s archive?force=1 = %d %s, want 200", mode, w.Code, w.Body.String())
					}
					synctest.Wait()
					if _, stillPending := fleet.Pending(ix.ID); stillPending {
						t.Fatalf("%s left cxq_ card pending after force archive", mode)
					}
					status, _, err := fleet.Outcome(t.Context(), ix.ID)
					if err != nil || (status != "cancelled" && status != "dismissed") {
						t.Fatalf("%s outcome = (%q, %v), want cancelled or dismissed", mode, status, err)
					}
				})
			})
		}
	})

	t.Run("preserves working, terminal-only, and node-refused safety boundaries", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			status       string
			terminalOnly bool
			closeErr     error
			wantCloses   int
		}{
			{name: "working codex refused", status: proto.StatusWorking, wantCloses: 0},
			{name: "terminal-only codex question refused", status: proto.StatusIdle, terminalOnly: true, wantCloses: 0},
			{name: "node refuses unobstructed composer rolls back", status: proto.StatusIdle, closeErr: &rpc.Error{Code: "agent_busy", Message: "the Agent is no longer waiting for confirmation"}, wantCloses: 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					node := NewNode()
					defer node.Close()
					if tc.closeErr != nil {
						node.SetCloseErr(tc.closeErr)
					}
					fleet := boot(t)(node)
					defer fleet.Stop()
					stop, err := fleet.Manager.sweeping(t)
					if err != nil {
						t.Fatal(err)
					}
					defer stop()

					row := proto.Session{
						MachineID: overMachine, SessionID: overSession, Agent: "codex",
						Status: tc.status, PaneID: "herdr-core:t1",
						UpdatedAt: time.Now().UTC().Add(-time.Hour),
					}
					fleet.Manager.sessions(overMachine, row)
					ix := overQuestion(fmt.Sprintf("cxq_guard_%s", strings.ReplaceAll(tc.name, " ", "_")), "call_guard")
					ix.TerminalOnly = tc.terminalOnly
					fleet.List(proto.CodexInteractions{
						Interactions:       []proto.Interaction{ix},
						NativeEvidence:     true,
						SkippableQuestions: []proto.CodexQuestionID{proto.CodexQuestionID(ix.ID)},
					})
					synctest.Wait()

					w := postArchiveHTTP(fleet.HTTP, overMachine, overSession, "?force=1")
					if w.Code == http.StatusOK {
						t.Fatalf("%s unexpectedly succeeded: %s", tc.name, w.Body.String())
					}
					synctest.Wait()
					if got := len(node.CloseCalls()); got != tc.wantCloses {
						t.Fatalf("%s close calls = %d, want %d", tc.name, got, tc.wantCloses)
					}
					if _, stillPending := fleet.Pending(ix.ID); !stillPending {
						t.Fatalf("%s removed pending cxq_ card despite refusal", tc.name)
					}
				})
			})
		}
	})
}
