package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	pserve "github.com/nwverse/persona/server/internal/extension/serve"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// serveMCPToolsExtensionForTest is the PERSONA_TEST_PLUGIN=mcptools program: it answers mcp_tools.call for the
// mcptest manifest's read tools. mcptest_find echoes the model's args as "found: <args>", mcptest_err fails with a
// coded rpc error, and every other contribution gets no_contribution. Each call's contribution is appended to the
// log file named by MCP_TOOLS_FIXTURE_LOG so a test can count calls (the manager never retries).
func serveMCPToolsExtensionForTest() {
	logPath := os.Getenv("MCP_TOOLS_FIXTURE_LOG")
	_ = pserve.Serve(context.Background(), os.Stdin, os.Stdout, pserve.Program{
		ID:      "mcptest",
		Version: "1.0.0",
		Namespaces: map[string]pserve.Handler{
			"mcp_tools": func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				if method != "call" {
					return nil, pserve.UnknownMethod(method)
				}
				var p struct {
					Contribution string          `json:"contribution"`
					Args         json.RawMessage `json:"args"`
				}
				if err := json.Unmarshal(params, &p); err != nil {
					return nil, err
				}
				if logPath != "" {
					if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
						fmt.Fprintln(f, p.Contribution)
						_ = f.Close()
					}
				}
				switch p.Contribution {
				case "mcptest_find":
					args := strings.TrimSpace(string(p.Args))
					if args == "" {
						args = "{}"
					}
					return wire.MCPToolCallResult{Text: "found: " + args}, nil
				case "mcptest_err":
					return nil, &rpc.Error{Code: "example_failed", Message: "nothing here"}
				case "mcptest_slow":
					// Outlasts a test-shortened call timeout so the manager's timeout mapping is exercised. An optional
					// delay_ms lets the precedence test sleep past a shortened host DefaultCall but inside the raised
					// per-call bound. It honours cancellation so a stopped fixture does not linger.
					delay := 1500 * time.Millisecond
					var slowArgs struct {
						DelayMS int `json:"delay_ms"`
					}
					_ = json.Unmarshal(p.Args, &slowArgs)
					if slowArgs.DelayMS > 0 {
						delay = time.Duration(slowArgs.DelayMS) * time.Millisecond
					}
					select {
					case <-time.After(delay):
						return wire.MCPToolCallResult{Text: "slow done"}, nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				default:
					return nil, pserve.NoContribution(p.Contribution)
				}
			},
		},
	})
}

// installMCPToolsExtension writes the mcptest package (four declared tools: three reads, one write; mcptest_shared
// carries agents:true) with the self-executing test launcher and installs it through preview/install. It returns
// the call-log path.
func installMCPToolsExtension(t *testing.T, h *Manager) string {
	t.Helper()
	callLog := filepath.Join(t.TempDir(), "mcp-tools-calls.log")
	platform := runtime.GOOS + "-" + runtime.GOARCH
	manifest := fmt.Sprintf(`{
  "manifest_version": 1,
  "id": "mcptest",
  "name": "MCP Tools Test",
  "version": "1.0.0",
  "engines": {"plugin_protocol": 1},
  "activation_events": ["on_call"],
  "runtime": {"command": {%q: "mcptest"}},
  "configuration": {"type": "object", "properties": {"note": {"type": "string"}}},
  "contributes": {"mcp_tools": [
    {"id": "mcptest_find", "description": "Find a thing.", "access": "read",
     "input_schema": {"type": "object", "properties": {"query": {"type": "string"}}, "required": ["query"]}},
    {"id": "mcptest_shared", "description": "A shared read tool.", "access": "read", "agents": true,
     "input_schema": {"type": "object", "properties": {}}},
    {"id": "mcptest_err", "description": "Always fails.", "access": "read",
     "input_schema": {"type": "object", "properties": {}}},
    {"id": "mcptest_slow", "description": "Answers slowly, for the timeout mapping.", "access": "read",
     "input_schema": {"type": "object", "properties": {}}},
    {"id": "mcptest_save", "description": "Save a thing (write).", "access": "write",
     "input_schema": {"type": "object", "properties": {"title": {"type": "string"}}, "required": ["title"]}}
  ]}
}`, platform)
	dir := declarativePackage(t, manifest)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launcher := fmt.Sprintf("#!/bin/sh\nMCP_TOOLS_FIXTURE_LOG=%q PERSONA_TEST_PLUGIN=mcptools exec %q \"$@\"\n", callLog, self)
	if err := os.WriteFile(filepath.Join(dir, "mcptest"), []byte(launcher), 0o755); err != nil {
		t.Fatal(err)
	}
	installForTest(t, h, dir)
	waitLong(t, "the mcptest extension registered", func() bool {
		hp := h.extensions.get("mcptest")
		return hp != nil && hp.proc != nil
	})
	return callLog
}

