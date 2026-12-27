package hookreceipt

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

func TestExtractToolError(t *testing.T) {
	cases := []struct {
		name      string
		in        hookwire.Input
		wantScope string
		wantSig   string
		wantOK    bool
	}{
		{
			name: "bash git failure via error field",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "Bash",
				ToolInput:     hookwire.Payload(`{"command":"FOO=1 git status --short"}`),
				FailureDetail: "fatal: not a git repository (or any of the parent directories)",
			},
			wantScope: "cli:git",
			wantSig:   "fatal_not_a_git_repository_or_any_of_the_parent_directories",
			wantOK:    true,
		},
		{
			name: "bash docker failure via tool_response stderr",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "Bash",
				ToolInput:     hookwire.Payload(`{"command":"sudo docker ps"}`),
				ToolResponse:  hookwire.Payload(`{"stderr":"Cannot connect to the Docker daemon"}`),
			},
			wantScope: "runtime:docker",
			wantSig:   "cannot_connect_to_the_docker_daemon",
			wantOK:    true,
		},
		{
			name: "bash ssh failure maps to host scope",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "Bash",
				ToolInput:     hookwire.Payload(`{"command":"ssh build-box uname -a"}`),
				FailureDetail: "Permission denied (publickey).",
			},
			wantScope: "host:ssh",
			wantSig:   "permission_denied_publickey",
			wantOK:    true,
		},
		{
			name: "env assignment with slash value does not hijack scope",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "Bash",
				ToolInput:     hookwire.Payload(`{"command":"PATH=/usr/local/bin:$PATH TMPDIR=/tmp go test ./..."}`),
				FailureDetail: "exit status 1",
			},
			wantScope: "cli:go",
			wantSig:   "exit_status_1",
			wantOK:    true,
		},
		{
			name: "quoted env value with spaces is skipped cleanly",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "Bash",
				ToolInput:     hookwire.Payload(`{"command":"GOFLAGS=\"-p=2 -count=1\" go build ./..."}`),
				FailureDetail: "build failed",
			},
			wantScope: "cli:go",
			wantSig:   "build_failed",
			wantOK:    true,
		},
		{
			name: "env wrapper with unset flags and path env resolves inner cli",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "Bash",
				ToolInput:     hookwire.Payload(`{"command":"env -u http_proxy -u https_proxy PATH=/opt/bin gh pr list"}`),
				FailureDetail: "HTTP 502",
			},
			wantScope: "cli:gh",
			wantSig:   "http_502",
			wantOK:    true,
		},
		{
			name: "nice and sudo wrapper flags resolve inner commands",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "Bash",
				ToolInput:     hookwire.Payload(`{"command":"nice -n 19 sudo -u root -E docker ps"}`),
				FailureDetail: "permission denied",
			},
			wantScope: "runtime:docker",
			wantSig:   "permission_denied",
			wantOK:    true,
		},
		{
			name: "command and exec wrapper flags resolve inner shell or cli",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "Bash",
				ToolInput:     hookwire.Payload(`{"command":"command -p -- git status"}`),
				FailureDetail: "not a git repo",
			},
			wantScope: "cli:git",
			wantSig:   "not_a_git_repo",
			wantOK:    true,
		},
		{
			name: "exec -a wrapper resolves inner shell",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "Bash",
				ToolInput:     hookwire.Payload(`{"command":"exec -a mysh bash -c 'exit 1'"}`),
				FailureDetail: "exit status 1",
			},
			wantScope: "shell:bash",
			wantSig:   "exit_status_1",
			wantOK:    true,
		},
		{
			name: "persona binary behind wrapper falls back to shell scope",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "Bash",
				ToolInput:     hookwire.Payload(`{"command":"env -u http_proxy personad status"}`),
				FailureDetail: "connection refused",
			},
			wantScope: "shell:bash",
			wantSig:   "connection_refused",
			wantOK:    true,
		},
		{
			name: "wrapper flags without inner command fall back to shell scope",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "Bash",
				ToolInput:     hookwire.Payload(`{"command":"env -u http_proxy -i"}`),
				FailureDetail: "failed",
			},
			wantScope: "shell:bash",
			wantSig:   "failed",
			wantOK:    true,
		},
		{
			name: "persona MCP tool is skipped",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "mcp__persona__report_to_supervisor",
				ToolInput:     hookwire.Payload(`{"kind":"done"}`),
				FailureDetail: "invalid parameter",
			},
			wantOK: false,
		},
		{
			name: "user interrupt is skipped",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "Bash",
				ToolInput:     hookwire.Payload(`{"command":"go test ./..."}`),
				FailureDetail: "interrupted",
				IsInterrupt:   true,
			},
			wantOK: false,
		},
		{
			name: "non-shell tool is skipped",
			in: hookwire.Input{
				HookEventName: "PostToolUseFailure",
				ToolName:      "Read",
				ToolInput:     hookwire.Payload(`{"file_path":"/tmp/a"}`),
				FailureDetail: "no such file",
			},
			wantOK: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scope, sig, ok := ExtractToolError(tc.in)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (scope=%q sig=%q)", ok, tc.wantOK, scope, sig)
			}
			if !ok {
				return
			}
			if scope != tc.wantScope || sig != tc.wantSig {
				t.Fatalf("got (%q, %q), want (%q, %q)", scope, sig, tc.wantScope, tc.wantSig)
			}
		})
	}
}

