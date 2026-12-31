//go:build !node_shard || node_assistant

package node

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// #4669: a Claude assistant turn that failed is the session's turn error, so the apps show it failed and the push
// says so: a result flagged is_error, or one whose whole answer is an auth error line. A reply, an interrupt and a
// new turn are not.
func TestAssistantTurnFailureFromResult(t *testing.T) {
	cases := []struct {
		name, line, text, kind string
	}{
		{"auth error flagged is_error", `{"type":"result","subtype":"success","is_error":true,"result":"Invalid API key · Fix external API key"}`,
			"Invalid API key · Fix external API key", proto.TurnErrorUser},
		{"auth error only, not flagged", `{"type":"result","subtype":"success","is_error":false,"result":"Invalid API key · Fix external API key"}`,
			"Invalid API key · Fix external API key", proto.TurnErrorUser},
		{"upstream error flagged is_error", `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 401 bad credentials sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`,
			"API Error: 401", ""},
		{"request too large flagged is_error", `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"Request too large (max 32MB). Accumulated images and attachments in the conversation pushed the request over the limit."}`,
			"Request too large (max 32MB).", proto.TurnErrorUser},
		{"request too large unflagged", `{"type":"result","subtype":"success","is_error":false,"result":"Request too large (max 32MB). Accumulated images and attachments in the conversation pushed the request over the limit."}`,
			"Request too large (max 32MB).", proto.TurnErrorUser},
		{"image removed error", `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: an image in the conversation could not be processed and was removed. Please try again."}`,
			"API Error: an image in the conversation could not be processed and was removed.", proto.TurnErrorUser},
		{"many-image dimension error", `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 400 At least one of the image dimensions exceed max allowed size for many-image requests: 2000 pixels"}`,
			"API Error: 400 At least one of the image dimensions exceed max allowed size for many-image requests: 2000 pixels", proto.TurnErrorUser},
		{"an ordinary reply", `{"type":"result","subtype":"success","is_error":false,"result":"Done: the build passes."}`, "", ""},
		{"a reply mentioning request too large", `{"type":"result","subtype":"success","is_error":false,"result":"I investigated the Request too large error and reduced the image sizes."}`, "", ""},
		{"a reply that talks about a key", `{"type":"result","subtype":"success","is_error":false,"result":"I rotated the invalid API key.\nThe deploy works again."}`, "", ""},
		{"an interrupt", `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"[Request interrupted by user]"}`, "", ""},
		{"is_error with no words", `{"type":"result","subtype":"error_during_execution","is_error":true,"result":""}`, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n := assistantNode(t)
			p := testProcAt(agentexec.ProcessStart{ID: "11111111-2222-3333-4444-555555555555"}, agentexec.ProcessRun{Busy: true}, modelExecution{})
			n.readAssistant(p, strings.NewReader(`{"type":"stream_event","event":{"type":"message_start"}}`+"\n"+c.line+"\n"))
			text, kind := p.LastState().TurnErr.Text, string(p.LastState().TurnErr.Kind)
			if c.text == "" {
				if text != "" {
					t.Fatalf("turn error = %q, want none", text)
				}
				return
			}
			if !strings.HasPrefix(text, c.text) || kind != c.kind {
				t.Fatalf("turn error = %q (%q), want %q… (%q)", text, kind, c.text, c.kind)
			}
			if strings.Contains(text, "sk-ant-") {
				t.Fatalf("turn error keeps a key: %q", text)
			}
			// The next turn starts clean.
			n.readAssistant(p, strings.NewReader(`{"type":"stream_event","event":{"type":"message_start"}}`+"\n"))
			if p.LastState().TurnErr.Text != "" {
				t.Fatalf("a new turn kept the last one's error %q", p.LastState().TurnErr.Text)
			}
		})
	}
}

// printedError has a process print line on stderr and end.
func printedError(line string) func(*nodeassistant.Process) {
	return func(p *nodeassistant.Process) {
		p.WatchedOn(nil, nil, false)
		p.WatchStderr(func(string, ...any) {}, io.NopCloser(strings.NewReader(line+"\n")))
	}
}