func mcpToolNameSet(tools []proto.Tool) map[string]bool {
	out := map[string]bool{}
	for _, tl := range tools {
		out[tl.Name] = true
	}
	return out
}

func mcpTestHasTool(tools []proto.Tool, name string) bool {
	return slices.ContainsFunc(tools, func(tl proto.Tool) bool { return tl.Name == name })
}

func mcpTestAnyOffered(tools []proto.Tool) bool {
	return slices.ContainsFunc(tools, func(tl proto.Tool) bool { return strings.HasPrefix(tl.Name, "mcptest_") })
}

func mcpToolResultText(res proto.ToolResult) string {
	if len(res.Content) == 0 {
		return ""
	}
	return res.Content[0].Text
}

// countMCPToolCalls counts log lines exactly equal to name (the fixture appends one line per call).
func countMCPToolCalls(t *testing.T, logPath, name string) int {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(string(raw), "\n") {
		if line == name {
			n++
		}
	}
	return n
}

// TestMCPToolsServedByManager covers the slice's manager contract: the read tools are listed for the assistant and
// (for a non-official dir package) not for Agents, writes stay unoffered, calls reach the program's mcp_tools.call
// with the args and return its text, a program error is an error result, ToolAccess classifies reads, switching a
// contribution or the extension off removes the tools, and MCPToolsChanged fires once per real change but not for an
// unrelated config save.
func TestMCPToolsServedByManager(t *testing.T) {
	h, _ := extensionTestHub(t)
	mux := h.routes()
	token := h.cfg.Token
	var changes atomic.Int32
	h.opts.MCPToolsChanged = func() { changes.Add(1) }
	callLog := installMCPToolsExtension(t, h)

	waitLong(t, "the mcptest read tools in the assistant list", func() bool {
		_, assistantOnly := h.AgentTools(t.Context(), true)
		return mcpTestHasTool(assistantOnly, "mcptest_find") &&
			mcpTestHasTool(assistantOnly, "mcptest_shared") &&
			mcpTestHasTool(assistantOnly, "mcptest_err")
	})
	agents, assistantOnly := h.AgentTools(t.Context(), true)
	assistantNames := mcpToolNameSet(assistantOnly)
	for _, want := range []string{"mcptest_find", "mcptest_shared", "mcptest_err"} {
		if !assistantNames[want] {
			t.Fatalf("assistantOnly missing %s; names=%v", want, assistantNames)
		}
	}
	if assistantNames["mcptest_save"] {
		t.Fatal("the write tool mcptest_save must not be offered before the write slice")
	}
	for _, tl := range agents {
		if strings.HasPrefix(tl.Name, "mcptest_") {
			t.Fatalf("a local directory package's agents:true tool reached the Agents list: %s", tl.Name)
		}
	}
	agentList, _ := h.AgentTools(t.Context(), false)
	if mcpTestAnyOffered(agentList) {
		t.Fatalf("the agent-facing list must have no mcptest tools for a non-official package: %v", agentList)
	}
	if known, readOnly := h.ToolAccess("mcptest_find"); !known || !readOnly {
		t.Fatalf("ToolAccess(mcptest_find) = (%v, %v), want (true, true)", known, readOnly)
	}
	if known, _ := h.ToolAccess("mcptest_save"); known {
		t.Fatal("the unoffered write tool must be unknown to ToolAccess")
	}
	if !h.ExtensionAssistantTool("mcptest_find") || h.ExtensionAssistantTool("mcptest_save") {
		t.Fatal("ExtensionAssistantTool must report the offered reads only")
	}

	// A read call reaches the program with the args and returns its echoed text; the fixture logs exactly one call.
	res, handled := h.CallTool(t.Context(), "server", "sess-mcptest", "mcptest_find", json.RawMessage(`{"query":"notes"}`), true)
	if !handled {
		t.Fatal("CallTool did not handle mcptest_find")
	}
	if res.IsError {
		t.Fatalf("mcptest_find returned an error: %+v", res)
	}
	if got := mcpToolResultText(res); got != `found: {"query":"notes"}` {
		t.Fatalf("mcptest_find text = %q, want the echoed args", got)
	}
	if n := countMCPToolCalls(t, callLog, "mcptest_find"); n != 1 {
		t.Fatalf("mcptest_find program calls = %d, want exactly 1 (no retry)", n)
	}

	// A coded program error comes back as an error result carrying the program's message.
	errRes, handled := h.CallTool(t.Context(), "server", "sess-mcptest", "mcptest_err", json.RawMessage(`{}`), true)
	if !handled {
		t.Fatal("CallTool did not handle mcptest_err")
	}
	if !errRes.IsError || !strings.Contains(mcpToolResultText(errRes), "nothing here") {
		t.Fatalf("mcptest_err result = handled=%v %+v", handled, errRes)
	}

	// Switching off the mcptest_find contribution removes just that tool and notifies once.
	before := changes.Load()
	code, out := call(t, mux, "PUT", "/api/v1/extensions/mcptest/-/contributions/mcp_tools/mcptest_find", token, `{"enabled":false}`)
	if code != 200 {
		t.Fatalf("switch mcptest_find off: HTTP %d %v", code, out)
	}
	if got := changes.Load() - before; got != 1 {
		t.Fatalf("MCPToolsChanged after contribution switch delta=%d, want 1", got)
	}
	waitLong(t, "mcptest_find removed from the list", func() bool {
		_, ao := h.AgentTools(t.Context(), true)
		return !mcpTestHasTool(ao, "mcptest_find")
	})
	if h.ExtensionAssistantTool("mcptest_find") {
		t.Fatal("ExtensionAssistantTool(mcptest_find) still true after the contribution switch")
	}
	if _, handled := h.CallTool(t.Context(), "server", "sess-mcptest", "mcptest_find", json.RawMessage(`{}`), true); handled {
		t.Fatal("the switched-off mcptest_find is still dispatched")
	}
	if _, ao := h.AgentTools(t.Context(), true); !mcpTestHasTool(ao, "mcptest_err") || !mcpTestHasTool(ao, "mcptest_shared") {
		t.Fatal("the other contributions must stay offered")
	}

	// An unrelated config save runs the same registry-change path but the offered key is unchanged: no notify.
	beforeCfg := changes.Load()
	code, out = call(t, mux, "PUT", "/api/v1/extensions/mcptest/-/config", token, `{"config":{"note":"unchanged-set"}}`)
	if code != 200 {
		t.Fatalf("config save: HTTP %d %v", code, out)
	}
	if got := changes.Load() - beforeCfg; got != 0 {
		t.Fatalf("an unrelated config change fired MCPToolsChanged %d time(s)", got)
	}

	// Disabling the extension removes every tool and notifies once.
	beforeOff := changes.Load()
	code, out = call(t, mux, "PUT", "/api/v1/extensions/mcptest/-/enabled", token, `{"enabled":false}`)
	if code != 200 {
		t.Fatalf("disable mcptest: HTTP %d %v", code, out)
	}
	if got := changes.Load() - beforeOff; got != 1 {
		t.Fatalf("MCPToolsChanged after disable delta=%d, want 1", got)
	}
	waitLong(t, "all mcptest tools removed after disable", func() bool {
		a, ao := h.AgentTools(t.Context(), true)
		return !mcpTestAnyOffered(a) && !mcpTestAnyOffered(ao)
	})
	if _, handled := h.CallTool(t.Context(), "server", "sess-mcptest", "mcptest_shared", json.RawMessage(`{}`), true); handled {
		t.Fatal("a disabled extension's tool is still dispatched")
	}
}

