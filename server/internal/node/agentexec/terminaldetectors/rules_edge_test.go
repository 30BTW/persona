package terminaldetectors

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"pgregory.net/rapid"
)

const (
	testClaudeSID = "550e8400-e29b-41d4-a716-446655440000"
	testAgyUUID   = "11111111-2222-3333-4444-555555555555"
	testCodexTID  = "abcdef0123456789"
)

func detectSingle(t *testing.T, d agentexec.TerminalDetector, argv []string) (agentexec.PaneClaim, bool) {
	t.Helper()
	claims, err := d.Detect(context.Background(), []agentexec.TerminalSnapshot{{
		Ref:            agentexec.PaneRef{Kind: "herdr", ID: "p1"},
		ForegroundArgv: argv,
	}})
	if err != nil {
		t.Fatalf("Detect(%v) error: %v", argv, err)
	}
	if len(claims) == 0 {
		return agentexec.PaneClaim{}, false
	}
	if len(claims) != 1 {
		t.Fatalf("Detect(%v) returned %d claims, want <= 1", argv, len(claims))
	}
	return claims[0], true
}

func TestEnvWrapperUnwrappingAcrossDetectors(t *testing.T) {
	t.Run("claude_env_wrappers", func(t *testing.T) {
		d := ClaudeTerminalDetector{}
		for _, argv := range [][]string{
			{"env", "-u", "FOO", "--", "claude", "--resume", testClaudeSID},
			{"env", "-u", "--fork-session", "claude", "--resume", testClaudeSID},
			{"env", "-", "FOO=1", "claude", "--session-id", testClaudeSID},
			{"env", "A=1", "env", "B=2", "claude", "--resume=" + testClaudeSID},
		} {
			c, ok := detectSingle(t, d, argv)
			if !ok {
				t.Fatalf("Claude Detect(%v): got no claim, want claim", argv)
			}
			if c.Adapter.Family != agentexec.FamilyClaude || c.SessionID != agentexec.SessionID(testClaudeSID) {
				t.Fatalf("Claude Detect(%v) = %+v, want session %q", argv, c, testClaudeSID)
			}
		}
		if c, ok := detectSingle(t, d, []string{"env", "-"}); ok {
			t.Fatalf("bare env - must not match Claude, got %+v", c)
		}
	})

	t.Run("codex_env_wrappers", func(t *testing.T) {
		d := CodexTerminalDetector{}
		for _, argv := range [][]string{
			{"env", "CODEX_HOME=/tmp/c", "codex", "resume", testCodexTID},
			{"env", "--", "codex", "--thread=" + testCodexTID},
			{"/usr/bin/env", "NODE_OPTIONS=--max-old-space-size=4096", "node", "/opt/codex/bin/codex.js", "resume", testCodexTID},
			{"env", "-", "FOO=1", "codex", "--resume", testCodexTID},
		} {
			c, ok := detectSingle(t, d, argv)
			if !ok {
				t.Fatalf("Codex Detect(%v): got no claim, want claim", argv)
			}
			if c.Adapter.Family != agentexec.FamilyCodex || c.SessionID != agentexec.SessionID(testCodexTID) {
				t.Fatalf("Codex Detect(%v) = %+v, want session %q", argv, c, testCodexTID)
			}
		}
		for _, neg := range [][]string{
			{"env", "FOO=1", "sh", "-c", "codex resume " + testCodexTID},
			{"env", "FOO=1", "vim", "codex"},
		} {
			if c, ok := detectSingle(t, d, neg); ok {
				t.Fatalf("Codex Detect(%v) unexpectedly matched: %+v", neg, c)
			}
		}
	})

	t.Run("agy_env_wrappers", func(t *testing.T) {
		d := AgyTerminalDetector{}
		c, ok := detectSingle(t, d, []string{"env", "AGY_PROFILE=work", "agy", "acp"})
		if !ok || !c.SharedWriter || c.Adapter.Family != agentexec.FamilyAgy {
			t.Fatalf("Agy env acp = (%+v, %v), want SharedWriter Agy claim", c, ok)
		}
		for _, argv := range [][]string{
			{"env", "--", "agy", "--conversation", testAgyUUID},
			{"env", "-", "AGY_PROFILE=work", "agy", "--resume=" + testAgyUUID},
			{"env", "A=1", "env", "B=2", "agy", "-resume=" + testAgyUUID},
		} {
			c, ok := detectSingle(t, d, argv)
			if !ok {
				t.Fatalf("Agy Detect(%v): got no claim, want claim", argv)
			}
			if c.Adapter.Family != agentexec.FamilyAgy || c.SessionID != agentexec.SessionID(testAgyUUID) || c.SharedWriter {
				t.Fatalf("Agy Detect(%v) = %+v, want session %q non-shared", argv, c, testAgyUUID)
			}
		}
		if c, ok := detectSingle(t, d, []string{"env", "FOO=1", "vim", "acp"}); ok {
			t.Fatalf("Agy Detect(env vim acp) unexpectedly matched: %+v", c)
		}
	})
}

