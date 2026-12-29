package extmgr

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

func putChannelState(t *testing.T, ms *memStore, runs []map[string]any, anchors map[string]any) {
	t.Helper()
	if err := ms.PutSetting(context.Background(), channelsStateKey, map[string]any{"runs": runs, "channel_anchor": anchors}); err != nil {
		t.Fatal(err)
	}
}
func larkxRun(chat, machine, session, replyTo, kind string) map[string]any {
	return map[string]any{"channel": "larkx", "reply_to": replyTo, "machine_id": machine, "session_id": session,
		"ext": map[string]any{"chat_id": chat, "chat_kind": kind}}
}
func resultText(res proto.ToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}
func TestCallConnectorGuardNeverOpensCardForText(t *testing.T) {
	ms := newMemStore()
	putChannelState(t, ms, []map[string]any{larkxRun("chat-card", "box", "sess-card", "msg-1", "direct")}, nil)
	cards := 0
	h := &Manager{store: ms, opts: Options{Ask: func(context.Context, proto.Interaction) (proto.Resolution, error) {
		cards++
		allow := false
		return proto.Resolution{Allow: &allow}, nil
	}}}
	res := h.callConnector(context.Background(), asker{machine: "box", session: "sess-card"},
		"larkx_send", json.RawMessage(`{"chat":"chat-card","text":"dup"}`))
	if !res.IsError || cards != 0 {
		t.Fatalf("guard result must be an error with no card: err=%v cards=%d", res.IsError, cards)
	}
	if got := resultText(res); !strings.Contains(got, "只传") && !strings.Contains(got, "image") {
		t.Fatalf("refusal must explain the media-only path: %q", got)
	}
}

type larkxMediaTestConnector struct{ doArgs []json.RawMessage }

func (*larkxMediaTestConnector) ID() string   { return "larkx" }
func (*larkxMediaTestConnector) Name() string { return "LarkX" }
func (*larkxMediaTestConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus, connector.CapActions}, ConfirmAlways: []string{"larkx_*"}}
}
func (*larkxMediaTestConnector) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateOK}
}
func (*larkxMediaTestConnector) Actions() []proto.Tool {
	return []proto.Tool{{Name: "larkx_send"}, {Name: "larkx_send_dm"}}
}
func (*larkxMediaTestConnector) Describe(_ context.Context, name string, _ json.RawMessage) (connector.Action, string, error) {
	return connector.Action{Name: name, Visible: "chat"}, "send", nil
}
func (c *larkxMediaTestConnector) Do(_ context.Context, _ string, args json.RawMessage) (string, error) {
	c.doArgs = append(c.doArgs, args)
	return "ok", nil
}
func guardManager(t *testing.T, ms *memStore) (*Manager, *larkxMediaTestConnector) {
	t.Helper()
	h := newTestManager(t)
	h.store = ms
	h.connectors = h.newConnectors(nil)
	larkx := &larkxMediaTestConnector{}
	if err := h.addConnector(larkx); err != nil {
		t.Fatal(err)
	}
	return h, larkx
}