func TestQueueToolErrorCapsDedupAndFailOpen(t *testing.T) {
	in := hookwire.Input{
		HookEventName: "PostToolUseFailure",
		SessionID:     wireids.SessionID("sess-1"),
		ToolName:      "Bash",
		ToolInput:     hookwire.Payload(`{"command":"git status"}`),
		FailureDetail: "fatal: not a git repository",
		Cwd:           "/tmp/work",
	}

	t.Run("attaches single <=256B antidote once per session and item", func(t *testing.T) {
		var q Queue
		oversized := "Run git with -C <repo-root>. " + strings.Repeat("extra ", 60)
		var methods []string
		call := func(_ context.Context, method string, req, out any) error {
			methods = append(methods, method)
			query := req.(assistantwire.ToolErrorRecallQuery)
			if query.ToolScope != "cli:git" || query.ErrorSig != "fatal_not_a_git_repository" {
				t.Fatalf("unexpected query: %+v", query)
			}
			*(out.(*assistantwire.ToolErrorRecallReply)) = assistantwire.ToolErrorRecallReply{
				ItemID:   "pitfall-1",
				Antidote: oversized,
			}
			return nil
		}

		first := q.ToolError(t.Context(), in, nil, call)
		res, ok := first.(result)
		if !ok || res.Output.Event != "PostToolUseFailure" {
			t.Fatalf("unexpected first hook output: %#v", first)
		}
		if res.Output.Text == "" || len(res.Output.Text) > ToolErrorAntidoteMaxBytes {
			t.Fatalf("antidote len = %d, want 1..%d (%q)", len(res.Output.Text), ToolErrorAntidoteMaxBytes, res.Output.Text)
		}
		if len(methods) != 1 || methods[0] != assistantwire.NodeToolErrorRecall {
			t.Fatalf("unexpected RPC methods: %v", methods)
		}

		// Repeat of the same (session_id, item_id) must be suppressed.
		existing := result{Output: contextText{Event: "PostToolUseFailure", Text: "existing receipt"}}
		second := q.ToolError(t.Context(), in, existing, call)
		if second.(result).Output.Text != "existing receipt" {
			t.Fatalf("duplicate (session, item) was not suppressed: %#v", second)
		}

		// SessionStart resets the session's dedup table.
		q.Boundary("SessionStart", "sess-1", "", "", false)
		afterReset := q.ToolError(t.Context(), in, existing, call)
		gotText := afterReset.(result).Output.Text
		if !strings.HasPrefix(gotText, "existing receipt\n\n") {
			t.Fatalf("existing receipt not preserved after reset: %q", gotText)
		}
	})

	t.Run("timeout fails open without altering out", func(t *testing.T) {
		var q Queue
		call := func(ctx context.Context, _ string, _, _ any) error {
			<-ctx.Done()
			return ctx.Err()
		}
		start := time.Now()
		got := q.ToolError(t.Context(), in, nil, call)
		if got != nil {
			t.Fatalf("timeout returned non-nil output: %#v", got)
		}
		if elapsed := time.Since(start); elapsed > 600*time.Millisecond {
			t.Fatalf("tool_error hook blocked for %s", elapsed)
		}
	})

	t.Run("cache stays bounded across sessions and items", func(t *testing.T) {
		var q Queue
		for s := 0; s < toolErrorMaxSessions+32; s++ {
			sid := fmt.Sprintf("sess-%d", s)
			for i := 0; i < toolErrorMaxItemsPerSess+10; i++ {
				q.markToolErrorSeen(sid, fmt.Sprintf("item-%d", i))
			}
		}
		q.mu.Lock()
		sessCount := len(q.toolErrors.sessions)
		maxItems := 0
		for _, entry := range q.toolErrors.sessions {
			if len(entry.seen) > maxItems {
				maxItems = len(entry.seen)
			}
		}
		q.mu.Unlock()
		if sessCount > toolErrorMaxSessions {
			t.Fatalf("session cache grew to %d > %d", sessCount, toolErrorMaxSessions)
		}
		if maxItems > toolErrorMaxItemsPerSess {
			t.Fatalf("per-session item cache grew to %d > %d", maxItems, toolErrorMaxItemsPerSess)
		}
		// Ensure hookwire JSON tag compatibility for error field.
		var decoded hookwire.Input
		if err := json.Unmarshal([]byte(`{"hook_event_name":"PostToolUseFailure","error":"exit status 2"}`), &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded.FailureDetail != "exit status 2" {
			t.Fatalf("FailureDetail = %q, want exit status 2", decoded.FailureDetail)
		}
	})
}

func TestDeriveToolScopeWrappedRapid(t *testing.T) {
	prefixes := []string{
		"PATH=/usr/local/bin:/opt/bin",
		"TMPDIR=/tmp/work",
		`GOFLAGS="-p=2 -count=1"`,
		"env -u http_proxy -u https_proxy",
		"env -i --unset=ALL_PROXY",
		"nice -n 19",
		"nice -10",
		"sudo -u root -E",
		"sudo --user=admin --",
		"command -p --",
		"time -p",
		"nohup",
		"exec -a custom",
	}
	targets := []struct {
		cmd  string
		want string
	}{
		{"git status", "cli:git"},
		{"/usr/local/bin/gh pr view 1", "cli:gh"},
		{"go test ./...", "cli:go"},
		{"docker ps", "runtime:docker"},
		{"ssh box uptime", "host:ssh"},
		{"bash -c 'exit 1'", "shell:bash"},
	}

	rapid.Check(t, func(rt *rapid.T) {
		chain := rapid.SliceOfN(rapid.SampledFrom(prefixes), 1, 4).Draw(rt, "prefixes")
		target := rapid.SampledFrom(targets).Draw(rt, "target")
		cmd := strings.Join(append(chain, target.cmd), " ")
		got := deriveToolScope(cmd, "shell:bash")
		if got != target.want {
			rt.Fatalf("deriveToolScope(%q) = %q, want %q", cmd, got, target.want)
		}
	})
}