func TestInlineResumeAndThreadFlagForms(t *testing.T) {
	agy := AgyTerminalDetector{}
	for _, argv := range [][]string{
		{"agy", "--resume=" + testAgyUUID},
		{"agy", "-resume=" + testAgyUUID},
	} {
		c, ok := detectSingle(t, agy, argv)
		if !ok || c.SessionID != agentexec.SessionID(testAgyUUID) {
			t.Fatalf("Agy Detect(%v) = (%+v, %v), want session %q", argv, c, ok, testAgyUUID)
		}
	}
	if c, ok := detectSingle(t, agy, []string{"agy", "--", "--resume=" + testAgyUUID}); !ok || c.SessionID != "" {
		t.Fatalf("Agy post-dashdash --resume= = (%+v, %v), want empty session", c, ok)
	}

	codex := CodexTerminalDetector{}
	if c, ok := detectSingle(t, codex, []string{"codex", "--thread=" + testCodexTID}); !ok || c.SessionID != agentexec.SessionID(testCodexTID) {
		t.Fatalf("Codex --thread= = (%+v, %v), want session %q", c, ok, testCodexTID)
	}
	if c, ok := detectSingle(t, codex, []string{"codex", "--", "--thread=" + testCodexTID}); !ok || c.SessionID != "" {
		t.Fatalf("Codex post-dashdash --thread= = (%+v, %v), want empty session", c, ok)
	}
}

func TestJSScriptIndexEvalAndValueFlags(t *testing.T) {
	claude := ClaudeTerminalDetector{}
	codex := CodexTerminalDetector{}

	for _, argv := range [][]string{
		{"node", "-pe", "claude"},
		{"node", "-ep", "claude"},
		{"node", "-ce", "claude"},
		{"node", "-e=1", "claude"},
		{"bun", "-p=1", "claude"},
	} {
		if c, ok := detectSingle(t, claude, argv); ok {
			t.Fatalf("Claude Detect(%v) falsely claimed inline eval: %+v", argv, c)
		}
	}
	for _, argv := range [][]string{
		{"node", "-pe", "codex"},
		{"node", "-ep", "codex"},
		{"node", "-e=1", "codex"},
		{"bun", "-p=1", "codex"},
	} {
		if c, ok := detectSingle(t, codex, argv); ok {
			t.Fatalf("Codex Detect(%v) falsely claimed inline eval: %+v", argv, c)
		}
	}

	c, ok := detectSingle(t, claude, []string{"node", "--input-type", "module", "/usr/local/lib/node_modules/@anthropic-ai/claude-code/cli.js", "--resume", testClaudeSID})
	if !ok || c.SessionID != agentexec.SessionID(testClaudeSID) {
		t.Fatalf("Claude --input-type = (%+v, %v), want session %q", c, ok, testClaudeSID)
	}
	c, ok = detectSingle(t, codex, []string{"bun", "--preload", "./setup.js", "/opt/codex/bin/codex.js", "--thread=" + testCodexTID})
	if !ok || c.SessionID != agentexec.SessionID(testCodexTID) {
		t.Fatalf("Codex --preload = (%+v, %v), want session %q", c, ok, testCodexTID)
	}
}

