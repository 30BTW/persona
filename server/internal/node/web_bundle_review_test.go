package node

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/pelletier/go-toml/v2"
)

func decodeWebBundleReview(raw []byte, cliID string) extwire.WebBundleReviewResult {
	result, _ := readWebBundleReview(bytes.NewReader(raw), "claude", cliID)
	return result
}

func decodeCodexWebBundleReview(raw []byte) extwire.WebBundleReviewResult {
	result, _ := readWebBundleReview(bytes.NewReader(raw), "codex", "")
	return result
}

func decodeAgyWebBundleReview(raw []byte) extwire.WebBundleReviewResult {
	result, _ := readWebBundleReview(bytes.NewReader(raw), agyAgent, "")
	return result
}

func claudeReviewEvents(id string) (string, string) {
	init := fmt.Sprintf(`{"type":"system","subtype":"init","session_id":%q,"tools":["StructuredOutput"],"mcp_servers":[],"skills":[]}`, id)
	pass := fmt.Sprintf(`{"type":"result","subtype":"success","session_id":%q,"is_error":false,"stop_reason":"tool_use","structured_output":{"verdict":"PASS","summary":"Reviewed the sealed files.","findings":[]}}`, id)
	return init, pass
}

func TestWebBundleReviewRequiresIsolatedStructuredCompletion(t *testing.T) {
	id := string(extwire.WebBundleReviewSessionID([10]byte{1}))
	init, pass := claudeReviewEvents(id)
	for _, c := range []struct {
		name, stream string
		verdict      extwire.WebBundleVerdict
		failure      extwire.WebBundleReviewFailure
	}{
		{"pass", init + "\n" + pass, extwire.WebBundlePass, ""},
		{"high risk", init + "\n" + strings.Replace(pass, `"PASS"`, `"HIGH_RISK"`, 1), extwire.WebBundleHighRisk, ""},
		{"model incomplete", init + "\n" + strings.Replace(pass, `"PASS"`, `"INCOMPLETE"`, 1), extwire.WebBundleIncomplete, ""},
		{"chat text", init + "\n" + fmt.Sprintf(`{"type":"assistant","session_id":%q,"message":{"content":[{"type":"text","text":%q}]}}`, id, pass), extwire.WebBundleIncomplete, extwire.ReviewTruncated},
		{"without init", pass, extwire.WebBundleIncomplete, extwire.ReviewIsolation},
		{"unexpected tool", strings.Replace(init, `"StructuredOutput"`, `"StructuredOutput","Bash"`, 1) + "\n" + pass, extwire.WebBundleIncomplete, extwire.ReviewIsolation},
		{"loaded MCP", strings.Replace(init, `"mcp_servers":[]`, `"mcp_servers":[{"name":"addon"}]`, 1) + "\n" + pass, extwire.WebBundleIncomplete, extwire.ReviewIsolation},
		{"loaded plugin", strings.TrimSuffix(init, "}") + `,"plugins":[{"path":"/fixture/plugin"}]}` + "\n" + pass, extwire.WebBundleIncomplete, extwire.ReviewIsolation},
		{"unexpected tool in turn", init + "\n" + fmt.Sprintf(`{"type":"assistant","session_id":%q,"message":{"content":[{"type":"tool_use","name":"Agent"}]}}`, id) + "\n" + pass, extwire.WebBundleIncomplete, extwire.ReviewIsolation},
		{"other session", init + "\n" + strings.Replace(pass, id, "different-session", 1), extwire.WebBundleIncomplete, extwire.ReviewTruncated},
		{"truncated", init + "\n" + pass[:len(pass)-1], extwire.WebBundleIncomplete, extwire.ReviewTruncated},
		{"token limit", init + "\n" + strings.Replace(pass, `"tool_use"`, `"max_tokens"`, 1), extwire.WebBundleIncomplete, extwire.ReviewTruncated},
		{"duplicate result", init + "\n" + pass + "\n" + pass, extwire.WebBundleIncomplete, extwire.ReviewTruncated},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := decodeWebBundleReview([]byte(c.stream), id)
			if got.Verdict != c.verdict || got.Failure != c.failure {
				t.Fatalf("got %+v, want %s/%s", got, c.verdict, c.failure)
			}
		})
	}
}

func TestWebBundleReviewStreamsClaudeOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell CLI fixture")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	node := &Node{home: dir}
	req := webBundleReviewFixture()
	req.Launcher = "claude"
	id := string(req.Run.Job.Binding.SessionID)
	init, pass := claudeReviewEvents(id)
	thinking := fmt.Sprintf(`{"type":"system","subtype":"thinking_tokens","session_id":%q,"tokens":1,"padding":%q}`, id, strings.Repeat("x", 96))
	tool := fmt.Sprintf(`{"type":"assistant","session_id":%q,"message":{"content":[{"type":"tool_use","name":"Bash"}]}}`, id)
	const events = 16466
	if events*(len(thinking)+1) <= 3<<20 {
		t.Fatal("fixture must exceed 3 MiB")
	}
	noise := filepath.Join(dir, "thinking")
	if err := os.WriteFile(noise, []byte(strings.Repeat(thinking+"\n", events)), 0o600); err != nil {
		t.Fatal(err)
	}
	emit := func(line string) string { return "printf '%s\\n' " + shellQuote(line) + "\n" }
	stream := "cat " + shellQuote(noise) + "\n"
	for _, test := range []struct {
		name, body string
		failure    extwire.WebBundleReviewFailure
	}{
		{"long thinking", stream + emit(pass), ""},
		{"foreign heartbeat", emit(strings.Replace(thinking, id, "other", 1)) + emit(pass), extwire.ReviewTruncated},
		{"tool before flood", emit(tool) + strings.Repeat(stream, 12) + emit(pass), extwire.ReviewIsolation},
		{"deadline before EOF", emit(pass) + "exec sleep 30", extwire.ReviewTimeout},
		{"nonzero exit", emit(pass) + "exit 1", extwire.ReviewUnavailable},
		{"isolation diagnostic", "echo 'unknown option: isolation' >&2\nexit 2", extwire.ReviewIsolation},
	} {
		t.Run(test.name, func(t *testing.T) {
			script := "#!/bin/sh\nset -e\ncat >/dev/null\n" + emit(init) + test.body
			if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			request := req
			if test.failure == extwire.ReviewTimeout {
				request.Run.Job.ExpiresAt = time.Now().Add(250 * time.Millisecond)
			}
			got, err := node.webBundleReview(t.Context(), request)
			if err != nil || got.Result.Failure != test.failure || test.failure == "" && got.Result.Verdict != extwire.WebBundlePass {
				t.Fatalf("review: %+v %v, want failure %q", got.Result, err, test.failure)
			}
		})
	}
}

func TestWebBundleReviewStreamLimits(t *testing.T) {
	init, pass := claudeReviewEvents("test")
	prefix := init + "\n" + pass + "\n"
	const event = `{"type":"system","subtype":"thinking_tokens","session_id":"test"}`
	line := func(size int) string {
		return event + strings.Repeat(" ", size-len(event))
	}
	maxLine := line(webBundleReviewLineLimit)
	for _, test := range []struct {
		name  string
		input io.Reader
		want  extwire.WebBundleReviewFailure
	}{
		{"exact line", strings.NewReader(maxLine + "\n"), ""},
		{"oversized line", strings.NewReader(maxLine + " \n"), extwire.ReviewTruncated},
		{"oversized final read with EOF", iotest.DataErrReader(strings.NewReader(maxLine + " ")), extwire.ReviewTruncated},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := io.MultiReader(strings.NewReader(prefix), test.input)
			got, _ := readWebBundleReview(input, "claude", "test")
			if got.Failure != test.want {
				t.Fatalf("got %+v, want failure %q", got, test.want)
			}
		})
	}
	chunk := line(webBundleReviewLineLimit-1) + "\n"
	for _, extra := range []int{0, 1} {
		readers := []io.Reader{strings.NewReader(prefix)}
		remaining := webBundleReviewStreamLimit + extra - len(prefix)
		for remaining > len(chunk) {
			readers = append(readers, strings.NewReader(chunk))
			remaining -= len(chunk)
		}
		readers = append(readers, strings.NewReader(line(remaining-1)+"\n"))
		got, _ := readWebBundleReview(io.MultiReader(readers...), "claude", "test")
		if extra == 0 && got.Verdict != extwire.WebBundlePass || extra == 1 && got.Failure != extwire.ReviewTruncated {
			t.Fatalf("stream limit + %d: %+v", extra, got)
		}
	}
}

