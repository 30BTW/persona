package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// configureIsolated configures the test node while blocking external host Claude config directories discovered
// from live processes outside the test's temporary HOME. CleanClaudeDirPatterns rejects "/" (blocks everything),
// so block the top-level user directories ("/Users", "/home", "/root") while keeping the test's /tmp HOME intact.
func configureIsolated(n *testNode, managed ...proto.ManagedLauncher) {
	n.t.Helper()
	cfg := map[string]any{
		"engine":              "none",
		"machine_id":          "box",
		"claude_dirs_blocked": []string{"/Users", "/home", "/root"},
		"codex": map[string]any{
			"homes":       []string{n.codexHome},
			"legacy_home": n.codexHome,
			"discovery":   false,
		},
	}
	n.must("node.configure", cfg)
	if len(managed) > 0 {
		n.must("launchers.managed", map[string]any{"launchers": managed})
	}
	if n.engine != "" {
		n.must("engine.use", map[string]any{"engine": n.engine})
	}
	n.must("sessions.list", map[string]any{})
}

// runSideStartCase opens a record-based side chat on a running Claude terminal session and returns the
// captured Claude start command line. It fails if no start command line was captured, preventing vacuous
// negative assertions on an empty string.
func runSideStartCase(t *testing.T, parentID, cwdName, echoModel, question string, saved map[string]any, wantRow func(proto.Session) bool, managed ...proto.ManagedLauncher) string {
	t.Helper()
	n := startNodeWith(t, nil, saved)
	startSystemPATH(t)
	h := n.listenTerminal()
	home := os.Getenv("HOME")
	cwd := filepath.Join(home, cwdName)
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	cwdJSON, _ := json.Marshal(cwd)
	writeClaudeTranscript(t, home, cwd, parentID,
		`{"type":"user","uuid":"u1","sessionId":"`+parentID+`","timestamp":"`+now+`","cwd":`+string(cwdJSON)+`,"message":{"role":"user","content":"hello"}}`,
		`{"type":"assistant","uuid":"a1","sessionId":"`+parentID+`","timestamp":"`+now+`","message":{"role":"assistant","model":"`+echoModel+`","content":[{"type":"text","text":"working"}]}}`,
	)
	h.setScreen(claudeScreenFixture(t, "claude-2.1.312-empty-162.txt"),
		claudeScreenFixture(t, "claude-2.1.312-empty-162.ansi"))
	h.configureClaude(parentID, proto.StatusWorking, cwd)

	var mu sync.Mutex
	var capturedLine, startedSID string
	h.setBeforeAnswer(func(method string, params json.RawMessage) {
		switch method {
		case "pane.send_input":
			line := startScriptClaudeLine(h.startScript())
			if line == "" {
				return
			}
			sid := flagValue(line, "--session-id")
			mu.Lock()
			capturedLine, startedSID = line, sid
			mu.Unlock()
			if sid != "" {
				h.configureClaude(sid, proto.StatusIdle, cwd)
			}
		case "agent.prompt":
			var asked struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(params, &asked)
			mu.Lock()
			sid := startedSID
			mu.Unlock()
			if sid != "" {
				textJSON, _ := json.Marshal(asked.Text)
				if err := appendClaudeTranscriptE(home, cwd, sid,
					`{"type":"user","uuid":"u-side","sessionId":"`+sid+`","timestamp":"`+time.Now().UTC().Format(time.RFC3339Nano)+`","cwd":`+string(cwdJSON)+`,"message":{"role":"user","content":`+string(textJSON)+`}}`,
				); err != nil {
					t.Errorf("write side transcript: %v", err)
				}
				h.configureClaude(sid, proto.StatusWorking, cwd)
			}
		}
	})
	configureIsolated(n, managed...)

	n.untilRow("working parent row", parentID, wantRow)

	got := n.ask("session.fork", parentID, map[string]any{
		"side": true,
		"text": question,
		"lang": "en",
	})
	if got.code != "" || got.result == "" {
		t.Fatalf("session.fork side failed: %+v", got)
	}
	n.until("side prompt typed", func() bool {
		return len(h.typedMethods("agent.prompt")) >= 1
	})

	mu.Lock()
	line := capturedLine
	mu.Unlock()
	if !strings.Contains(line, "HERDR_AGENT=claude") || flagValue(line, "--session-id") == "" {
		t.Fatalf("failed to capture Claude start command line, got: %q", line)
	}
	return line
}

