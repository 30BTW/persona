package assistantwire

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	refusalCodeNotRunning         = "not_running"
	refusalReasonAgentExited      = "agent_exited"
	refusalReasonTerminalFinished = "terminal_finished"
)

type wireRefusalError interface {
	WireError() (string, json.RawMessage)
}

// DeadTerminalRefusal reports whether a node send was refused because the session's agent or terminal is gone.
// Replaying the same message cannot bring that agent back, so wake delivery must stop instead of scheduling another
// retry. The structured code and data.reason are authoritative: rpc.Error.Error carries only the human message, and
// an older peer or an intervening bus wrapper may leave just the stable code in the text.
func DeadTerminalRefusal(err error) bool {
	if err == nil {
		return false
	}
	code, data := "", json.RawMessage(nil)
	var re *rpc.Error
	if errors.As(err, &re) && re != nil {
		code, data = re.Code, re.Data
	} else {
		var we wireRefusalError
		if errors.As(err, &we) && we != nil {
			code, data = we.WireError()
		}
	}
	code = strings.ToLower(strings.TrimSpace(code))
	if code == refusalCodeNotRunning || code == refusalReasonTerminalFinished {
		return true
	}
	if len(data) > 0 {
		var body struct {
			Reason string `json:"reason"`
		}
		if json.Unmarshal(data, &body) == nil {
			reason := strings.ToLower(strings.TrimSpace(body.Reason))
			if reason == refusalReasonAgentExited || reason == refusalReasonTerminalFinished {
				return true
			}
		}
	}
	return deadTerminalRefusalText(err.Error())
}

func deadTerminalRefusalText(text string) bool {
	text = strings.ToLower(text)
	// These two name an exited agent or finished terminal wherever an older peer put them, including as the suffix
	// of not_running_agent_exited. Neither appears in a transient network or rate-limit failure.
	if strings.Contains(text, refusalReasonAgentExited) || strings.Contains(text, refusalReasonTerminalFinished) {
		return true
	}
	const marker = refusalCodeNotRunning
	for start := 0; ; {
		at := strings.Index(text[start:], marker)
		if at < 0 {
			return false
		}
		at += start
		end := at + len(marker)
		// Do not mistake herdr's transient server_not_running (or modes_not_running) for a dead session: the marker
		// there is part of a longer snake_case code. Bounded on both sides, it is the node's refusal code.
		if (at == 0 || !refusalCodeByte(text[at-1])) && (end == len(text) || !refusalCodeByte(text[end])) {
			return true
		}
		start = end
	}
}

func refusalCodeByte(b byte) bool {
	return b == '_' || b == '-' || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}
