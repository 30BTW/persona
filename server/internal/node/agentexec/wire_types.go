package agentexec

import "encoding/json"

// CodexRequestID is the JSON-RPC id of a Codex app-server message, which may be a string or a number. It is kept as
// its original JSON bytes so both forms survive decoding and encoding unchanged.
type CodexRequestID json.RawMessage

func (i CodexRequestID) MarshalJSON() ([]byte, error) {
	return json.RawMessage(i).MarshalJSON()
}

func (i *CodexRequestID) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(i).UnmarshalJSON(data)
}

func (i CodexRequestID) String() string { return string(i) }

// CodexPayload is opaque JSON carried by a Codex app-server message: the params or result of a call.
type CodexPayload json.RawMessage

func (p CodexPayload) MarshalJSON() ([]byte, error) {
	return json.RawMessage(p).MarshalJSON()
}

func (p *CodexPayload) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(p).UnmarshalJSON(data)
}

func (p CodexPayload) String() string { return string(p) }

// ControlPayload is the opaque JSON a control request answer carries (for example cancel_async_message's cancelled).
type ControlPayload json.RawMessage

func (p ControlPayload) MarshalJSON() ([]byte, error) {
	return json.RawMessage(p).MarshalJSON()
}

func (p *ControlPayload) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(p).UnmarshalJSON(data)
}

func (p ControlPayload) String() string { return string(p) }

// MessageContent is the raw JSON content of a queued process input, which may be a string or a structured value.
type MessageContent json.RawMessage

func (c MessageContent) MarshalJSON() ([]byte, error) {
	return json.RawMessage(c).MarshalJSON()
}

func (c *MessageContent) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(c).UnmarshalJSON(data)
}

func (c MessageContent) String() string { return string(c) }

// ControlError is the plain-text error Claude Code returned for a control request.
type ControlError string

// TurnFailureKind is the machine-readable kind of a turn failure, using the proto TurnError… values. Unknown kinds are
// passed through unchanged; the node does not validate or drop them.
type TurnFailureKind string

// TurnFailure is the text of a failed turn together with its kind. The pair is always carried together.
type TurnFailure struct {
	Text string
	Kind TurnFailureKind
}
