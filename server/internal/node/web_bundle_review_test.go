package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
)

func TestWebBundleReviewRequiresIsolatedStructuredCompletion(t *testing.T) {
	id := string(extwire.WebBundleReviewSessionID([10]byte{1}))
	init := fmt.Sprintf(`{"type":"system","subtype":"init","session_id":%q,"tools":["StructuredOutput"],"mcp_servers":[],"skills":[]}`, id)
	pass := fmt.Sprintf(`{"type":"result","subtype":"success","session_id":%q,"is_error":false,"stop_reason":"tool_use","structured_output":{"verdict":"PASS","summary":"Reviewed the sealed files.","findings":[]}}`, id)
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
				req.Model, req.Effort = "gpt-5.4", "high"
				stream = codexReviewStream(verdict, "")
				flags = []string{"--ephemeral", "--ignore-user-config", "--ignore-rules", "--json", "read-only",
					"shell_tool", "hooks", "plugins", "multi_agent", "mcp_servers={}", `approval_policy="never"`,
					"tools.experimental_request_user_input.enabled=false", "tools.update_plan.enabled=false",
					"-m", req.Model, `model_reasoning_effort="high"`}
				instrument = `if [ "$*" = "debug models --bundled" ]; then
  printf '%s\n' '{"models":[{"slug":"gpt-5.4","apply_patch_tool_type":"freeform","experimental_supported_tools":["clock"],"multi_agent_version":"v2"}]}'
  exit 0
fi
cp models.json ` + settings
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
				if read("home") != filepath.Join(cwd, "agy-home") {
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