func TestWebBundleReviewReasoningStreamsRequireCleanEOF(t *testing.T) {
	const pass = `{"verdict":"PASS","summary":"Reviewed.","findings":[]}`
	for _, test := range []struct{ agent, stream string }{
		{"codex", codexReviewStream(pass, strings.Repeat(`{"type":"item.updated","item":{"type":"reasoning"}}`+"\n", 6000))},
		{agyAgent, agyReviewStream(pass, strings.Repeat(`{"event":"step_update","step_update":{"step_type":"thinking"}}`+"\n", 6000))},
	} {
		t.Run(test.agent, func(t *testing.T) {
			got, _ := readWebBundleReview(strings.NewReader(test.stream), test.agent, "")
			if got.Verdict != extwire.WebBundlePass {
				t.Fatalf("reasoning stream: %+v", got)
			}
			input := io.MultiReader(strings.NewReader(test.stream+"\n"), iotest.ErrReader(io.ErrUnexpectedEOF))
			got, _ = readWebBundleReview(input, test.agent, "")
			if got.Failure != extwire.ReviewTruncated {
				t.Fatalf("read error after completion: %+v", got)
			}
		})
	}
}

func TestWebBundleReviewNodeDoesNotExposeOrResumeItsSession(t *testing.T) {
	n := &Node{}
	id := string(extwire.WebBundleReviewSessionID([10]byte{10}))
	arg := func(key string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{%q:%q,"text":"hello"}`, key, id))
	}
	for _, c := range []struct{ method, key string }{
		{"assistant.send", "session_id"}, {"assistant.send", "new_session_id"},
		{"session.send", "session_id"}, {"session.start", "resume_session_id"},
	} {
		if _, err := n.handleMethod(context.Background(), c.method, arg(c.key)); err != errWebBundleReviewSession {
			t.Fatalf("%s with %s: %v", c.method, c.key, err)
		}
	}
	args := webBundleReviewArgs(id, "Review this page.")
	for _, flag := range []string{"--bare", "--strict-mcp-config", "--no-session-persistence", "--disable-slash-commands", "--json-schema"} {
		if !hasArg(args, flag) {
			t.Fatalf("restricted launcher missing %s", flag)
		}
	}
	if !hasArg(args, "--tools") || argAfter(args, "--tools") != "" || argAfter(args, "--session-id") != id {
		t.Fatal("wrong tool surface or native session ID")
	}
}

func TestWebBundleReviewFailsClosedWithoutAnIsolatedLauncherOrCompleteFiles(t *testing.T) {
	req := webBundleReviewFixture()
	n := &Node{home: t.TempDir()}
	req.Launcher = "unsupported-launcher"
	got, err := n.webBundleReview(t.Context(), req)
	if err != nil || got.Binding != req.Run.Job.Binding || got.Result.Verdict != extwire.WebBundleIncomplete || got.Result.Failure != extwire.ReviewIsolation {
		t.Fatalf("unsupported runtime completion: %+v %v", got, err)
	}
	delete(req.Run.Snapshot.Contents, req.Run.Snapshot.Entry)
	got, err = n.webBundleReview(t.Context(), req)
	if err != nil || got.Result.Verdict != extwire.WebBundleIncomplete || got.Result.Failure != extwire.ReviewMissing {
		t.Fatalf("missing evidence completion: %+v %v", got, err)
	}
}

func webBundleReviewFixture() extwire.WebBundleNodeReview {
	s := extwire.PageSnapshot{
		Identity: extwire.PageSnapshotIdentity{PageSnapshotRef: extwire.PageSnapshotRef{
			Owner: "fixture-owner", Manager: "assistant", ExtensionID: "example", PageID: "page",
		}, InstallID: "fixture-install"},
		Digest: extwire.PageDigest(strings.Repeat("a", 64)), Tier: extwire.WebBundleStatic, Entry: "index.html",
		Files:    []extwire.PageSnapshotFile{{Path: "index.html", SHA256: "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824", Bytes: 5}},
		Contents: map[string][]byte{"index.html": []byte("hello")}, ActionContract: extwire.NewPageActionContract(nil),
		StaticScanSummary: extwire.StaticScanSummary{Findings: []string{`<tag>untrusted & quoted</tag>`}},
	}
	b := extwire.WebBundleReviewBinding{Identity: s.Identity, ActivationID: "active", Digest: s.Digest, JobID: "job",
		MachineID: "fixture-computer", SessionID: extwire.WebBundleReviewSessionID([10]byte{2}), RunID: "run"}
	return extwire.WebBundleNodeReview{
		Run:  extwire.WebBundleReviewRun{Snapshot: s, Job: extwire.WebBundleReviewJob{Binding: b, ExpiresAt: time.Now().Add(time.Minute)}},
		Lang: "en", Model: "fixture-model", Effort: "high",
	}
}

func TestWebBundleReviewStartsOnlyIsolatedLocalCommands(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell CLI fixtures")
	}
	const verdict = `{"verdict":"PASS","summary":"Reviewed the sealed page.","findings":[]}`
	for _, agent := range []string{"codex", "agy"} {
		t.Run(agent, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(dir, "original-agy"))
			n := &Node{home: dir}
			req := webBundleReviewFixture()
			req.Launcher = agent
			exe := filepath.Join(dir, agent)
			settings := shellQuote(filepath.Join(dir, "settings"))
			home := shellQuote(filepath.Join(dir, "home"))
			writeCLI := func(stream, instrument string) {
				t.Helper()
				script := "#!/bin/sh\nset -eu\n" + instrument + "\ncat > " + shellQuote(filepath.Join(dir, "input")) +
					"\nprintf '%s\\n' \"$@\" > " + shellQuote(filepath.Join(dir, "args")) +
					"\npwd > " + shellQuote(filepath.Join(dir, "cwd")) + "\nprintf '%s\\n' " + shellQuote(stream) + "\n"
				if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			var stream, instrument string
			var flags []string
			if agent == "codex" {
				isolateModelRunCodexEnv(t)
				n.dir = dir
				t.Setenv("CODEX_HOME", filepath.Join(dir, "original codex"))
				t.Setenv("OPENAI_API_KEY", "fixture-key")
				t.Setenv("OPENAI_BASE_URL", "https://gateway.example.com/v1")
				if err := os.Mkdir(os.Getenv("CODEX_HOME"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(os.Getenv("CODEX_HOME"), "auth.json"), []byte(`{"fixture":true}`), 0o600); err != nil {
					t.Fatal(err)
				}
				req.Model, req.Effort = "gpt-5.4", "high"
				stream = codexReviewStream(verdict, "")
				flags = []string{"--ephemeral", "--ignore-rules", "--json", "read-only",
					"shell_tool", "hooks", "plugins", "multi_agent", "current_time_reminder", "-m", req.Model}
				instrument = `if [ "$*" = "debug models --bundled" ]; then
  test -z "${OPENAI_API_KEY-}" && test ! -e "$CODEX_HOME/auth.json" || exit 3
  printf '%s\n' '{"models":[{"slug":"gpt-5.4","apply_patch_tool_type":"freeform","experimental_supported_tools":["clock"],"multi_agent_version":"v2"}]}'
  exit 0
fi
test "$OPENAI_API_KEY" = 'fixture-key'
test "$(cat "$CODEX_HOME/auth.json")" = '{"fixture":true}'
printf '%s' "$CODEX_HOME" > ` + home + `
cp "$CODEX_HOME/config.toml" ` + shellQuote(filepath.Join(dir, "config.toml")) + `
cp "$CODEX_HOME/models.json" ` + settings
			} else {
				req.Model, req.Effort = "gemini-4-neon-high", ""
				stream = agyReviewStream(verdict, "")
				flags = []string{"--agent", agyModelRunAgentName, "--disable-slash-commands", "--settings", "stream-json", "--model", req.Model}
				instrument = `test "$AGY_CLI_DISABLE_AUTO_UPDATE" = true
cp settings.json ` + settings + `
cat .agents/agents/persona-model-run/agent.md >> ` + settings + `
printf '%s' "$HOME" > ` + home
			}
			writeCLI(stream, instrument)
			got, err := n.webBundleReview(t.Context(), req)
			if err != nil || got.Binding != req.Run.Job.Binding || got.Result.Verdict != extwire.WebBundlePass {
				t.Fatalf("review: %+v %v", got, err)
			}
			read := func(name string) string {
				t.Helper()
				data, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			args := strings.Fields(read("args"))
			if agent == "codex" {
				checkCodexExecArgs(t, args)
				if _, err := os.Stat(read("home")); !os.IsNotExist(err) || filepath.Dir(read("home")) != dir {
					t.Fatal("review must clean up its node-local Codex home")
				}
				var config map[string]any
				if err := toml.Unmarshal([]byte(read("config.toml")), &config); err != nil {
					t.Fatal(err)
				}
				provider := config["model_providers"].(map[string]any)[config["model_provider"].(string)].(map[string]any)
				if config["project_doc_max_bytes"] != int64(0) || config["model_reasoning_effort"] != "high" ||
					config["model_catalog_json"] != filepath.Join(read("home"), "models.json") || provider["base_url"] != os.Getenv("OPENAI_BASE_URL") ||
					provider["env_key"] != "OPENAI_API_KEY" || strings.Contains(read("config.toml"), "fixture-key") {
					t.Fatal("review lost its isolation or gateway settings")
				}
				for _, name := range []string{"experimental_request_user_input", "update_plan"} {
					if config["tools"].(map[string]any)[name].(map[string]any)["enabled"] != false {
						t.Errorf("%s was not disabled", name)
					}
				}
			}
			for _, flag := range flags {
				if !hasArg(args, flag) {
					t.Errorf("missing argument %q in %q", flag, args)
				}
			}
			input := read("input")
			cwd := strings.TrimSpace(read("cwd"))
			if _, err := os.Stat(cwd); !os.IsNotExist(err) {
				t.Fatalf("review directory still exists: %v", err)
			}
			if agent == "agy" {
				if hasArg(args, "--effort") {
					t.Fatalf("the Antigravity model ID already specifies its effort: %q", args)
				}
				var user struct {
					Message struct{ Content string }
				}
				if err := json.Unmarshal([]byte(input), &user); err != nil {
					t.Fatalf("decode Antigravity input: %v", err)
				}
				input = user.Message.Content
				for _, setting := range []string{"tools: []", "mcpServers: []", "commandExecutionPolicy: off", "plugins: []",
					"inheritMcp: false", "inheritCustomizations: false", `"deny"`, `"command(*)"`, `"mcp(*)"`} {
					if !strings.Contains(read("settings"), setting) {
						t.Errorf("missing Antigravity setting %q", setting)
					}
				}
				// The fake reports its working directory as found on disk and HOME as it was handed over: compare them
				// with links resolved (/var is /private/var on macOS).
				if home, want := read("home"), filepath.Join(cwd, "agy-home"); home == "" || evalPath(home) != evalPath(want) {
					t.Fatal("Antigravity ran outside its disposable home")
				}
			} else if catalog := read("settings"); !strings.Contains(catalog, `"experimental_supported_tools":[]`) ||
				!strings.Contains(catalog, `"apply_patch_tool_type":null`) || !strings.Contains(catalog, `"multi_agent_version":"disabled"`) ||
				!strings.Contains(catalog, `"slug":"gpt-5.4"`) {
				t.Fatalf("Codex model catalog still allows tools or lost the model: %s", catalog)
			}
			var evidence map[string]json.RawMessage
			if err := json.Unmarshal([]byte(input), &evidence); err != nil || len(evidence) != 2 ||
				!strings.Contains(string(evidence["trusted_host_context"]), `"is_initial_install":true`) ||
				!strings.Contains(string(evidence["untrusted_bundle_files"]), `"data":"hello"`) ||
				strings.Contains(input, "<tag>") || strings.Contains(read("args"), "hello") {
				t.Fatal("separated and escaped review evidence must be sent only on stdin")
			}

			if err := os.WriteFile(exe, []byte("#!/bin/sh\nprintf 'unknown option: isolation\\n' >&2\nexit 2\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			if got, err := n.webBundleReview(t.Context(), req); err != nil || got.Result.Failure != extwire.ReviewIsolation {
				t.Fatalf("old CLI: %+v %v", got, err)
			}
		})
	}
}

func codexReviewStream(report, extra string) string {
	return fmt.Sprintf(`{"type":"thread.started","thread_id":"fixture"}
{"type":"turn.started"}
%s{"type":"item.completed","item":{"type":"agent_message","text":%q}}
{"type":"turn.completed"}`, extra, report)
}

func agyReviewStream(report, extra string) string {
	return fmt.Sprintf(`{"event":"init","init":{"agent":%q,"permission_mode":"strict","tools":["run_command","manage_task"]}}
%s{"event":"result","result":{"status":"SUCCESS","num_turns":1,"response":%q}}`, agyModelRunAgentName, extra, report)
}

func TestWebBundleReviewRejectsToolEventsFromCodexAndAgy(t *testing.T) {
	const pass = `{"verdict":"PASS","summary":"Reviewed.","findings":[]}`
	for _, test := range []struct {
		parse func([]byte) extwire.WebBundleReviewResult
		raw   string
	}{
		{decodeCodexWebBundleReview, codexReviewStream(pass, `{"type":"item.started","item":{"type":"command_execution"}}`+"\n")},
		{decodeCodexWebBundleReview, codexReviewStream(pass, `{"type":"item.completed","item":{"type":"mcp_tool_call"}}`+"\n")},
		{decodeAgyWebBundleReview, agyReviewStream(pass, `{"event":"step_update","step_update":{"step_type":"tool","tool_name":"run_command"}}`+"\n")},
		{decodeAgyWebBundleReview, strings.Replace(agyReviewStream(pass, ""), `"permission_mode":"strict"`, `"permission_mode":"always-proceed"`, 1)},
		{decodeAgyWebBundleReview, agyReviewStream(pass, `{"event":"step_update","step_update":{"step_type":"tool","tool_name":"manage_task"}}`+"\n")},
	} {
		if got := test.parse([]byte(test.raw)); got.Failure != extwire.ReviewIsolation {
			t.Fatalf("verdict from a tool-enabled stream: %+v", got)
		}
	}
}

// evalPath is path with the links of its deepest existing ancestor resolved: the fake's directory is gone by the
// time the test reads what it recorded.
func evalPath(path string) string {
	path = filepath.Clean(path)
	rest := ""
	for dir := path; ; dir = filepath.Dir(dir) {
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(r, rest)
		}
		if filepath.Dir(dir) == dir {
			return path
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}