func TestAssistantUnexpectedExitErrorLifecycle(t *testing.T) {
	t.Run("unexpected busy exit with stderr surfaces and clears on new turn or reply", func(t *testing.T) {
		n := assistantNode(t)
		p := testProcAt(agentexec.ProcessStart{ID: "11111111-2222-3333-4444-555555555555"}, agentexec.ProcessRun{Busy: true}, modelExecution{}, printedError("fatal error: out of memory"))
		n.recordAssistantExitError(p.ID(), p, errors.New("exit status 137"))

		s := proto.Session{SessionID: p.ID(), Status: proto.StatusIdle}
		n.decorateIn(&s, nil)
		if !strings.Contains(s.TurnError, "fatal error: out of memory") || s.TurnErrorKind != "" {
			t.Fatalf("unexpected exit decorate = %q (%q)", s.TurnError, s.TurnErrorKind)
		}

		working := proto.Session{SessionID: p.ID(), Status: proto.StatusWorking}
		n.decorateIn(&working, nil)
		if working.TurnError != "" {
			t.Fatalf("working session kept exit error: %q", working.TurnError)
		}
		after := proto.Session{SessionID: p.ID(), Status: proto.StatusIdle}
		n.decorateIn(&after, nil)
		if after.TurnError != "" {
			t.Fatalf("exit error survived working state: %q", after.TurnError)
		}
	})

	t.Run("auth error stderr tail sets user turn error kind", func(t *testing.T) {
		n := assistantNode(t)
		p := testProcAt(agentexec.ProcessStart{ID: "77777777-2222-3333-4444-555555555555"}, agentexec.ProcessRun{Busy: true}, modelExecution{}, printedError("Invalid API key · Fix external API key"))
		n.recordAssistantExitError(p.ID(), p, errors.New("exit status 1"))
		s := proto.Session{SessionID: p.ID(), Status: proto.StatusIdle}
		n.decorateIn(&s, nil)
		if !strings.Contains(s.TurnError, "Invalid API key") || s.TurnErrorKind != proto.TurnErrorUser {
			t.Fatalf("auth stderr exit = %q (%q)", s.TurnError, s.TurnErrorKind)
		}
	})

	t.Run("unreadable stdout sets user turn error", func(t *testing.T) {
		n := assistantNode(t)
		p := testProcAt(agentexec.ProcessStart{ID: "22222222-2222-3333-4444-555555555555"}, agentexec.ProcessRun{Busy: true}, modelExecution{})
		p.Read(n, iotest.ErrReader(errors.New("bufio.Scanner: token too long https://gateway.example.com/secret?token=abc")))
		n.recordAssistantExitError(p.ID(), p, nil)

		s := proto.Session{SessionID: p.ID(), Status: proto.StatusIdle}
		n.decorateIn(&s, nil)
		if !strings.Contains(s.TurnError, "unreadable output") || s.TurnErrorKind != proto.TurnErrorUser {
			t.Fatalf("unread exit = %q (%q)", s.TurnError, s.TurnErrorKind)
		}
		if strings.Contains(s.TurnError, "gateway.example.com") {
			t.Fatalf("unread exit leaked URL: %q", s.TurnError)
		}
	})

	t.Run("newer transcript reply clears retained exit error", func(t *testing.T) {
		n := assistantNode(t)
		for _, initialRev := range []int64{0, 100} {
			id := fmt.Sprintf("33333333-2222-3333-4444-%012d", initialRev)
			n.mu.Lock()
			if n.exitErrors == nil {
				n.exitErrors = map[string]assistantExitError{}
			}
			n.exitErrors[id] = assistantExitError{text: "Assistant process exited unexpectedly", kind: proto.TurnErrorTransient, rev: initialRev, lastText: "old"}
			n.mu.Unlock()
			s := proto.Session{SessionID: id, Status: proto.StatusIdle, Rev: initialRev + 40, LastText: "new reply"}
			n.decorateIn(&s, nil)
			if s.TurnError != "" {
				t.Fatalf("initialRev=%d: newer reply did not clear exit error: %q", initialRev, s.TurnError)
			}
		}
	})

	t.Run("normal idle exit or intentional stop leaves no error", func(t *testing.T) {
		n := assistantNode(t)
		idle := testProc(agentexec.ProcessStart{ID: "44444444-2222-3333-4444-555555555555"})
		n.recordAssistantExitError(idle.ID(), idle, errors.New("exit status 1"))

		stopped := testProcAt(agentexec.ProcessStart{ID: "55555555-2222-3333-4444-555555555555"}, agentexec.ProcessRun{Busy: true}, modelExecution{})
		stopped.Stop()
		n.recordAssistantExitError(stopped.ID(), stopped, errors.New("signal: killed"))

		reasoned := testProcAt(agentexec.ProcessStart{ID: "66666666-2222-3333-4444-555555555555"}, agentexec.ProcessRun{Busy: true}, modelExecution{}, func(p *nodeassistant.Process) { p.StoppedBecause("start_timeout") })
		n.recordAssistantExitError(reasoned.ID(), reasoned, errors.New("signal: killed"))

		interrupted := testProcAt(agentexec.ProcessStart{ID: "88888888-2222-3333-4444-555555555555"}, agentexec.ProcessRun{Busy: true, Interrupted: true}, modelExecution{})
		n.recordAssistantExitError(interrupted.ID(), interrupted, errors.New("exit status 1"))

		replaced := testProcAt(agentexec.ProcessStart{ID: "99999999-2222-3333-4444-555555555555"}, agentexec.ProcessRun{Busy: true}, modelExecution{})
		n.mu.Lock()
		n.processes.Register(replaced.ID(), "", testProc(agentexec.ProcessStart{ID: agentexec.SessionID(replaced.ID())}))
		n.mu.Unlock()
		n.recordAssistantExitError(replaced.ID(), replaced, errors.New("exit status 1"))

		for _, id := range []string{idle.ID(), stopped.ID(), reasoned.ID(), interrupted.ID(), replaced.ID()} {
			s := proto.Session{SessionID: id, Status: proto.StatusIdle}
			n.decorateIn(&s, nil)
			if s.TurnError != "" {
				t.Fatalf("session %s unexpectedly got exit error: %q", id, s.TurnError)
			}
		}
	})

	t.Run("task execution offline exit classifies transient failure as user", func(t *testing.T) {
		n := assistantNode(t)
		id := "aaaaaaaa-2222-3333-4444-555555555555"
		recordtest.Put(n.state, id, recordtest.Row{Cwd: "/tmp/task", Launcher: "claude", TaskExecution: true})
		p := testProcAt(agentexec.ProcessStart{ID: agentexec.SessionID(id)}, agentexec.ProcessRun{Busy: true}, modelExecution{}, printedError("503 Service Unavailable"))
		n.recordAssistantExitError(id, p, errors.New("exit status 1"))
		s := proto.Session{SessionID: id, Status: proto.StatusOffline}
		n.decorateIn(&s, nil)
		if !strings.Contains(s.TurnError, "503 Service Unavailable") || s.TurnErrorKind != proto.TurnErrorUser {
			t.Fatalf("task execution offline decorate = %q (%q)", s.TurnError, s.TurnErrorKind)
		}
	})

	t.Run("context overflow stderr tail sets user turn error kind", func(t *testing.T) {
		n := assistantNode(t)
		id := "77777777-2222-3333-4444-555555555556"
		p := testProcAt(agentexec.ProcessStart{ID: agentexec.SessionID(id)}, agentexec.ProcessRun{Busy: true}, modelExecution{}, printedError(overflowFixtureText))
		n.recordAssistantExitError(id, p, errors.New("exit status 1"))
		s := proto.Session{SessionID: id, Status: proto.StatusIdle}
		n.decorateIn(&s, nil)
		if !strings.Contains(s.TurnError, "1202961") || s.TurnErrorKind != proto.TurnErrorUser {
			t.Fatalf("context stderr exit decorate = %q (%q)", s.TurnError, s.TurnErrorKind)
		}
	})
}

