package assistantwire

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	refusalCodeNotRunning              = "not_running"
	refusalCodeNotRunningAgentExited   = "not_running_agent_exited"
	refusalCodeNotRunningDirectoryGone = "not_running_directory_gone"
	refusalReasonAgentExited           = "agent_exited"
	refusalReasonDirectoryGone         = "directory_gone"
	refusalReasonTerminalFinished      = "terminal_finished"
)

type wireRefusalError interface {
	WireError() (string, json.RawMessage)
}

// DeadTerminalRefusal reports whether wake delivery should stop because the session's
// agent, working directory or terminal is gone. Terminal-finished and legacy
// not_running_agent_exited / not_running_directory_gone codes are permanent by code
// alone. Otherwise, a nonempty data.reason takes precedence over text.
// Only agent_exited, directory_gone and terminal_finished are permanent reasons.
// Bare not_running can also indicate a transient timeout.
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
	if deadTerminalRefusalCode(code) {
		return true
	}
	if len(data) > 0 {
		var body struct {
			Reason string `json:"reason"`
		}
		if json.Unmarshal(data, &body) == nil {
			reason := strings.ToLower(strings.TrimSpace(body.Reason))
			if reason != "" {
				return reason == refusalReasonAgentExited ||
					reason == refusalReasonDirectoryGone ||
					reason == refusalReasonTerminalFinished
			}
		}
	}
	return deadTerminalRefusalText(err.Error())
}

func deadTerminalRefusalCode(code string) bool {
	return code == refusalReasonTerminalFinished ||
		code == refusalCodeNotRunningAgentExited ||
		code == refusalCodeNotRunningDirectoryGone
}

// deadTerminalRefusalText recognizes explicit markers from older peers,
// including directory_gone in a flattened not_running_directory_gone error.
func deadTerminalRefusalText(text string) bool {
	text = strings.ToLower(text)
	return strings.Contains(text, refusalReasonAgentExited) ||
		strings.Contains(text, refusalReasonDirectoryGone) ||
		strings.Contains(text, refusalReasonTerminalFinished)
}
