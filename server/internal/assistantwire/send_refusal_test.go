package assistantwire

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

type testWireRefusal struct {
	code string
	data json.RawMessage
	msg  string
}

func (e testWireRefusal) Error() string {
	if e.msg != "" {
		return e.msg
	}
	return "coded send refusal"
}

func (e testWireRefusal) WireError() (string, json.RawMessage) { return e.code, e.data }

func TestDeadTerminalRefusal(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{
			"not running with agent exited reason",
			&rpc.Error{Code: refusalCodeNotRunning, Message: "exited", Data: json.RawMessage(`{"reason":"agent_exited"}`)},
			true,
		},
		{
			"not running with directory gone reason",
			&rpc.Error{Code: refusalCodeNotRunning, Message: "working directory is gone", Data: json.RawMessage(`{"reason":"directory_gone"}`)},
			true,
		},
		{
			"not delivered with terminal finished reason",
			&rpc.Error{Code: "not_delivered", Message: "finished", Data: json.RawMessage(`{"reason":"terminal_finished"}`)},
			true,
		},
		{"terminal finished code alone", &rpc.Error{Code: "terminal_finished", Message: "send refused"}, true},
		{"legacy directory gone code alone", &rpc.Error{Code: refusalCodeNotRunningDirectoryGone, Message: "folder no longer exists"}, true},
		{"legacy agent exited code alone", &rpc.Error{Code: refusalCodeNotRunningAgentExited, Message: "agent process ended"}, true},
		{"wrapped wire refusal with legacy directory gone code", fmt.Errorf("session.send: %w", testWireRefusal{code: refusalCodeNotRunningDirectoryGone}), true},
		{
			"wrapped wire refusal with agent exited reason",
			fmt.Errorf("session.send: %w", testWireRefusal{code: refusalCodeNotRunning, data: json.RawMessage(`{"reason":"agent_exited"}`)}),
			true,
		},
		{
			"wrapped wire refusal with directory gone reason",
			fmt.Errorf("session.send: %w", testWireRefusal{code: refusalCodeNotRunning, data: json.RawMessage(`{"reason":"directory_gone"}`)}),
			true,
		},
		{"flattened directory gone text", errors.New("session.send: not_running_directory_gone"), true},
		{"directory gone text", errors.New("session.send: directory_gone"), true},
		{"flattened agent exited text", errors.New("session.send: not_running_agent_exited"), true},
		{"terminal finished text", errors.New("session.send: terminal_finished"), true},
		{"nil", nil, false},
		{
			"resume timeout reason overrides text",
			&rpc.Error{
				Code: refusalCodeNotRunning, Message: "agent_exited marker in a retryable refusal",
				Data: json.RawMessage(`{"reason":"resume_timeout"}`),
			},
			false,
		},
		{
			"engine reason",
			&rpc.Error{Code: refusalCodeNotRunning, Message: "not running in engine", Data: json.RawMessage(`{"reason":"engine"}`)},
			false,
		},
		{
			"resume timeout reason overrides directory gone text",
			&rpc.Error{
				Code: refusalCodeNotRunning, Message: "directory_gone text in retryable refusal",
				Data: json.RawMessage(`{"reason":"resume_timeout"}`),
			},
			false,
		},
		{
			"bare not running code without reason",
			&rpc.Error{Code: refusalCodeNotRunning, Message: "not_running: runtime handover timed out"},
			false,
		},
		{
			"empty reason does not make bare not running dead",
			&rpc.Error{Code: refusalCodeNotRunning, Message: "not_running: omp wait timed out", Data: json.RawMessage(`{"reason":""}`)},
			false,
		},
		{"plain handover timeout", errors.New("not_running: handover timed out"), false},
		{"herdr server not running", errors.New("server_not_running: no server"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DeadTerminalRefusal(tc.err); got != tc.want {
				t.Fatalf("DeadTerminalRefusal(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestDeadTerminalRefusalPrecedenceProperty(t *testing.T) {
	permanentCodes := map[string]bool{
		refusalReasonTerminalFinished:      true,
		refusalCodeNotRunningAgentExited:   true,
		refusalCodeNotRunningDirectoryGone: true,
	}
	permanentReasons := map[string]bool{
		refusalReasonAgentExited:      true,
		refusalReasonDirectoryGone:    true,
		refusalReasonTerminalFinished: true,
	}
	decorate := func(r *rapid.T, label, s string) string {
		if s == "" {
			return s
		}
		switch rapid.IntRange(0, 2).Draw(r, label+"_case") {
		case 1:
			s = strings.ToUpper(s)
		case 2:
			s = strings.ToUpper(s[:1]) + s[1:]
		}
		if rapid.Bool().Draw(r, label+"_ws") {
			s = " \t" + s + "\n "
		}
		return s
	}
	drawCode := func(r *rapid.T) string {
		return decorate(r, "code", rapid.SampledFrom([]string{
			"",
			refusalCodeNotRunning,
			"not_delivered",
			"dialog_open",
			refusalReasonTerminalFinished,
			refusalCodeNotRunningAgentExited,
			refusalCodeNotRunningDirectoryGone,
			rapid.StringMatching(`[a-z_]{1,24}`).Draw(r, "rand_code"),
		}).Draw(r, "code_val"))
	}
	drawReasonData := func(r *rapid.T) (json.RawMessage, string, bool) {
		switch rapid.IntRange(0, 4).Draw(r, "data_kind") {
		case 0:
			return nil, "", false
		case 1:
			return json.RawMessage(`{"reason":`), "", false
		case 2:
			return json.RawMessage(`{"reason":"   "}`), "", true
		case 3:
			raw := decorate(r, "reason", rapid.SampledFrom([]string{
				refusalReasonAgentExited,
				refusalReasonDirectoryGone,
				refusalReasonTerminalFinished,
				"resume_timeout",
				"engine",
				"handover_timeout",
				rapid.StringMatching(`[a-z_]{1,24}`).Draw(r, "rand_reason"),
			}).Draw(r, "reason_val"))
			b, err := json.Marshal(struct {
				Reason string `json:"reason"`
			}{Reason: raw})
			if err != nil {
				r.Fatal(err)
			}
			return json.RawMessage(b), strings.ToLower(strings.TrimSpace(raw)), true
		default:
			return json.RawMessage(`{"other":"value"}`), "", true
		}
	}
	drawMessage := func(r *rapid.T) string {
		prefix := rapid.SampledFrom([]string{"", "session.send: ", "localized error: "}).Draw(r, "msg_prefix")
		core := decorate(r, "msg", rapid.SampledFrom([]string{
			"handover timed out",
			"folder no longer exists",
			"not_running: temporary error",
			"agent_exited",
			"directory_gone",
			"terminal_finished",
			"not_running_agent_exited",
			"not_running_directory_gone",
			rapid.StringMatching(`[a-z0-9_ :]{0,24}`).Draw(r, "rand_msg"),
		}).Draw(r, "msg_core"))
		return prefix + core
	}

	rapid.Check(t, func(r *rapid.T) {
		code := drawCode(r)
		data, normReason, validJSON := drawReasonData(r)
		msg := drawMessage(r)
		carrier := rapid.IntRange(0, 4).Draw(r, "carrier")

		var err error
		hasWire := true
		switch carrier {
		case 0:
			err = &rpc.Error{Code: code, Message: msg, Data: data}
		case 1:
			err = fmt.Errorf("wrap: %w", &rpc.Error{Code: code, Message: msg, Data: data})
		case 2:
			err = testWireRefusal{code: code, data: data, msg: msg}
		case 3:
			err = fmt.Errorf("wrap: %w", testWireRefusal{code: code, data: data, msg: msg})
		default:
			hasWire = false
			err = errors.New(msg)
		}

		var want bool
		normCode := strings.ToLower(strings.TrimSpace(code))
		switch {
		case hasWire && permanentCodes[normCode]:
			want = true
		case hasWire && validJSON && normReason != "":
			want = permanentReasons[normReason]
		default:
			lower := strings.ToLower(err.Error())
			want = strings.Contains(lower, refusalReasonAgentExited) ||
				strings.Contains(lower, refusalReasonDirectoryGone) ||
				strings.Contains(lower, refusalReasonTerminalFinished)
		}

		if got := DeadTerminalRefusal(err); got != want {
			r.Fatalf("carrier=%d code=%q data=%s msg=%q: got %v, want %v", carrier, code, string(data), msg, got, want)
		}
	})
}