// The Antigravity pane classifier mirrors the Claude node classification: context overflow is a user error, while
// a 503 stays transient.

// Two processes of a conversation crashed, one after the other. What the first says late, which is read only now, is not
// the conversation's any more: why the second one ended stays.
func TestALateLineOfAnEarlierCrashKeepsTheLaterExitError(t *testing.T) {
	n := assistantNode(t)
	first, second := testProc(agentexec.ProcessStart{ID: "conv", Agent: "claude"}), testProc(agentexec.ProcessStart{ID: "conv", Agent: "claude"})
	for _, p := range []*nodeassistant.Process{first, second} {
		p.WatchedOn(nil, nil, false)
		n.publishSession(p)
		p.WaitedFor()
		n.AssistantExited(p, nil)
	}
	n.exitErrors = map[string]assistantExitError{"conv": {text: "why the second ended"}}
	n.readAssistant(first, strings.NewReader(`{"type":"result","subtype":"success"}`))
	if got := n.exitErrors["conv"].text; got != "why the second ended" {
		t.Fatalf("the exit error became %q", got)
	}
	n.readAssistant(second, strings.NewReader(`{"type":"result","subtype":"success"}`))
	if got := n.exitErrors["conv"].text; got != "" {
		t.Fatalf("the process's own turn went on, and its exit error stays: %q", got)
	}
}
