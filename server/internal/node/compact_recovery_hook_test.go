package node

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

func TestCompactRecoveryNativeHookSharesDeliveryCheckpoint(t *testing.T) {
	const sid = "11111111-2222-3333-4444-555555555555"
	for _, boundaryFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "hook first", true: "boundary first"}[boundaryFirst], func(t *testing.T) {
			n := nativeRecoveryNode(t, sid)
			if boundaryFirst {
				n.contextCompacted(sid)
			}
			in := startHook(sid)
			in.Source = "compact"
			out := n.compactRecoveryStart(t.Context(), sockRequest{Kind: "hook"}, in)
			if out == nil || out.HookSpecificOutput["additionalContext"] != "native recovery block" {
				t.Fatalf("hook output: %+v", out)
			}
			st, _ := recordtest.Get(n.state, sid)
			if st.RecoveryPending == "" {
				t.Fatal("an unwritten hook reply consumed recovery")
			}
			n.state.HookRecoveryDelivered(out.session, out.checkpoint)
			if !boundaryFirst {
				n.contextCompacted(sid)
			}
			st, _ = recordtest.Get(n.state, sid)
			if st.RecoveryPending != "" || st.RecoveryHookPending {
				t.Fatalf("native hook duplicated the boundary: %+v", st)
			}
			if block, _ := n.turnContext(sid, contextAnswer{RecoveryID: out.checkpoint, Recovery: "native recovery block"}); block != "" {
				t.Fatalf("platform input duplicated native recovery: %q", block)
			}
		})
	}
}

func TestCompactRecoveryNativeHookScopeAndTimeout(t *testing.T) {
	const sid = "11111111-2222-3333-4444-555555555555"
	release := make(chan struct{})
	n, asked := closeoutHookNode(t, func(string, json.RawMessage) (any, error) { <-release; return contextAnswer{}, nil })
	n.processes.Register(sid, "", testProc(agentexec.ProcessStart{ID: sid, Agent: "claude"}))
	recordtest.Put(n.state, sid, recordtest.Row{Launcher: "claude", Cwd: "/example"})
	in := startHook(sid)
	in.Source = "compact"
	if out := n.compactRecoveryStart(t.Context(), sockRequest{ReportOnly: true}, in); out != nil {
		t.Fatal("report-only hook received owner context")
	}
	child := in
	child.AgentID = "child"
	if out := n.compactRecoveryStart(t.Context(), sockRequest{}, child); out != nil {
		t.Fatal("subagent received parent context")
	}
	startup := in
	startup.Source = "startup"
	if out := n.compactRecoveryStart(t.Context(), sockRequest{}, startup); out != nil {
		t.Fatal("ordinary startup received recovery")
	}
	if asked.Load() != 0 {
		t.Fatal("an excluded hook contacted the manager")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if out := n.compactRecoveryStart(ctx, sockRequest{}, in); out != nil {
		t.Fatal("timed out hook returned context")
	}
	close(release)
	st, _ := recordtest.Get(n.state, sid)
	if st.RecoveryPending == "" {
		t.Fatal("timed out hook lost fallback recovery")
	}
	n.contextCompacted(sid)
	st, _ = recordtest.Get(n.state, sid)
	if st.RecoveryPending == "" || st.RecoveryHookPending {
		t.Fatal("stream boundary lost the timed-out hook checkpoint")
	}
}

func compactRecoveryHookLine(t *testing.T, sid string) []byte {
	t.Helper()
	in := startHook(sid)
	in.Source = "compact"
	input, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	line, err := json.Marshal(sockRequest{Kind: "hook", Input: input})
	if err != nil {
		t.Fatal(err)
	}
	return append(line, '\n')
}

// nativeRecoveryNode wires the standard compact SessionStart answer, process and seeded row shared by the
// direct hook and socket-delivery tests.
func nativeRecoveryNode(t *testing.T, sid string) *Node {
	t.Helper()
	n, _ := closeoutHookNode(t, func(method string, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID    string `json:"session_id"`
			RecoveryID   string `json:"recovery_id"`
			RecoveryOnly bool   `json:"recovery_only"`
		}
		if method != "assistant.context" || json.Unmarshal(raw, &p) != nil || p.SessionID != sid ||
			p.RecoveryID == "" || !p.RecoveryOnly {
			t.Errorf("request: %s %s", method, raw)
		}
		return contextAnswer{RecoveryID: p.RecoveryID, Recovery: "native recovery block"}, nil
	})
	n.processes.Register(sid, "", testProc(agentexec.ProcessStart{ID: agentexec.SessionID(sid), Agent: "claude"}))
	recordtest.Put(n.state, sid, recordtest.Row{Launcher: "claude", Cwd: "/example"})
	return n
}

// The recovery number is consumed only after the reply bytes are written to the socket.
func TestCompactRecoveryHookReceiptAfterSocketWrite(t *testing.T) {
	const sid = "33333333-4444-5555-6666-777777777777"
	for _, failWrite := range []bool{false, true} {
		name := "successful write consumes"
		if failWrite {
			name = "failed write keeps"
		}
		t.Run(name, func(t *testing.T) {
			n := nativeRecoveryNode(t, sid)
			server, client := net.Pipe()
			done := make(chan struct{})
			go func() { defer close(done); n.serveSock(t.Context(), server) }()
			if _, err := client.Write(compactRecoveryHookLine(t, sid)); err != nil {
				t.Fatal(err)
			}
			if failWrite {
				_ = client.Close()
				<-done
				st, _ := recordtest.Get(n.state, sid)
				if st.RecoveryPending == "" {
					t.Fatal("recovery consumed when the socket write failed")
				}
				return
			}
			// One byte unblocks the writer only partially; the receipt must wait for the rest.
			one := make([]byte, 1)
			if _, err := client.Read(one); err != nil {
				t.Fatal(err)
			}
			if st, _ := recordtest.Get(n.state, sid); st.RecoveryPending == "" {
				t.Fatal("recovery consumed before the full reply was written")
			}
			_, _ = io.ReadAll(client)
			<-done
			if st, _ := recordtest.Get(n.state, sid); st.RecoveryPending != "" {
				t.Fatal("recovery survived a written reply")
			}
		})
	}
}