func TestRapidEnvWrapperParityAcrossDetectors(t *testing.T) {
	detectors := []agentexec.TerminalDetector{
		ClaudeTerminalDetector{},
		CodexTerminalDetector{},
		AgyTerminalDetector{},
	}
	baseCmds := [][]string{
		{"claude", "--resume", testClaudeSID},
		{"node", "/usr/local/lib/node_modules/@anthropic-ai/claude-code/cli.js", "--session-id", testClaudeSID},
		{"codex", "resume", testCodexTID},
		{"codex", "--thread=" + testCodexTID},
		{"node", "/opt/codex/bin/codex.js", "--resume=" + testCodexTID},
		{"agy", "--conversation", testAgyUUID},
		{"agy", "--resume=" + testAgyUUID},
		{"agy", "acp"},
		{"vim", "claude"},
		{"sh", "-c", "codex resume " + testCodexTID},
		{"zsh"},
	}

	rapid.Check(t, func(rt *rapid.T) {
		base := rapid.SampledFrom(baseCmds).Draw(rt, "base")
		layers := rapid.IntRange(1, 2).Draw(rt, "layers")
		var wrapped []string
		for range layers {
			wrapped = append(wrapped, rapid.SampledFrom([]string{"env", "/usr/bin/env"}).Draw(rt, "envBin"))
			if rapid.Bool().Draw(rt, "clearEnv") {
				wrapped = append(wrapped, rapid.SampledFrom([]string{"-", "-i"}).Draw(rt, "clearFlag"))
			}
			if rapid.Bool().Draw(rt, "unsetVar") {
				wrapped = append(wrapped, "-u", rapid.SampledFrom([]string{"FOO", "--fork-session", "CODEX_HOME"}).Draw(rt, "unsetName"))
			}
			if rapid.Bool().Draw(rt, "chdir") {
				wrapped = append(wrapped, "-C", "/tmp")
			}
			if rapid.Bool().Draw(rt, "assign") {
				wrapped = append(wrapped, "KEY_1=val")
			}
			if rapid.Bool().Draw(rt, "sep") {
				wrapped = append(wrapped, "--")
			}
		}
		wrapped = append(wrapped, base...)

		title := rapid.SampledFrom([]string{"", "Claude Code", "Fix | /proj"}).Draw(rt, "title")
		for _, d := range detectors {
			baseSnap := agentexec.TerminalSnapshot{Ref: agentexec.PaneRef{Kind: "herdr", ID: "p"}, ForegroundArgv: base, Title: title}
			wrapSnap := agentexec.TerminalSnapshot{Ref: agentexec.PaneRef{Kind: "herdr", ID: "p"}, ForegroundArgv: wrapped, Title: title}
			want, err := d.Detect(context.Background(), []agentexec.TerminalSnapshot{baseSnap})
			if err != nil {
				rt.Fatal(err)
			}
			got, err := d.Detect(context.Background(), []agentexec.TerminalSnapshot{wrapSnap})
			if err != nil {
				rt.Fatal(err)
			}
			if len(want) != len(got) {
				rt.Fatalf("%T mismatch for %v vs %v: want=%+v got=%+v", d, base, wrapped, want, got)
			}
			if len(want) == 1 {
				if want[0].Adapter != got[0].Adapter || want[0].SessionID != got[0].SessionID ||
					want[0].SharedWriter != got[0].SharedWriter || want[0].Confidence != got[0].Confidence {
					rt.Fatalf("%T claim mismatch for %v vs %v:\nwant=%+v\ngot=%+v", d, base, wrapped, want[0], got[0])
				}
			}
		}
	})
}