// TestMCPToolsShadowedByAssistantTool: when the assistant's own tool list already names an extension tool, the
// extension's tool is dropped (the built-in wins) and reported through ExtensionAssistantTool as absent.
func TestMCPToolsShadowedByAssistantTool(t *testing.T) {
	h, _ := extensionTestHub(t)
	installMCPToolsExtension(t, h)
	h.opts.AssistantTools = func() []proto.Tool {
		return []proto.Tool{{Name: "mcptest_find", Description: "the assistant's own"}}
	}
	waitLong(t, "the shadowed list settles", func() bool {
		_, ao := h.AgentTools(t.Context(), true)
		return mcpTestHasTool(ao, "mcptest_err")
	})
	_, assistantOnly := h.AgentTools(t.Context(), true)
	names := mcpToolNameSet(assistantOnly)
	if names["mcptest_find"] {
		t.Fatalf("the extension tool shadowed by an assistant tool must be dropped: %v", names)
	}
	if !names["mcptest_shared"] || !names["mcptest_err"] {
		t.Fatalf("the unshadowed tools must stay: %v", names)
	}
	if h.ExtensionAssistantTool("mcptest_find") {
		t.Fatal("ExtensionAssistantTool must be false for the shadowed name")
	}
	if !h.ExtensionAssistantTool("mcptest_err") {
		t.Fatal("ExtensionAssistantTool must be true for an offered tool")
	}
	if _, ok := h.extensions.dataLogged.Load("mcp_tools/mcptest_find"); !ok {
		t.Fatal("the shadowing drop must be logged once under mcp_tools/mcptest_find")
	}
}

