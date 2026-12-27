package remotedriver

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// Flat JSON-RPC payloads for the bridge. Every field is a concrete type; the
// Driver never builds a map[string]any request. The session.* shapes mirror the
// real runtime.sock wire exactly (server/internal/node/runtimes_start.go and
// runtimes_calls.go build the same flat keys; integrations/runtime-sdk-go
// models them), and driver.invoke mirrors the optional driver SPI in
// docs/protocol/protocol.md.

// startWire is the flat session.start request. cwd and prompt are always
// present (the node's map puts them first); every other key is omitted when
// empty, matching the node's conditional insertion.
type startWire struct {
	CWD            string        `json:"cwd"`
	Prompt         string        `json:"prompt"`
	Launcher       string        `json:"launcher,omitempty"`
	Model          string        `json:"model,omitempty"`
	PermissionMode string        `json:"permission_mode,omitempty"`
	Effort         string        `json:"effort,omitempty"`
	WorkspaceID    string        `json:"workspace_id,omitempty"`
	Resume         string        `json:"resume,omitempty"`
	SessionID      string        `json:"session_id,omitempty"`
	AgentType      string        `json:"agent_type,omitempty"`
	ClientMsgID    string        `json:"client_msg_id,omitempty"`
	Images         []proto.Image `json:"images,omitempty"`
}

// sessionStartResultWire is the session.start reply: the started session row
// under "session" plus the optional same-kind substitution note.
type sessionStartResultWire struct {
	Session proto.Session       `json:"session"`
	Instead *proto.StartInstead `json:"instead,omitempty"`
}

// interruptWire is the flat session.interrupt request. interactive is sent only
// for a person's Stop: older runtimes read its absence as "wait for the turn".
// source and reason name the initiator; an older runtime ignores them.
type interruptWire struct {
	Interactive bool   `json:"interactive,omitempty"`
	Reason      string `json:"reason,omitempty"`
	SessionID   string `json:"session_id"`
	Source      string `json:"source,omitempty"`
}

// interruptOutcome reads a session.interrupt reply. A runtime that waited for
// the turn to end says settled:true; any other accepted reply, whatever its
// shape, only acknowledges the cancel.
func interruptOutcome(answer json.RawMessage) agentexec.InterruptOutcome {
	var fields map[string]json.RawMessage
	if json.Unmarshal(answer, &fields) == nil && string(fields["settled"]) == "true" {
		return agentexec.InterruptSettled
	}
	return agentexec.InterruptCancelling
}

// sessionIDWire is the flat {session_id} payload for the per-session driver.checkpoint SPI. session.close has its own
// closeWire because it carries the close fields.
type sessionIDWire struct {
	SessionID string `json:"session_id"`
}

// invokeWire is the flat driver.invoke request documented in protocol.md and
// modeled by runtime-sdk-go's DriverInvokeRequest. It carries no plan/params
// nesting and no local-only execution flags.
type invokeWire struct {
	Launcher  string `json:"launcher,omitempty"`
	Model     string `json:"model,omitempty"`
	Prompt    string `json:"prompt"`
	System    string `json:"system,omitempty"`
	Effort    string `json:"effort,omitempty"`
	MaxTokens int    `json:"max_tokens,omitempty"`
	TimeoutMS int64  `json:"timeout_ms,omitempty"`
}

// invokeResultWire is the driver.invoke reply ({ok, model?, text?, error?, code?}).
type invokeResultWire struct {
	OK    bool   `json:"ok"`
	Model string `json:"model,omitempty"`
	Text  string `json:"text,omitempty"`
	Error string `json:"error,omitempty"`
	Code  string `json:"code,omitempty"`
}

type usageWire struct {
	Launcher proto.Launcher `json:"launcher"`
}

type usageResultWire struct {
	Accounts []proto.UsageNodeAccount `json:"accounts"`
}

type checkpointResultWire struct {
	Hosted sessionhost.Hosted `json:"hosted"`
}

type restoreWire struct {
	Hosted sessionhost.Hosted `json:"hosted"`
}