// latestStatePutModel returns the last state.put model recorded for sessionID.
func latestStatePutModel(t *testing.T, n *testNode, sessionID string) string {
	t.Helper()
	var model string
	found := false
	for _, ev := range n.events("state.put") {
		var put struct {
			SessionID string `json:"session_id"`
			State     struct {
				Model string `json:"model"`
			} `json:"state"`
		}
		if json.Unmarshal([]byte(ev), &put) == nil && put.SessionID == sessionID {
			model = put.State.Model
			found = true
		}
	}
	if !found {
		t.Fatalf("no state.put recorded for session %s", sessionID)
	}
	return model
}

// Opening a side chat beside a running Claude Code session takes the record-based sideStart path.
// When a custom gateway echoes a backend snapshot ID in the transcript (parent.Model) that differs from the
// session's launch route ID (RequestedModel / sessionState.Model), the side chat MUST launch with the
// requested route ID, never the gateway echo (#10125), and must preserve matching ModelEffort.
func TestSideStartPreservesRequestedModelOverGatewayEcho(t *testing.T) {
	const (
		parentID   = "c1111111-1111-4111-8111-111111111111"
		routeModel = "provider/routed-model"
		echoModel  = "model-snapshot-261118"
	)

	line := runSideStartCase(t, parentID, "gw-proj", echoModel, "Quick side question", map[string]any{
		parentID: map[string]any{
			"launcher":     "claude",
			"model":        routeModel,
			"model_effort": "high",
		},
	}, func(row proto.Session) bool {
		return row.Status == proto.StatusWorking &&
			row.Model == echoModel &&
			row.RequestedModel != nil &&
			*row.RequestedModel == routeModel
	})

	if !strings.Contains(line, "--model "+routeModel) {
		t.Fatalf("side start command must pass requested route model %q, got:\n%s", routeModel, line)
	}
	if strings.Contains(line, echoModel) {
		t.Fatalf("side start command leaked gateway echo model %q:\n%s", echoModel, line)
	}
	if !strings.Contains(line, "--effort high") {
		t.Fatalf("side start command dropped matching ModelEffort 'high' due to echo mismatch, got:\n%s", line)
	}
}

// On a managed non-Claude-default gateway launcher where the parent explicitly runs a Claude-named model route
// (e.g. provider/claude-sonnet-5-5), sideStart must mark explicit_model so claudeAliasRequest does not strip
// the explicit model back to the gateway's default model.
func TestSideStartPreservesExplicitClaudeModelOnManagedGateway(t *testing.T) {
	const (
		parentID     = "c2222222-2222-4222-8222-222222222222"
		gatewayName  = "custom-gw"
		defaultModel = "provider/default-non-claude"
		chosenModel  = "provider/claude-sonnet-5-5"
		echoModel    = "model-snapshot-261118"
	)

	managed := proto.ManagedLauncher{
		Name:    gatewayName,
		Kind:    "api",
		API:     "messages",
		BaseURL: "https://gateway.example.invalid",
		APIKey:  "sk-test-placeholder",
		Model:   defaultModel,
		Models:  []proto.ProviderModel{{ID: defaultModel}, {ID: chosenModel}},
	}

	line := runSideStartCase(t, parentID, "managed-gw-proj", echoModel, "Side question on managed gateway", map[string]any{
		parentID: map[string]any{
			"launcher":     gatewayName,
			"model":        chosenModel,
			"model_effort": "high",
		},
	}, func(row proto.Session) bool {
		return row.Status == proto.StatusWorking &&
			row.Launcher == gatewayName &&
			row.Model == echoModel &&
			row.RequestedModel != nil &&
			*row.RequestedModel == chosenModel
	}, managed)

	if !strings.Contains(line, "--model "+chosenModel) {
		t.Fatalf("managed gateway side start must preserve explicit model %q, got:\n%s", chosenModel, line)
	}
	if strings.Contains(line, echoModel) {
		t.Fatalf("managed gateway side start leaked gateway echo model %q:\n%s", echoModel, line)
	}
	if !strings.Contains(line, "--effort high") {
		t.Fatalf("managed gateway side start dropped matching ModelEffort 'high', got:\n%s", line)
	}
}