// Media backfills the active run reply_to; a historical anchor alone never blocks.
func TestCallConnectorGuardAllowsMediaAndHistoricalAnchor(t *testing.T) {
	ms := newMemStore()
	putChannelState(t, ms, []map[string]any{larkxRun("chat-card", "box", "sess-card-media", "msg-1", "direct")},
		map[string]any{"box/sess-card-media": map[string]any{"contribution": "larkx", "chat_id": "chat-card", "reply_to": "msg-1"}})
	h, larkx := guardManager(t, ms)
	var capturedIX proto.Interaction
	var capturedOp approval.Operation
	prepared := 0
	h.opts.AskPrepared = func(_ context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		prepared++
		capturedIX, capturedOp = ix, op
		return approval.Outcome{Clarifying: true, Text: approval.WaitingText}, nil
	}
	res := h.callConnector(context.Background(), asker{machine: "box", session: "sess-card-media"},
		"persona_tool_call", json.RawMessage(`{"name":"larkx_send","arguments":{"chat":"chat-card","image":"/tmp/a.png"}}`))
	if res.IsError || prepared != 1 || capturedIX.ToolName != "larkx_send" {
		t.Fatalf("media send must reach confirmation: err=%v prepared=%d tool=%q", res.IsError, prepared, capturedIX.ToolName)
	}
	var input struct {
		ReplyTo string `json:"reply_to"`
		Image   string `json:"image"`
	}
	if err := json.Unmarshal(capturedIX.ToolInput, &input); err != nil || input.ReplyTo != "msg-1" || input.Image != "/tmp/a.png" {
		t.Fatalf("card input must carry image and run reply_to: %s (%v)", capturedIX.ToolInput, err)
	}
	allow := true
	if _, err := capturedOp.Apply(context.Background(), proto.Resolution{Allow: &allow}); err != nil || len(larkx.doArgs) != 1 {
		t.Fatalf("approved media send must apply once: err=%v do=%d", err, len(larkx.doArgs))
	}
	var sent struct {
		ReplyTo string `json:"reply_to"`
		Image   string `json:"image"`
	}
	if json.Unmarshal(larkx.doArgs[0], &sent) != nil || sent.ReplyTo != "msg-1" || sent.Image != "/tmp/a.png" {
		t.Fatalf("connector received %s", larkx.doArgs[0])
	}

	// Historical anchor only (no active run) and another machine's active run reach the normal gate.
	hist := newMemStore()
	putChannelState(t, hist, []map[string]any{larkxRun("chat-hist", "other-box", "sess-hist", "msg-h", "direct")},
		map[string]any{"box/sess-hist": map[string]any{"contribution": "larkx", "chat_id": "chat-hist", "reply_to": "msg-h"}})
	h2, _ := guardManager(t, hist)
	reached := 0
	h2.opts.AskPrepared = func(context.Context, proto.Interaction, approval.Operation) (approval.Outcome, error) {
		reached++
		return approval.Outcome{Clarifying: true, Text: approval.WaitingText}, nil
	}
	res = h2.callConnector(context.Background(), asker{machine: "box", session: "sess-hist"},
		"larkx_send", json.RawMessage(`{"chat":"chat-hist","text":"normal"}`))
	if res.IsError || reached != 1 {
		t.Fatalf("historical anchor and other-machine run must reach normal gate: err=%v reached=%d", res.IsError, reached)
	}
}

func TestCallConnectorGuardGuestFailClosed(t *testing.T) {
	ms := newMemStore()
	putChannelState(t, ms, []map[string]any{larkxRun("chat-card", "box", "sess-guest", "msg-1", "group")},
		map[string]any{"box/sess-guest": map[string]any{"contribution": "larkx", "chat_id": "chat-old", "reply_to": "msg-old"}})
	cards := 0
	h := &Manager{store: ms, opts: Options{AskPrepared: func(context.Context, proto.Interaction, approval.Operation) (approval.Outcome, error) {
		cards++
		return approval.Outcome{Clarifying: true, Text: approval.WaitingText}, nil
	}}}
	ctx := connector.WithSpaceToolCallScope(context.Background(), true, "", true, true, "sess-guest", connector.SpaceBinding{})
	for _, args := range []string{
		`{"chat":"chat-card","image":"/tmp/a.png"}`,
		`{"chat":"chat-card","text":"hi","reply_to":"msg-other"}`,
		`{"chat":"chat-old","file":"/tmp/a.zip"}`,
	} {
		res := h.callConnector(ctx, asker{machine: "box", session: "sess-guest"}, "larkx_send", json.RawMessage(args))
		if !res.IsError || cards != 0 {
			t.Fatalf("guest %s must be refused without a card: err=%v cards=%d", args, res.IsError, cards)
		}
	}
}