// TestMCPToolsAgentsGateForDevPackage: the agents flag is honoured for a package under `personad extension dev`
// (SourceDev), so mcptest_shared reaches the Agents list; a local directory package without the flag allowance does
// not (asserted in TestMCPToolsServedByManager). The official-market stubbed-spec decision itself is covered by
// TestAgentSkillsAllowed, which the same agentSkillsAllowed rule feeds.
func TestMCPToolsAgentsGateForDevPackage(t *testing.T) {
	h, _ := extensionTestHub(t)
	installMCPToolsExtension(t, h)
	for _, p := range h.extensions.reg.List() {
		if p.Record.ID == "mcptest" {
			p.Record.Source = extension.SourceDev
		}
	}
	waitLong(t, "the dev package's agents tool is listed", func() bool {
		agents, _ := h.AgentTools(t.Context(), true)
		return mcpTestHasTool(agents, "mcptest_shared")
	})
	agents, _ := h.AgentTools(t.Context(), true)
	if !mcpTestHasTool(agents, "mcptest_shared") {
		t.Fatalf("a dev package's read tool with agents:true must reach the Agents list: %v", agents)
	}
	if mcpTestHasTool(agents, "mcptest_find") || mcpTestHasTool(agents, "mcptest_err") {
		t.Fatalf("tools without agents:true must not reach the Agents list: %v", agents)
	}
	// The agents-allowed tool is carried in the agents slice, which the assistant's mcpTools also includes for
	// assistant conversations; the non-agents reads stay in assistantOnly.
	_, assistantOnly := h.AgentTools(t.Context(), true)
	if !mcpTestHasTool(assistantOnly, "mcptest_find") || !mcpTestHasTool(assistantOnly, "mcptest_err") {
		t.Fatalf("the assistant-only list keeps the non-agents read tools: %v", assistantOnly)
	}
	if mcpTestHasTool(assistantOnly, "mcptest_shared") {
		t.Fatalf("the agents-allowed tool is listed through the agents slice, not assistantOnly: %v", assistantOnly)
	}
}