// When a running Claude Code session explicitly follows the launcher default (RequestedModel == ""),
// opening a side chat must omit --model instead of falling back to the gateway-echoed parent.Model.
func TestSideStartOmitsModelWhenParentFollowsLauncherDefault(t *testing.T) {
	const (
		parentID  = "c3333333-3333-4333-8333-333333333333"
		echoModel = "model-snapshot-261118"
	)

	line := runSideStartCase(t, parentID, "default-proj", echoModel, "Side question on default model", map[string]any{
		parentID: map[string]any{
			"launcher": "claude",
			"model":    "",
		},
	}, func(row proto.Session) bool {
		return row.Status == proto.StatusWorking &&
			row.Model == echoModel &&
			row.RequestedModel != nil &&
			*row.RequestedModel == ""
	})

	if strings.Contains(line, "--model") {
		t.Fatalf("side start must omit --model when parent RequestedModel is empty launcher default, got:\n%s", line)
	}
	if strings.Contains(line, echoModel) {
		t.Fatalf("side start leaked gateway echo model %q:\n%s", echoModel, line)
	}
}

// An unrecorded/external running Claude session (no Persona state, RequestedModel == nil) safely falls back
// to the transcript-reported model when starting a record-based side chat.
func TestSideStartExternalSessionFallsBackToReportedModel(t *testing.T) {
	const (
		parentID      = "c4444444-4444-4444-8444-444444444444"
		reportedModel = "claude-sonnet-4-6"
	)

	line := runSideStartCase(t, parentID, "ext-proj", reportedModel, "Side question on external session", nil,
		func(row proto.Session) bool {
			return row.Status == proto.StatusWorking &&
				row.Model == reportedModel &&
				row.RequestedModel == nil
		})

	if !strings.Contains(line, "--model "+reportedModel) {
		t.Fatalf("external side start should fall back to reported model %q, got:\n%s", reportedModel, line)
	}
}

