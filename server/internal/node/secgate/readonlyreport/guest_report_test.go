package readonlyreport

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type guestCaptureHost struct {
	reg            *Registry
	presence       Presence
	guestSession   bool
	acceptCalled   bool
	acceptGuest    bool
	callToolCalled bool
	callToolGuest  bool
	discoverGuest  bool
}

func (h *guestCaptureHost) Check(token, kind string) (GrantView, string, string) {
	return h.reg.Access(token, h.presence, kind)
}

func (h *guestCaptureHost) Discover(_ context.Context, _ json.RawMessage, _ string, guest bool) (assistantwire.MCPToolsReply, error) {
	h.discoverGuest = guest
	return assistantwire.MCPToolsReply{}, nil
}

func (h *guestCaptureHost) GuestOf(string) bool {
	return h.guestSession
}

func (h *guestCaptureHost) AcceptReport(_ context.Context, _, _, _ string, _ json.RawMessage, guest bool) any {
	h.acceptCalled = true
	h.acceptGuest = guest
	if guest {
		return proto.ErrorResult(proto.ToolErrorDeclined, "guest report refused", 0)
	}
	return proto.TextResult("accepted", false)
}

func (h *guestCaptureHost) CallTool(_ context.Context, _, _ string, guest bool, _ json.RawMessage) proto.ToolResult {
	h.callToolCalled = true
	h.callToolGuest = guest
	return proto.TextResult("ok", false)
}

func TestHandleRPCPropagatesHostGuestToAcceptReport(t *testing.T) {
	reg := New()
	token, err := reg.Issue(peerBinary)
	if err != nil {
		t.Fatal(err)
	}
	if !reg.bind(token, testPane, testSess1, false, 0) {
		t.Fatal("Bind failed")
	}
	p := readyPresence(
		map[string]string{testPane: testSess1},
		map[string]host.Agent{testSess1: codexAgent(testPane, testSess1)},
	)
	h := &guestCaptureHost{reg: reg, presence: p, guestSession: true}

	res, ok := HandleRPC(
		context.Background(),
		NewRPCRequest("mcp.call", "report_to_supervisor", token, json.RawMessage(`{}`), nil, false, "op-guest"),
		h,
	).(proto.ToolResult)
	if !ok {
		t.Fatalf("unexpected reply type: %T", res)
	}
	if !h.acceptCalled || !h.acceptGuest || !res.IsError {
		t.Fatalf("host-tracked guest bypassed AcceptReport guest check: called=%v acceptGuest=%v res=%+v", h.acceptCalled, h.acceptGuest, res)
	}
}

func TestRapidHandleRPCGuestPropagationConsistentAcrossTools(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "100")
	reg := New()
	token, err := reg.Issue(peerBinary)
	if err != nil {
		t.Fatal(err)
	}
	if !reg.bind(token, testPane, testSess1, false, 0) {
		t.Fatal("Bind failed")
	}
	p := readyPresence(
		map[string]string{testPane: testSess1},
		map[string]host.Agent{testSess1: codexAgent(testPane, testSess1)},
	)

	rapid.Check(t, func(rt *rapid.T) {
		reqGuest := rapid.Bool().Draw(rt, "req_guest")
		hostGuest := rapid.Bool().Draw(rt, "host_guest")
		kind := rapid.SampledFrom([]string{"mcp.tools", "mcp.call"}).Draw(rt, "kind")
		tool := rapid.SampledFrom(assistantwire.ReadonlyReportToolNames).Draw(rt, "tool")
		wantGuest := reqGuest || hostGuest

		h := &guestCaptureHost{reg: reg, presence: p, guestSession: hostGuest}
		_ = HandleRPC(
			context.Background(),
			NewRPCRequest(kind, tool, token, json.RawMessage(`{}`), nil, reqGuest, "op-rapid"),
			h,
		)
		switch {
		case kind == "mcp.tools":
			if h.discoverGuest != wantGuest {
				rt.Fatalf("Discover guest=%v want %v (req=%v host=%v)", h.discoverGuest, wantGuest, reqGuest, hostGuest)
			}
		case tool == "report_to_supervisor":
			if !h.acceptCalled || h.acceptGuest != wantGuest {
				rt.Fatalf("AcceptReport called=%v guest=%v want %v (req=%v host=%v)", h.acceptCalled, h.acceptGuest, wantGuest, reqGuest, hostGuest)
			}
		default:
			if !h.callToolCalled || h.callToolGuest != wantGuest {
				rt.Fatalf("CallTool(%s) called=%v guest=%v want %v (req=%v host=%v)", tool, h.callToolCalled, h.callToolGuest, wantGuest, reqGuest, hostGuest)
			}
		}
	})
}