// TestMCPToolsCallTimeoutMapsToTwoMinutes shortens mcpToolCallTimeout and calls the mcptest_slow fixture, which sleeps
// past it. It holds the timeout acceptance: an mcp_tools-only package keeps the host's 30s DefaultCall unless the call
// raises the bound, and a deadline is reported with the required fixed two-minute message (never the host's shorter
// timeout text or a wrapped rpc timeout message).
func TestMCPToolsCallTimeoutMapsToTwoMinutes(t *testing.T) {
	h, _ := extensionTestHub(t)
	installMCPToolsExtension(t, h)
	// Warm the on_call program so the shortened deadline bounds only the RPC call, not a cold process start.
	if res, handled := h.CallTool(t.Context(), "server", "sess-mcptimeout", "mcptest_find", json.RawMessage(`{}`), true); !handled || res.IsError {
		t.Fatalf("warm-up mcptest_find failed: handled=%v %+v", handled, res)
	}
	old := mcpToolCallTimeout
	mcpToolCallTimeout = 250 * time.Millisecond
	t.Cleanup(func() { mcpToolCallTimeout = old })

	start := time.Now()
	res, handled := h.CallTool(t.Context(), "server", "sess-mcptimeout", "mcptest_slow", json.RawMessage(`{}`), true)
	elapsed := time.Since(start)
	if !handled {
		t.Fatal("CallTool did not handle mcptest_slow")
	}
	if !res.IsError {
		t.Fatalf("mcptest_slow must be an error result: %+v", res)
	}
	text := mcpToolResultText(res)
	if !strings.Contains(text, "the extension did not answer within 2 minutes") {
		t.Fatalf("timeout text = %q, want the fixed two-minute message", text)
	}
	if strings.Contains(text, "30s") || strings.Contains(text, "250ms") {
		t.Fatalf("timeout text leaked the host's shortened timeout: %q", text)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("the shortened timing was not applied: the call took %v", elapsed)
	}
}

// TestMCPToolsCallTimeoutOverrideBeatsHostDefault proves the two-minute bound is actually applied to mcp_tools calls:
// an mcp_tools-only package has Spec.CallTimeout unset, so Proc.call would cap the call at host.DefaultCall (30s in
// production). The test shortens host.DefaultCall below the fixture's delay and keeps the per-call mcp bound above it;
// the slow tool must then answer instead of timing out. Without the WithCallTimeout override the host cap would fire.
func TestMCPToolsCallTimeoutOverrideBeatsHostDefault(t *testing.T) {
	h, _ := extensionTestHub(t)
	installMCPToolsExtension(t, h)
	if res, handled := h.CallTool(t.Context(), "server", "sess-mcptimeout2", "mcptest_find", json.RawMessage(`{}`), true); !handled || res.IsError {
		t.Fatalf("warm-up mcptest_find failed: handled=%v %+v", handled, res)
	}
	oldDefault := host.DefaultCall
	oldBound := mcpToolCallTimeout
	host.DefaultCall = 150 * time.Millisecond // the cap an mcp_tools-only package would otherwise get
	mcpToolCallTimeout = 1000 * time.Millisecond
	t.Cleanup(func() { host.DefaultCall = oldDefault; mcpToolCallTimeout = oldBound })

	start := time.Now()
	res, handled := h.CallTool(t.Context(), "server", "sess-mcptimeout2", "mcptest_slow",
		json.RawMessage(`{"delay_ms":400}`), true)
	elapsed := time.Since(start)
	if !handled {
		t.Fatal("CallTool did not handle mcptest_slow")
	}
	if res.IsError {
		t.Fatalf("the slow tool should answer inside the raised per-call bound, got error: %+v", res)
	}
	if got := mcpToolResultText(res); got != "slow done" {
		t.Fatalf("mcptest_slow text = %q, want slow done", got)
	}
	if elapsed < 300*time.Millisecond {
		t.Fatalf("the fixture delay was not waited for (elapsed %v); the call may have been short-circuited", elapsed)
	}
}

// newRunOrderTestManager builds a Manager on a temp directory with the test hub but leaves h.started open, so a test
// can drive the real Run startup ordering with the MCPToolsChanged callback supplied before Run (as production does).
// newTestManager closes h.started immediately, which masks the startup notification path.
func newRunOrderTestManager(t *testing.T) *Manager {
	t.Helper()
	dir := shortTempDir(t)
	cfg := &Config{Listen: ":18660", Token: "test-master-token-" + randomHex(4), PublicURL: "http://hub.example:18660", dir: dir}
	th := &testHub{}
	var logMu sync.Mutex
	over := false
	logf := func(format string, args ...any) {
		logMu.Lock()
		defer logMu.Unlock()
		if !over {
			t.Logf(format, args...)
		}
	}
	t.Cleanup(func() {
		logMu.Lock()
		over = true
		logMu.Unlock()
	})
	h := New(Options{Dir: dir, Config: cfg, Hub: th, Logf: logf})
	h.version = "test"
	th.h = h
	testHubs.Store(h, th)
	h.opts.Ask = func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
		raw, _ := json.Marshal(map[string]any{"interaction": ix})
		res, err := th.appCall(ctx, "interactions.wait", raw)
		if err != nil {
			return proto.Resolution{}, err
		}
		r, _ := res.(proto.Resolution)
		return r, nil
	}
	t.Cleanup(func() { testHubs.Delete(h) })
	return h
}