// When a runtime session switches models via session.modes (e.g. from model-a to model-b, or back to "default"),
// the node persists the confirmed switch so a subsequent record-based side chat inherits the switched model
// (or omits model for default) rather than the stale initial model or gateway echo.
func TestSideStartRuntimeReflectsConfirmedModeSwitchAndDefaultReset(t *testing.T) {
	const (
		parentID     = "pi-parent-1"
		sideID1      = "pi-side-1"
		sideID2      = "pi-side-2"
		initialModel = "provider/model-a"
		switched     = "provider/model-b"
		echoModel    = "model-b-snapshot-261118"
	)

	n := startNodeWith(t, nil, map[string]any{
		parentID: map[string]any{
			"launcher":     "pi",
			"model":        initialModel,
			"model_effort": "high",
			"cwd":          "/w/pi",
		},
	})
	configureIsolated(n)

	var mu sync.Mutex
	var startModels, startEfforts []string
	rt := n.connect(plugin{
		id:   "pi",
		caps: map[string]bool{"send": true, "start": true, "modes": true, "model": true},
		answer: func(_ *pluginConn, method string, params json.RawMessage) (any, error) {
			switch method {
			case "session.modes":
				return map[string]any{"ok": true, "model": echoModel}, nil
			case "session.start":
				var p struct {
					Model  string `json:"model"`
					Effort string `json:"effort"`
				}
				_ = json.Unmarshal(params, &p)
				mu.Lock()
				startModels = append(startModels, p.Model)
				startEfforts = append(startEfforts, p.Effort)
				id := sideID1
				if len(startModels) > 1 {
					id = sideID2
				}
				mu.Unlock()
				return map[string]any{
					"session": map[string]any{
						"session_id": id,
						"agent":      "pi",
						"launcher":   "pi",
						"status":     proto.StatusIdle,
						"cwd":        "/w/pi",
						"model":      echoModel,
					},
				}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		},
	})
	rt.tell("runtime.sessions", map[string]any{"sessions": []map[string]any{{
		"session_id": parentID,
		"agent":      "pi",
		"launcher":   "pi",
		"status":     proto.StatusWorking,
		"cwd":        "/w/pi",
		"model":      echoModel,
	}}})
	n.untilRow("pi parent listed", parentID, func(row proto.Session) bool {
		return row.Status == proto.StatusWorking && row.Model == echoModel
	})

	// 1. Switch model via session.modes to provider/model-b (while runtime echoes model-b-snapshot-261118).
	if modeGot := n.ask("session.modes", parentID, map[string]any{"model": switched}); modeGot.code != "" || modeGot.result == "" {
		t.Fatalf("session.modes to %s failed: %+v", switched, modeGot)
	}
	if gotModel := latestStatePutModel(t, n, parentID); gotModel != switched {
		t.Fatalf("parent state.Model after session.modes = %q, want %q", gotModel, switched)
	}

	got1 := n.ask("session.fork", parentID, map[string]any{
		"side": true,
		"text": "Side question after live model switch",
		"lang": "en",
	})
	if got1.code != "" || got1.result == "" {
		t.Fatalf("session.fork side 1 failed: %+v", got1)
	}

	// 2. Switch back to launcher default ("default"): stale model and ModelEffort must clear, and side chat must send empty model.
	if modeGot := n.ask("session.modes", parentID, map[string]any{"model": "default"}); modeGot.code != "" || modeGot.result == "" {
		t.Fatalf("session.modes to default failed: %+v", modeGot)
	}
	if gotModel := latestStatePutModel(t, n, parentID); gotModel != "" {
		t.Fatalf("parent state.Model after default reset = %q, want empty", gotModel)
	}

	got2 := n.ask("session.fork", parentID, map[string]any{
		"side": true,
		"text": "Side question after default reset",
		"lang": "en",
	})
	if got2.code != "" || got2.result == "" {
		t.Fatalf("session.fork side 2 failed: %+v", got2)
	}

	mu.Lock()
	gotStarts := append([]string(nil), startModels...)
	gotEfforts := append([]string(nil), startEfforts...)
	mu.Unlock()
	if len(gotStarts) != 2 || gotStarts[0] != switched || gotStarts[1] != "" {
		t.Fatalf("side session.start models = %v, want [%q, \"\"] (not %q or %q)", gotStarts, switched, initialModel, echoModel)
	}
	if len(gotEfforts) != 2 || gotEfforts[0] != "" || gotEfforts[1] != "" {
		t.Fatalf("stale ModelEffort leaked across model switches: %v", gotEfforts)
	}
}

// Forking a runtime session whose Claude transcript reports a gateway-echoed model preserves the parent's
// persisted RequestedModel / sessionState.Model instead of writing the gateway echo onto the forked state record.
func TestForkRuntimeTranscriptPreservesStateModelOverGatewayEcho(t *testing.T) {
	const (
		parentID   = "rt-parent-1"
		transcript = "c5555555-5555-4555-8555-555555555555"
		routeModel = "provider/routed-model"
		echoModel  = "model-snapshot-261118"
	)

	n := startNodeWith(t, nil, map[string]any{
		parentID: map[string]any{
			"launcher": "acme-claude",
			"model":    routeModel,
		},
	})
	home := os.Getenv("HOME")
	cwd := filepath.Join(home, "rt-proj")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	cwdJSON, _ := json.Marshal(cwd)
	writeClaudeTranscript(t, home, cwd, transcript,
		`{"type":"user","uuid":"u1","sessionId":"`+transcript+`","timestamp":"`+now+`","cwd":`+string(cwdJSON)+`,"message":{"role":"user","content":"remember APPLE"}}`,
		`{"type":"assistant","uuid":"a1","sessionId":"`+transcript+`","timestamp":"`+now+`","message":{"role":"assistant","model":"`+echoModel+`","stop_reason":"end_turn","content":[{"type":"text","text":"OK"}]}}`,
	)
	configureIsolated(n)

	rt := n.connect(plugin{id: "acme", caps: map[string]bool{"send": true}})
	rt.tell("runtime.sessions", map[string]any{"sessions": []map[string]any{{
		"session_id": parentID,
		"agent":      "claude",
		"launcher":   "acme-claude",
		"status":     proto.StatusIdle,
		"cwd":        cwd,
		"model":      echoModel,
		"transcript": transcript,
	}}})
	n.untilRow("runtime session with gateway echo", parentID, func(row proto.Session) bool {
		return row.Model == echoModel && row.CanFork
	})

	got := n.ask("session.fork", parentID, nil)
	if got.code != "" || got.result == "" {
		t.Fatalf("session.fork runtime transcript failed: %+v", got)
	}
	var res struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(got.result), &res); err != nil || res.SessionID == "" {
		t.Fatalf("unexpected fork result %s: %v", got.result, err)
	}

	if forkedModel := latestStatePutModel(t, n, res.SessionID); forkedModel != routeModel {
		t.Fatalf("forked runtime session state.Model = %q, want %q (not gateway echo %q)", forkedModel, routeModel, echoModel)
	}
}

