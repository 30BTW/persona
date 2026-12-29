package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/proto"
)

// The runtime CLI over the hub (docs/operations/runtime-cli.md "Reaching a real device through the hub"): a DEBUG
// build of the app, started with the CLI over the hub turned on, lists phone_runtime_cli with its tools in
// register_phone. It is not one of the phone's tools: the app's screen holds mail, messages and health data, so it is
// never offered to an agent (the MCP tool list, callTool), only to POST /api/v1/phone/runtime-cli from a full device
// credential (scripts/app/personactl.py --hub), and every call is logged without its arguments or its answer. The
// HTTP mechanics live in hub/httpauth; the root keeps phone selection and the bus tool call.
const runtimeCLITool = "phone_runtime_cli"

// splitRuntimeCLI takes the runtime CLI out of the tools a phone registers: the rest are the phone's tools.
func splitRuntimeCLI(tools []proto.Tool) ([]proto.Tool, bool) {
	out := make([]proto.Tool, 0, len(tools))
	has := false
	for _, t := range tools {
		if t.Name == runtimeCLITool {
			has = true
			continue
		}
		out = append(out, t)
	}
	return out, has
}

// runtimeCLIClient is the connected app that offers the runtime CLI (as the phone, or with nothing else): a real
// iPhone over a simulator (a simulator only while no real iPhone offers it, as with the phone's tools), then the most
// recently registered.
func (h *Hub) runtimeCLIClient() *client {
	h.mu.Lock()
	defer h.mu.Unlock()
	var best *client
	for c := range h.clients {
		if !c.runtimeCLI {
			continue
		}
		if best == nil || (best.sim && !c.sim) || (best.sim == c.sim && c.since.After(best.since)) {
			best = c
		}
	}
	return best
}

func (h *Hub) runtimeCLIRoutes(api *http.ServeMux) {
	httpauth.RegisterRuntimeCLIRoutes(api, h.runtimeCLIDeps())
}

// runtimeCLI is the white-box seam runtime_cli_test.go calls directly; the handler lives in httpauth.
func (h *Hub) runtimeCLI(w http.ResponseWriter, r *http.Request) {
	httpauth.RuntimeCLI(w, r, h.runtimeCLIDeps())
}

func (h *Hub) runtimeCLIDeps() httpauth.RuntimeCLIDeps {
	return httpauth.RuntimeCLIDeps{
		FullDevice: func(r *http.Request) bool {
			return principalOf(r.Context()).Role == roleFull
		},
		Actor: func(r *http.Request) string {
			return principalOf(r.Context()).ID
		},
		Call: h.callRuntimeCLI,
		Logf: h.logf,
	}
}

func (h *Hub) callRuntimeCLI(ctx context.Context, cmd string, args json.RawMessage, timeout time.Duration) (int, []byte) {
	fail := func(status int, msg string) (int, []byte) {
		b, _ := json.Marshal(map[string]any{"ok": false, "error": msg})
		return status, b
	}
	c := h.runtimeCLIClient()
	if c == nil {
		return fail(http.StatusServiceUnavailable, "phone_offline")
	}
	input, _ := json.Marshal(map[string]any{"cmd": cmd, "args": args})
	id := randomHex(8)
	ch, finish := h.phoneReplies.Begin(id)
	defer finish()
	c.sendJSON(map[string]any{"type": "tool_call", "call_id": id, "name": runtimeCLITool, "args": json.RawMessage(input)})
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	select {
	case res := <-ch:
		text := ""
		for _, part := range res.Content {
			if part.Type == "text" {
				text += part.Text
			}
		}
		if res.IsError {
			return fail(http.StatusBadGateway, text)
		}
		if !json.Valid([]byte(text)) {
			return fail(http.StatusBadGateway, "the app's answer is not JSON")
		}
		return http.StatusOK, []byte(text)
	case <-ctx.Done():
		return fail(http.StatusGatewayTimeout, "the app did not answer in time")
	}
}
