package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"

	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestEvidencePlans(t *testing.T) {
	for _, mode := range []string{modeMain, modeTools, modeNormal} {
		cfg := defaultExtConfig()
		cfg.EvidenceMode = mode
		plan := cfg.evidencePlan()
		if plan.Mode != mode || plan.Readonly != (mode != modeNormal) || (plan.ReadScopes != nil) != (mode == modeTools) || cfg.diagnosticEnabled() != (mode != modeNormal) {
			t.Fatal(plan)
		}
		if mode == modeTools && (len(plan.ReadScopes["tools"]) != 1 || plan.ReadScopes["tools"][0] != diagnosticTool) {
			t.Fatal(plan)
		}
		want := map[string][]string{
			modeMain:   {diagnosticTool, "authorized read-only CLI", "this run’s sanitized summary", "Never assign an empty task"},
			modeTools:  {"Persona MCP", "unknown tool", "stop immediately", `kind="blocked"`, "never guess aliases or retry approval"},
			modeNormal: {"readonly=false", "Persona permissions and approvals", "Queries only", "read-only behavior depends on instructions"},
		}
		for _, phrase := range want[mode] {
			if !strings.Contains(plan.Instruction, phrase) {
				t.Errorf("%s instruction missing %q", mode, phrase)
			}
		}
		ev := buildOncallTriggerAssistantEvent(oncallTriggerEventInput{ChatID: "demo", MessageID: "demo"}, cfg)
		if !strings.Contains(ev.ActionHint, plan.Instruction) || !strings.Contains(ev.ActionHint, "feishuoncall_complete") {
			t.Fatal(ev.ActionHint)
		}
	}
}
func diagnosticFixture(t *testing.T, text string) (*extensionApp, diagnosticRequest) {
	t.Helper()
	a := newExtensionApp("test")
	cfg := defaultExtConfig()
	cfg.EvidenceMode = modeMain
	cfg.DataDir = t.TempDir()
	var err error
	a.store, err = openOncallStore(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	a.cfg = cfg
	a.bot = newFeishuBot(a.store, cfg, &fakeEventSender{})
	t.Cleanup(a.close)
	a.bot.customLarkAPI = func(context.Context, string, string, map[string]string, map[string]any) (map[string]any, error) {
		t.Error("unexpected outbound message")
		return nil, nil
	}
	c, err := a.store.CreateCase(createCaseInput{ChatID: "oc_demo", Title: "diagnosis"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := a.store.CreateRun(createRunInput{CaseID: c.ID})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.store.CreatePersonaJob(createPersonaJobInput{CaseID: c.ID, RunID: r.ID, ChatID: c.ChatID, TriggerText: text, callerConversationID: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	return a, diagnosticRequest{CaseID: c.ID, RunID: r.ID, caller: "owner"}
}

func TestDiagnosticScope(t *testing.T) {
	const id = "trace_example_1000"
	const related = "trace_example_1002"
	a, q := diagnosticFixture(t, id)
	ids := []string{related, related + ";", "invalid"}
	if _, err := a.store.UpdateCase(q.CaseID, casePatch{LogIDs: &ids}); err != nil {
		t.Fatal(err)
	}
	q.Source = "trace"
	q.ID = id
	if !a.bot.canDiagnose(q) {
		t.Fatal("matching target refused")
	}
	for _, source := range []string{"logs", "trace"} {
		query := q
		query.Source, query.ID = source, related
		if a.bot.canDiagnose(query) {
			t.Fatalf("%s accepted a historical ID outside this trigger", source)
		}
	}
	alarm := q
	alarm.Source, alarm.ID = "alarm_rule", related
	if a.bot.canDiagnose(alarm) {
		t.Fatal("Case LogIDs must not expand alarm rule scope")
	}
	for _, key := range []string{"other", "trace_example_1001", id + ";", related + ";", "invalid", "", "--help"} {
		bad := q
		bad.ID = key
		if a.bot.canDiagnose(bad) {
			t.Fatal("unrelated target accepted")
		}
	}
	bad := q
	bad.CaseID = "another"
	if a.bot.canDiagnose(bad) {
		t.Fatal("wrong case allowed")
	}
	for _, job := range []createPersonaJobInput{
		{ChatID: "oc_other"},
		{ChatID: "oc_demo", ThreadID: "omt_other"},
	} {
		run, err := a.store.CreateRun(createRunInput{CaseID: q.CaseID})
		if err != nil {
			t.Fatal(err)
		}
		job.CaseID, job.RunID = q.CaseID, run.ID
		job.TriggerText, job.callerConversationID = related, "owner"
		if _, err := a.store.CreatePersonaJob(job); err != nil {
			t.Fatal(err)
		}
		query := q
		query.RunID, query.ID = run.ID, related
		if a.bot.canDiagnose(query) {
			t.Fatal("recorded LogID allowed a mismatched chat or thread")
		}
	}
	raw, _ := json.Marshal(q)
	if _, err := a.executeTool(context.Background(), diagnosticTool, append(raw[:len(raw)-1], []byte(`,"command":"untrusted"}`)...)); err == nil {
		t.Fatal("unknown field accepted")
	}
}

func TestDiagnosticBlockedCompletion(t *testing.T) {
	const id = "trace_example_1000"
	a, q := diagnosticFixture(t, id)
	q.Source, q.ID = "trace", id
	reply := fmt.Sprintf(`Blocked<ONCALL_META>{"run_id":%q,"kind":"clarification","tools":[{"name":"Bash","status":"error"},{"name":"Read","status":"ok"}]}</ONCALL_META>`, q.RunID)
	args, _ := json.Marshal(map[string]string{"case_ref": q.CaseID, "run_id": q.RunID, "reply_markdown": reply, "status": "verified"})
	out, err := a.mcpDo(context.Background(), wire.MCPToolDoParams{Contribution: "feishuoncall_complete", RequestID: "complete-test", Args: wire.MCPToolArguments(args)})
	if err != nil || !strings.Contains(out.Text, `"run_status":"failed"`) || !strings.Contains(out.Text, `"ok":false`) {
		t.Fatalf("reply %v %v", out, err)
	}
	r, _ := a.store.GetRun(q.RunID)
	j, _ := a.store.GetPersonaJobByRun(q.RunID)
	c, _ := a.store.GetCase(q.CaseID)
	if r.Status != "failed" || j.Status != "failed" || c.Status != "open" || a.bot.canDiagnose(q) {
		t.Fatal(r, j, c)
	}
}

func TestExtensionHomeStable(t *testing.T) {
	t.Run("fresh_empty_env_uses_persona_extension_data", func(t *testing.T) {
		clearSandboxEnvs(t)
		extData := t.TempDir()
		userHome := t.TempDir()
		t.Setenv("PERSONA_EXTENSION_DATA", extData)
		t.Setenv("FEISHU_ONCALL_DATA_DIR", "")
		t.Setenv("FEISHU_ONCALL_SOCKET_PATH", "~/feishu-oncall.sock")
		t.Setenv("HOME", userHome)

		res := resolveExtensionHome()
		if res.Home != extData || res.LegacyFallback {
			t.Fatalf("fresh env: got %+v, want Home=%q LegacyFallback=false", res, extData)
		}
		cfg := defaultExtConfig()
		if cfg.SocketPath() != filepath.Join(extData, "feishu-oncall.sock") || !strings.HasPrefix(cfg.DBPath(), extData+string(filepath.Separator)) || !strings.Contains(strings.Join(buildLarkSubprocessEnv(), "\n"), "HOME="+extData) {
			t.Fatalf("unexpected bot data root: sock=%q db=%q", cfg.SocketPath(), cfg.DBPath())
		}
	})

	t.Run("initialized_extension_data_keeps_its_location", func(t *testing.T) {
		for _, initKind := range []string{"db", "lark-cli"} {
			t.Run(initKind, func(t *testing.T) {
				clearSandboxEnvs(t)
				extData := t.TempDir()
				userHome := t.TempDir()
				// Legacy host ALSO has old state, simulating an already-migrated machine.
				seedLegacyDB(t, userHome)
				seedLarkCLIDir(t, userHome)
				if initKind == "db" {
					seedLegacyDB(t, extData)
				} else {
					seedLarkCLIDir(t, extData)
				}
				t.Setenv("PERSONA_EXTENSION_DATA", extData)
				t.Setenv("FEISHU_ONCALL_DATA_DIR", "")
				t.Setenv("FEISHU_ONCALL_SOCKET_PATH", "~/feishu-oncall.sock")
				t.Setenv("HOME", userHome)

				res := resolveExtensionHome()
				if res.Home != extData || res.LegacyFallback {
					t.Fatalf("initialized new dir (%s): got %+v, want Home=%q LegacyFallback=false", initKind, res, extData)
				}
				cfg := defaultExtConfig()
				if cfg.SocketPath() != filepath.Join(extData, "feishu-oncall.sock") || !strings.HasPrefix(cfg.DBPath(), extData+string(filepath.Separator)) || !strings.Contains(strings.Join(buildLarkSubprocessEnv(), "\n"), "HOME="+extData) {
					t.Fatalf("initialized new dir drifted: sock=%q db=%q", cfg.SocketPath(), cfg.DBPath())
				}
				cmd := exec.Command("true")
				cmd.Env = buildLarkSubprocessEnv()
				applyLarkEventWorkdir(cmd)
				if runtime.GOOS == "linux" && cmd.Dir != extData {
					t.Fatalf("expected linux workdir=%q, got %q", extData, cmd.Dir)
				}
			})
		}
	})

	t.Run("sandbox_always_uses_persona_extension_data", func(t *testing.T) {
		clearSandboxEnvs(t)
		extData := t.TempDir()
		userHome := t.TempDir()
		seedLegacyDB(t, userHome)
		seedLarkCLIDir(t, userHome)
		t.Setenv("PERSONA_EXTENSION_SANDBOX", "1")
		t.Setenv("PERSONA_EXTENSION_DATA", extData)
		t.Setenv("FEISHU_ONCALL_DATA_DIR", "")
		t.Setenv("FEISHU_ONCALL_SOCKET_PATH", "~/feishu-oncall.sock")
		t.Setenv("HOME", userHome)

		res := resolveExtensionHome()
		if res.Home != extData || res.LegacyFallback {
			t.Fatalf("sandboxed env: got %+v, want Home=%q LegacyFallback=false", res, extData)
		}
		cfg := defaultExtConfig()
		if cfg.SocketPath() != filepath.Join(extData, "feishu-oncall.sock") || !strings.HasPrefix(cfg.DBPath(), extData+string(filepath.Separator)) {
			t.Fatalf("sandboxed env fell back unexpectedly: sock=%q db=%q", cfg.SocketPath(), cfg.DBPath())
		}
	})

	t.Run("only_legacy_extension_ledger_can_select_user_home", func(t *testing.T) {
		for _, legacyKind := range []string{"db", "lark-cli"} {
			t.Run(legacyKind, func(t *testing.T) {
				clearSandboxEnvs(t)
				extData := t.TempDir()
				userHome := t.TempDir()
				if legacyKind == "db" {
					seedLegacyDB(t, userHome)
				} else {
					seedLarkCLIDir(t, userHome)
				}
				t.Setenv("PERSONA_EXTENSION_DATA", extData)
				t.Setenv("FEISHU_ONCALL_DATA_DIR", "")
				t.Setenv("FEISHU_ONCALL_SOCKET_PATH", "~/feishu-oncall.sock")
				t.Setenv("HOME", userHome)

				res := resolveExtensionHome()
				if legacyKind == "lark-cli" {
					cfg := defaultExtConfig()
					if res.Home != extData || res.LegacyFallback || cfg.SocketPath() != filepath.Join(extData, "feishu-oncall.sock") || !strings.HasPrefix(cfg.DBPath(), extData+string(filepath.Separator)) || !strings.Contains(strings.Join(buildLarkSubprocessEnv(), "\n"), "HOME="+extData) {
						t.Fatalf("unrelated CLI directory selected host home: %+v", res)
					}
					return
				}
				if res.Home != userHome || !res.LegacyFallback {
					t.Fatalf("legacy host (%s): got %+v, want Home=%q LegacyFallback=true", legacyKind, res, userHome)
				}
				cfg := defaultExtConfig()
				if cfg.SocketPath() != filepath.Join(userHome, "feishu-oncall.sock") || !strings.HasPrefix(cfg.DBPath(), userHome+string(filepath.Separator)) || !strings.Contains(strings.Join(buildLarkSubprocessEnv(), "\n"), "HOME="+userHome) {
					t.Fatalf("legacy fallback paths wrong: sock=%q db=%q", cfg.SocketPath(), cfg.DBPath())
				}
				// Ensure applyLarkEventWorkdir does not override HOME back to empty extData.
				cmd := exec.Command("true")
				cmd.Env = buildLarkSubprocessEnv()
				applyLarkEventWorkdir(cmd)
				if cmd.Dir != "" {
					t.Fatalf("legacy fallback must not set cmd.Dir to extData, got %q", cmd.Dir)
				}
				// Health output emits a clear compatibility hint without leaking host paths.
				a := newExtensionApp("诊断助手")
				a.disableConsumers = true
				a.customBotLarkAPI = makeMockBotLarkAPI(nil)
				t.Cleanup(a.close)
				rawCfg, _ := json.Marshal(map[string]any{
					"app_id":                  "cli_demo_legacy_compat",
					"mention_watcher_enabled": false,
					"data_dir":                t.TempDir(),
				})
				if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: rawCfg}}, nil); err != nil {
					t.Fatalf("init: %v", err)
				}
				out, err := a.mcpCall(context.Background(), wire.MCPToolCallParams{Contribution: "feishuoncall_health"})
				if err != nil {
					t.Fatalf("feishuoncall_health: %v", err)
				}
				if !strings.Contains(out.Text, "兼容提示：") || !strings.Contains(out.Text, "PERSONA_EXTENSION_DATA") {
					t.Fatalf("expected legacy compat hint in health output:\n%s", out.Text)
				}
			})
		}
	})

	t.Run("explicit_data_dir_and_socket_path_overrides_win", func(t *testing.T) {
		clearSandboxEnvs(t)
		extData := t.TempDir()
		userHome := t.TempDir()
		customData := filepath.Join(t.TempDir(), "custom-data")
		customSock := filepath.Join(t.TempDir(), "custom.sock")
		seedLegacyDB(t, userHome)
		t.Setenv("PERSONA_EXTENSION_DATA", extData)
		t.Setenv("FEISHU_ONCALL_DATA_DIR", customData)
		t.Setenv("FEISHU_ONCALL_SOCKET_PATH", customSock)
		t.Setenv("HOME", userHome)

		cfg := defaultExtConfig()
		if cfg.DBPath() != filepath.Join(customData, "oncall.db") {
			t.Fatalf("FEISHU_ONCALL_DATA_DIR override failed: got %q, want %q", cfg.DBPath(), filepath.Join(customData, "oncall.db"))
		}
		if cfg.SocketPath() != customSock {
			t.Fatalf("FEISHU_ONCALL_SOCKET_PATH override failed: got %q, want %q", cfg.SocketPath(), customSock)
		}
		if defaultSocketPath() != customSock {
			t.Fatalf("defaultSocketPath override failed: got %q, want %q", defaultSocketPath(), customSock)
		}
	})
}
func clearSandboxEnvs(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"PERSONA_EXTENSION_SANDBOXED",
		"PERSONA_EXTENSION_SANDBOX",
		"PERSONA_SANDBOX",
		"PERSONA_AGENT_SANDBOX",
		"PERSONA_AGENT_SANDBOXED",
	} {
		t.Setenv(k, "")
	}
}

func seedLegacyDB(t *testing.T, root string) {
	t.Helper()
	dbPath := filepath.Join(root, ".local", "share", "feishu-oncall-agent", "oncall.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, []byte("sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func seedLarkCLIDir(t *testing.T, root string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, ".lark-cli"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestDiagnosticMCPCallByEvidenceMode(t *testing.T) {
	const id = "trace_example_1001"
	a, q := diagnosticFixture(t, id+" rule_id=rule-example log_example_demo")
	path := filepath.Join(t.TempDir(), "reader")
	shim := `#!/bin/sh
[ "$#" -eq 4 ] && [ "$1" = "--source" ] && [ "$3" = "--id" ] && [ -z "$TEST_PRIVATE" ] || exit 2
printf '{"id":"%s","status":"ok","count":5,"errors":1,"raw":"example-body"}' "$4"
`
	t.Setenv("TEST_PRIVATE", "must stay private")
	if err := os.WriteFile(path, []byte(shim), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := &a.bot.cfg
	if _, err := q.query(context.Background(), *cfg); err == nil {
		t.Fatal("unconfigured adapter accepted")
	}
	cfg.DiagnosticCommands = fmt.Sprintf(`{"logs":%q,"trace":%q,"alarm_rule":%q}`, path, path, path)
	if got := cfg.diagnosticHealth(); got != "logs=visible trace=visible alarm_rule=visible" {
		t.Fatal(got)
	}
	cfg.EvidenceMode = modeTools
	bindArgs, _ := json.Marshal(map[string]string{"case_ref": q.CaseID, "run_id": q.RunID, "persona_session_id": "worker"})
	bind := wire.MCPToolDoParams{Contribution: "feishuoncall_bind_session", RequestID: "bind-example", ConversationID: "other", Args: bindArgs}
	if _, err := a.mcpDo(t.Context(), bind); err == nil {
		t.Fatal("another conversation could bind the worker")
	}
	bind.ConversationID = "owner"
	bind.RequestID = "bind-owner"
	result, err := a.mcpDo(t.Context(), bind)
	var auth struct {
		Grant string `json:"grant"`
	}
	if err != nil || json.Unmarshal([]byte(result.Text), &auth) != nil || auth.Grant == "" {
		t.Fatalf("missing diagnostic grant: %v", err)
	}
	for _, src := range []string{"logs", "trace", "alarm_rule"} {
		q.Source, q.ID = src, id
		if src == "logs" {
			q.ID = "log_example_demo"
		}
		if src == "alarm_rule" {
			q.ID = "rule-example"
		}
		for _, mode := range []string{modeMain, modeTools, modeNormal} {
			cfg.EvidenceMode = mode
			q.Grant = ""
			req := wire.MCPToolCallParams{Contribution: diagnosticTool, ConversationID: "owner"}
			if mode == modeTools {
				q.Grant = auth.Grant
				req.ConversationID = ""
			}
			req.Args, _ = json.Marshal(q)
			denied := req
			denied.ConversationID = "other"
			if _, err := a.mcpCall(t.Context(), denied); err == nil {
				t.Fatal("unrelated conversation accepted")
			}
			if mode == modeTools {
				for _, fake := range []string{"", "unknown"} {
					bad := q
					bad.Grant = fake
					denied.ConversationID = ""
					denied.Args, _ = json.Marshal(bad)
					if _, err := a.mcpCall(t.Context(), denied); err == nil {
						t.Fatal("invalid diagnostic grant accepted")
					}
				}
			}
			out, err := a.mcpCall(context.Background(), req)
			if mode == modeNormal {
				if err == nil {
					t.Fatal("ordinary mode permitted diagnostic")
				}
				continue
			}
			if err != nil || !strings.Contains(out.Text, `"count":5`) || strings.Contains(out.Text, "example-body") {
				t.Fatalf("%s: %v %v", src, out, err)
			}
		}
	}
}
func TestDiagnosticSummary(t *testing.T) {
	q := diagnosticRequest{Source: "logs", ID: "log_example"}
	for _, raw := range []string{`{}`, `{"id":"other","status":"ok"}`, `{"id":"log_example","status":"private"}`, `{"id":"log_example","status":"ok","count":1,"errors":2}`, `{"id":"log_example","status":"ok","count":-1}`} {
		if _, err := q.summary([]byte(raw)); err == nil {
			t.Fatal(raw)
		}
	}
	var out diagnosticOutput
	if _, err := out.Write(make([]byte, 65537)); err == nil {
		t.Fatal("oversize accepted")
	}
	for _, raw := range []string{`{"logs":"reader"}`, `{"other":"/bin/example"}`, `null`, `[]`} {
		if _, err := (extConfig{DiagnosticCommands: raw}).adapters(); err == nil {
			t.Fatal(raw)
		}
	}
}

func TestPlaybookPreservesControls(t *testing.T) {
	cfg := defaultExtConfig()
	if cfg.EvidenceMode != modeMain || cfg.MentionWatcherEnabled {
		t.Fatal("unexpected defaults")
	}
	cfg.Playbook = "Check queue depth. " + strings.Repeat("x", 2400)
	ev := buildOncallTriggerAssistantEvent(oncallTriggerEventInput{ChatID: "oc_example_group", MessageID: "om_example_message"}, cfg)
	if !strings.Contains(ev.Body, "Check queue depth.") || !strings.Contains(ev.ActionHint, diagnosticTool) || !strings.Contains(ev.ActionHint, "feishuoncall_complete") {
		t.Fatal("missing guidance or controls")
	}
}

func TestDiagnosticIDsAreSourceSpecific(t *testing.T) {
	for _, tc := range []struct {
		trigger, source, id string
		allowed             bool
	}{
		{"queue failure", "alarm_rule", "queue", false},
		{"rule_id=demo_1234", "alarm_rule", "demo_1234", true},
		{"rule_id=demo_1234.more", "alarm_rule", "demo_1234", false},
		{"log_id=abc123", "logs", "abc123", true},
		{"trace_id=abc123", "logs", "abc123", false},
		{"trace_example_demo", "logs", "trace_example_demo", false},
		{"log_example_demo", "trace", "log_example_demo", false},
		{"req_example_demo", "logs", "req_example_demo", true},
		{"unrelated_id=trace_example_demo", "trace", "trace_example_demo", false},
		{"rule_id=log_example_demo", "logs", "log_example_demo", false},
		{"trace_id=demo_1234", "trace", "demo_1234", true},
		{"rule_id=demo_1234", "other", "demo_1234", false},
	} {
		if got := (diagnosticRequest{Source: tc.source, ID: tc.id}).inScope(tc.trigger); got != tc.allowed {
			t.Errorf("%+v: got %v", tc, got)
		}
	}
}