// Forking an idle runtime session with caps.fork=true preserves the parent's persisted launch model
// rather than overwriting it with the forked row's echoed model.
func TestForkOnRuntimePreservesParentRequestedModelOverEcho(t *testing.T) {
	const (
		parentID   = "forkrt-parent-1"
		branchID   = "forkrt-branch-1"
		routeModel = "provider/routed-model"
		echoModel  = "model-snapshot-261118"
	)

	n := startNodeWith(t, nil, map[string]any{
		parentID: map[string]any{
			"launcher": "forkrt",
			"model":    routeModel,
			"cwd":      "/w/forkrt",
		},
	})
	configureIsolated(n)

	rt := n.connect(plugin{
		id:   "forkrt",
		caps: map[string]bool{"send": true, "fork": true},
		answer: func(_ *pluginConn, method string, _ json.RawMessage) (any, error) {
			if method == "session.fork" {
				return map[string]any{
					"session_id": branchID,
					"session": map[string]any{
						"session_id": branchID,
						"agent":      "claude",
						"launcher":   "forkrt",
						"status":     proto.StatusIdle,
						"cwd":        "/w/forkrt",
						"model":      echoModel,
					},
				}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	})
	rt.tell("runtime.sessions", map[string]any{"sessions": []map[string]any{{
		"session_id": parentID,
		"agent":      "claude",
		"launcher":   "forkrt",
		"status":     proto.StatusIdle,
		"cwd":        "/w/forkrt",
		"model":      echoModel,
	}}})
	n.untilRow("runtime parent ready to fork", parentID, func(row proto.Session) bool {
		return row.Model == echoModel && row.CanFork
	})

	got := n.ask("session.fork", parentID, nil)
	if got.code != "" || got.result == "" {
		t.Fatalf("session.fork on runtime failed: %+v", got)
	}

	if forkedModel := latestStatePutModel(t, n, branchID); forkedModel != routeModel {
		t.Fatalf("forkOnRuntime state.Model = %q, want %q (not gateway echo %q)", forkedModel, routeModel, echoModel)
	}
}

// Forking a runtime session whose parent explicitly follows the launcher default (state.Model == "")
// must keep state.Model empty on the branch rather than adopting the runtime row's gateway-echoed model.
func TestForkOnRuntimeKeepsLauncherDefaultOverEcho(t *testing.T) {
	const (
		parentID  = "forkrt-default-parent"
		branchID  = "forkrt-default-branch"
		echoModel = "model-snapshot-261118"
	)

	n := startNodeWith(t, nil, map[string]any{
		parentID: map[string]any{
			"launcher": "forkrt",
			"model":    "",
			"cwd":      "/w/forkrt-default",
		},
	})
	configureIsolated(n)

	rt := n.connect(plugin{
		id:   "forkrt",
		caps: map[string]bool{"send": true, "fork": true},
		answer: func(_ *pluginConn, method string, _ json.RawMessage) (any, error) {
			if method == "session.fork" {
				return map[string]any{
					"session_id": branchID,
					"session": map[string]any{
						"session_id": branchID,
						"agent":      "claude",
						"launcher":   "forkrt",
						"status":     proto.StatusIdle,
						"cwd":        "/w/forkrt-default",
						"model":      echoModel,
					},
				}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	})
	rt.tell("runtime.sessions", map[string]any{"sessions": []map[string]any{{
		"session_id": parentID,
		"agent":      "claude",
		"launcher":   "forkrt",
		"status":     proto.StatusIdle,
		"cwd":        "/w/forkrt-default",
		"model":      echoModel,
	}}})
	n.untilRow("runtime default-model parent ready to fork", parentID, func(row proto.Session) bool {
		return row.Model == echoModel && row.CanFork
	})

	got := n.ask("session.fork", parentID, nil)
	if got.code != "" || got.result == "" {
		t.Fatalf("session.fork on runtime failed: %+v", got)
	}

	if forkedModel := latestStatePutModel(t, n, branchID); forkedModel != "" {
		t.Fatalf("forkOnRuntime default-model state.Model = %q, want empty launcher default (not gateway echo %q)", forkedModel, echoModel)
	}
}

// Starting a new runtime session with empty model or explicit "default" alias (launcher default) must persist
// state.Model == "" rather than adopting the runtime's echoed model; and if the runtime returns instead.model
// (rejecting an unsupported model), the rejected model must not be persisted.
func TestRuntimeStartDefaultAndInsteadModelPersistence(t *testing.T) {
	const (
		defaultSID      = "rt-start-default-1"
		defaultAliasSID = "rt-start-default-alias-1"
		insteadSID      = "rt-start-instead-1"
		echoModel       = "model-snapshot-261118"
		rejectedMod     = "gpt-unsupported"
		acceptedMod     = "provider/accepted-default"
	)

	n := startNode(t, nil)
	configureIsolated(n)

	n.connect(plugin{
		id:   "startrt",
		caps: map[string]bool{"send": true, "start": true},
		answer: func(_ *pluginConn, method string, params json.RawMessage) (any, error) {
			if method != "session.start" {
				return map[string]any{"ok": true}, nil
			}
			var p struct {
				Model string `json:"model"`
			}
			_ = json.Unmarshal(params, &p)
			if p.Model == rejectedMod {
				return map[string]any{
					"session": map[string]any{
						"session_id": insteadSID,
						"agent":      "claude",
						"launcher":   "startrt",
						"status":     proto.StatusIdle,
						"cwd":        "/w/startrt",
						"model":      acceptedMod,
					},
					"instead": map[string]any{
						"model": rejectedMod,
					},
				}, nil
			}
			sid := defaultSID
			if p.Model == "default" {
				sid = defaultAliasSID
			}
			return map[string]any{
				"session": map[string]any{
					"session_id": sid,
					"agent":      "claude",
					"launcher":   "startrt",
					"status":     proto.StatusIdle,
					"cwd":        "/w/startrt",
					"model":      echoModel,
				},
			}, nil
		},
	})

	gotDefault := n.call("session.start", map[string]any{
		"launcher": "startrt",
		"cwd":      "/w/startrt",
		"prompt":   "hello default",
	})
	if gotDefault.code != "" || gotDefault.result == "" {
		t.Fatalf("default runtime start failed: %+v", gotDefault)
	}
	if m := latestStatePutModel(t, n, defaultSID); m != "" {
		t.Fatalf("default runtime start state.Model = %q, want empty launcher default (not echo %q)", m, echoModel)
	}

	gotAlias := n.call("session.start", map[string]any{
		"launcher": "startrt",
		"cwd":      "/w/startrt",
		"model":    "default",
		"prompt":   "hello default alias",
	})
	if gotAlias.code != "" || gotAlias.result == "" {
		t.Fatalf("default-alias runtime start failed: %+v", gotAlias)
	}
	if m := latestStatePutModel(t, n, defaultAliasSID); m != "" {
		t.Fatalf("default-alias runtime start state.Model = %q, want empty launcher default (not echo %q)", m, echoModel)
	}

	gotInstead := n.call("session.start", map[string]any{
		"launcher": "startrt",
		"cwd":      "/w/startrt",
		"model":    rejectedMod,
		"prompt":   "hello instead",
	})
	if gotInstead.code != "" || gotInstead.result == "" {
		t.Fatalf("instead runtime start failed: %+v", gotInstead)
	}
	if m := latestStatePutModel(t, n, insteadSID); m != acceptedMod {
		t.Fatalf("instead runtime start state.Model = %q, want accepted %q (not rejected %q)", m, acceptedMod, rejectedMod)
	}
}

// Forking an offline Persona-started Claude session that followed the launcher default (state.Model == "")
// must keep state.Model empty on the branch rather than copying the transcript's gateway-echoed model.
func TestForkOfflineLauncherDefaultDoesNotAdoptGatewayEcho(t *testing.T) {
	const (
		parentID  = "c6666666-6666-4666-8666-666666666666"
		echoModel = "model-snapshot-261118"
	)

	n := startNodeWith(t, nil, map[string]any{
		parentID: map[string]any{
			"launcher": "claude",
			"model":    "",
		},
	})
	home := os.Getenv("HOME")
	cwd := filepath.Join(home, "offline-default-proj")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	cwdJSON, _ := json.Marshal(cwd)
	writeClaudeTranscript(t, home, cwd, parentID,
		`{"type":"user","uuid":"u1","sessionId":"`+parentID+`","timestamp":"`+now+`","cwd":`+string(cwdJSON)+`,"message":{"role":"user","content":"remember MANGO"}}`,
		`{"type":"assistant","uuid":"a1","sessionId":"`+parentID+`","timestamp":"`+now+`","message":{"role":"assistant","model":"`+echoModel+`","stop_reason":"end_turn","content":[{"type":"text","text":"OK"}]}}`,
	)
	configureIsolated(n)

	got := n.ask("session.fork", parentID, nil)
	if got.code != "" || got.result == "" {
		t.Fatalf("session.fork offline failed: %+v", got)
	}
	var res struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(got.result), &res); err != nil || res.SessionID == "" {
		t.Fatalf("unexpected fork result %s: %v", got.result, err)
	}

	if forkedModel := latestStatePutModel(t, n, res.SessionID); forkedModel != "" {
		t.Fatalf("offline default-model fork state.Model = %q, want empty launcher default (not gateway echo %q)", forkedModel, echoModel)
	}
}

// assistant.aside record fallback on a running Claude assistant conversation that follows the launcher default
// (RequestedModel == "", state.Model == "") must return empty Model (and non-empty record/launcher) rather than
// leaking the gateway-echoed transcript model.
func TestAssistantAsideRecordFallbackKeepsLauncherDefaultOverEcho(t *testing.T) {
	const (
		asideID   = "c8888888-8888-4888-8888-888888888888"
		echoModel = "model-snapshot-261118"
	)

	n := startNode(t, nil)
	configureIsolated(n)
	const busyEchoScript = fakeClaudeStart + `
echo '{"type":"system","subtype":"init"}'
while IFS= read -r line; do
  case "$line" in
    *'"type":"control_request"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      echo "{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":\"$id\"}}" ;;
    *'"type":"user"'*)
      echo '{"type":"assistant","message":{"role":"assistant","model":"model-snapshot-261118","content":[{"type":"text","text":"working"}]},"session_id":"x"}' ;;
  esac
done
`
	installStartClaude(t, busyEchoScript)
	dir := startAssistantDir()
	sent := n.call("assistant.send", map[string]any{
		"launcher": "claude",
		"cwd":      dir,
		"text":     "start long task",
		"model":    "",
	})
	out := startAssistantReplyOf(t, sent)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	dirJSON, _ := json.Marshal(dir)
	writeClaudeTranscript(t, os.Getenv("HOME"), dir, out.SessionID,
		`{"type":"user","uuid":"u1","sessionId":"`+out.SessionID+`","timestamp":"`+now+`","cwd":`+string(dirJSON)+`,"message":{"role":"user","content":"start long task"}}`,
		`{"type":"assistant","uuid":"a1","sessionId":"`+out.SessionID+`","timestamp":"`+now+`","message":{"role":"assistant","model":"`+echoModel+`","content":[{"type":"tool_use","id":"t1","name":"Read","input":{}}]}}`,
	)
	n.must("sessions.list", map[string]any{})
	n.untilRow("busy assistant parent with echoed model and empty RequestedModel", out.SessionID, func(row proto.Session) bool {
		return row.Status == proto.StatusWorking &&
			row.Model == echoModel &&
			row.RequestedModel != nil &&
			*row.RequestedModel == ""
	})

	got := n.ask("assistant.aside", out.SessionID, map[string]any{
		"new_session_id": asideID,
		"title":          "Side question",
	})
	if got.code != "" || got.result == "" {
		t.Fatalf("assistant.aside failed: %+v", got)
	}
	var res struct {
		SessionID string `json:"session_id"`
		Record    string `json:"record"`
		Agent     string `json:"agent"`
		Launcher  string `json:"launcher"`
		Parent    string `json:"parent"`
		Model     string `json:"model"`
	}
	if err := json.Unmarshal([]byte(got.result), &res); err != nil {
		t.Fatalf("decode assistant.aside result %s: %v", got.result, err)
	}
	if res.SessionID != "" {
		t.Fatalf("expected record fallback (empty SessionID), got forked session %q", res.SessionID)
	}
	if res.Parent != out.SessionID || res.Agent != "claude" || res.Launcher != "claude" || !strings.Contains(res.Record, "start long task") {
		t.Fatalf("unexpected record fallback payload: %+v", res)
	}
	if res.Model != "" {
		t.Fatalf("assistant.aside record fallback leaked echoed model %q, want empty launcher default", res.Model)
	}
}

// On Cursor ACP, normalizeCursorACPModelParam turns model="default" into "", so handleModes keeps the session's
// current model (and may still apply a requested effort). Persisted state and subsequent side chats must match the
// bridge's actual confirmed (model, effort) rather than clearing Model to "" with stale effort.
func TestSideStartCursorUnappliedDefaultModeKeepsBridgeModelAndEffort(t *testing.T) {
	const (
		parentID     = "cursor-cli-11111111-2222-4333-8444-555555555555"
		sideID1      = "cursor-cli-side-1"
		sideID2      = "cursor-cli-side-2"
		initialModel = "gemini-4-neon-high"
		lowModel     = "gemini-4-neon-low"
	)

	n := startNodeWith(t, nil, map[string]any{
		parentID: map[string]any{
			"launcher":     "cursor",
			"cwd":          "/w/cursor",
			"model":        initialModel,
			"model_effort": "high",
		},
	})
	configureIsolated(n)

	var (
		mu           sync.Mutex
		curModel     = initialModel
		curEffort    = "high"
		startModels  []string
		startEfforts []string
	)
	rt := n.connect(plugin{
		id:   "cursor",
		caps: map[string]bool{"send": true, "start": true, "modes": true, "model": true},
		answer: func(pc *pluginConn, method string, params json.RawMessage) (any, error) {
			switch method {
			case "session.modes":
				var p struct {
					Model  string `json:"model"`
					Effort string `json:"effort"`
				}
				_ = json.Unmarshal(params, &p)
				// Mirror cursorACPBridge.handleModes: model="default" normalizes to "" (no-op on model),
				// while an explicit effort still switches the canonical model & effort.
				mu.Lock()
				if strings.EqualFold(strings.TrimSpace(p.Effort), "low") {
					curModel, curEffort = lowModel, "low"
				}
				m, e := curModel, curEffort
				mu.Unlock()
				pc.tell("runtime.sessions", map[string]any{"sessions": []map[string]any{{
					"session_id": parentID,
					"agent":      "cursor",
					"launcher":   "cursor",
					"status":     proto.StatusWorking,
					"cwd":        "/w/cursor",
					"model":      m,
					"effort":     e,
				}}})
				return map[string]any{
					"ok":              true,
					"applied":         "now",
					"changed":         true,
					"permission_mode": proto.ModeDefault,
					"model":           m,
					"effort":          e,
				}, nil
			case "session.start":
				var p struct {
					Model  string `json:"model"`
					Effort string `json:"effort"`
				}
				_ = json.Unmarshal(params, &p)
				mu.Lock()
				startModels = append(startModels, p.Model)
				startEfforts = append(startEfforts, p.Effort)
				sid := sideID1
				if len(startModels) > 1 {
					sid = sideID2
				}
				mu.Unlock()
				return map[string]any{
					"session": map[string]any{
						"session_id": sid,
						"agent":      "cursor",
						"launcher":   "cursor",
						"status":     proto.StatusIdle,
						"cwd":        "/w/cursor",
						"model":      p.Model,
						"effort":     p.Effort,
					},
				}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		},
	})
	rt.tell("runtime.sessions", map[string]any{"sessions": []map[string]any{{
		"session_id": parentID,
		"agent":      "cursor",
		"launcher":   "cursor",
		"status":     proto.StatusWorking,
		"cwd":        "/w/cursor",
		"model":      initialModel,
		"effort":     "high",
	}}})
	n.untilRow("cursor parent listed", parentID, func(row proto.Session) bool {
		return row.Status == proto.StatusWorking && row.Model == initialModel
	})

	// 1. model="default" without effort: Cursor bridge keeps gemini-4-neon-high / high; state and side chat must keep it too.
	if modeGot := n.ask("session.modes", parentID, map[string]any{"model": "default"}); modeGot.code != "" || modeGot.result == "" {
		t.Fatalf("session.modes(default) failed: %+v", modeGot)
	}
	if got1 := n.ask("session.fork", parentID, map[string]any{"side": true, "text": "Side 1", "lang": "en"}); got1.code != "" || got1.result == "" {
		t.Fatalf("session.fork side 1 failed: %+v", got1)
	}

	// 2. model="default" + effort="low": Cursor bridge applies effort="low" and returns gemini-4-neon-low / low.
	if modeGot := n.ask("session.modes", parentID, map[string]any{"model": "default", "effort": "low"}); modeGot.code != "" || modeGot.result == "" {
		t.Fatalf("session.modes(default, low) failed: %+v", modeGot)
	}
	if gotModel := latestStatePutModel(t, n, parentID); gotModel != lowModel {
		t.Fatalf("parent state.Model after (default, low) = %q, want %q", gotModel, lowModel)
	}
	if got2 := n.ask("session.fork", parentID, map[string]any{"side": true, "text": "Side 2", "lang": "en"}); got2.code != "" || got2.result == "" {
		t.Fatalf("session.fork side 2 failed: %+v", got2)
	}

	mu.Lock()
	gotStarts := append([]string(nil), startModels...)
	gotEfforts := append([]string(nil), startEfforts...)
	mu.Unlock()
	if len(gotStarts) != 2 || gotStarts[0] != initialModel || gotStarts[1] != lowModel {
		t.Fatalf("cursor side start models = %v, want [%q, %q]", gotStarts, initialModel, lowModel)
	}
	if len(gotEfforts) != 2 || gotEfforts[0] != "high" || gotEfforts[1] != "low" {
		t.Fatalf("cursor side start efforts = %v, want [high low]", gotEfforts)
	}
}