// TestMCPToolsRunStartupNotifiesWithoutDeadlock is the production-order regression for the startup deadlock: production
// supplies Options.MCPToolsChanged before Run while h.started is still open, and Run's startConnectors ->
// attachExtensions -> syncAgentSkillsEverywhere notifies before the channel is closed. The initial notification must
// be deferred until Run closes h.started; Run must reach Started and return after its context is cancelled. With the
// inline pre-fix path, notify -> offeredTools -> ready waits on the very channel Run itself closes, so Run is stuck in
// startConnectors and the Started wait times out.
func TestMCPToolsRunStartupNotifiesWithoutDeadlock(t *testing.T) {
	h := newRunOrderTestManager(t)
	var changes atomic.Int32
	h.opts.MCPToolsChanged = func() { changes.Add(1) }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runErr := make(chan error, 1)
	go func() { runErr <- h.Run(ctx) }()
	select {
	case <-h.Started():
	case <-time.After(30 * time.Second):
		t.Fatal("Manager.Run did not close h.started within 30s: the startup MCPToolsChanged notification deadlocked")
	}
	waitLong(t, "the deferred initial MCPToolsChanged callback", func() bool { return changes.Load() >= 1 })
	cancel()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Manager.Run returned error after cancel: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Manager.Run did not return within 30s after cancel")
	}
}

// TestMCPToolsCallConcurrentWithRegistryChanges hammers CallTool for an offered tool while its contribution is switched
// off and on through the registry-change API. The pre-fix CallTool performed two lookups and dispatched the second
// lookup's value while ignoring its ok; a state change between them left the zero offeredTool (nil ext), which
// callMCPTool dereferenced and panicked. Resolving the offer once makes the concurrent change safe; the test fails on
// any panic and is worth running under -race.
func TestMCPToolsCallConcurrentWithRegistryChanges(t *testing.T) {
	h, _ := extensionTestHub(t)
	mux := h.routes()
	token := h.cfg.Token
	callLog := installMCPToolsExtension(t, h)
	waitLong(t, "mcptest_find offered before the concurrent test", func() bool {
		_, ao := h.AgentTools(t.Context(), true)
		return mcpTestHasTool(ao, "mcptest_find")
	})
	ctx := t.Context()
	var callers sync.WaitGroup
	for i := 0; i < 8; i++ {
		callers.Add(1)
		go func() {
			defer callers.Done()
			for j := 0; j < 100; j++ {
				_, _ = h.CallTool(ctx, "server", "sess-race", "mcptest_find", json.RawMessage(`{"query":"x"}`), true)
			}
		}()
	}
	// Alternate the contribution off/on on the test goroutine; the HTTP path applies the same registry change as the UI.
	for i := 0; i < 40; i++ {
		enabled := i%2 == 1 // i=0 switches off, i=1 on, ... the last iteration leaves it on
		code, out := call(t, mux, "PUT", "/api/v1/extensions/mcptest/-/contributions/mcp_tools/mcptest_find", token,
			fmt.Sprintf(`{"enabled":%t}`, enabled))
		if code != 200 {
			t.Fatalf("toggle mcptest_find enabled=%v: HTTP %d %v", enabled, code, out)
		}
	}
	callers.Wait()
	if code, out := call(t, mux, "PUT", "/api/v1/extensions/mcptest/-/contributions/mcp_tools/mcptest_find", token, `{"enabled":true}`); code != 200 {
		t.Fatalf("re-enable mcptest_find: HTTP %d %v", code, out)
	}
	waitLong(t, "mcptest_find offered again after the race", func() bool { return h.ExtensionAssistantTool("mcptest_find") })
	res, handled := h.CallTool(ctx, "server", "sess-race", "mcptest_find", json.RawMessage(`{"query":"after"}`), true)
	if !handled || res.IsError {
		t.Fatalf("mcptest_find after the concurrent test: handled=%v %+v", handled, res)
	}
	if n := countMCPToolCalls(t, callLog, "mcptest_find"); n == 0 {
		t.Fatal("the concurrent dispatch test expected the fixture to receive mcptest_find calls")
	}
}
