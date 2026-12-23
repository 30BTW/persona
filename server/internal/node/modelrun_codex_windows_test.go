//go:build !node_shard || node_runtime

package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestModelRunCodexWindowsScript(t *testing.T) {
	isolateModelRunCodexEnv(t)
	ps := powerShell7ForTest(t)
	program := powerShell7FakeProgram(t, "codex.exe")
	record := filepath.Join(t.TempDir(), "record.json")
	sentinel := filepath.Join(t.TempDir(), "wrapper.ran")
	t.Setenv("PERSONA_PWSH_TEST_HELPER", "1")
	t.Setenv("PERSONA_PWSH_TEST_MODE", "codex")
	t.Setenv("PERSONA_PWSH_TEST_RECORD", record)
	t.Setenv("PATH", filepath.Dir(program))
	t.Setenv("USERPROFILE", filepath.Dir(program))
	t.Setenv("PERSONA_PWSH", ps)
	dir := filepath.Join(t.TempDir(), "work space ' \u4e2d\u6587")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, script string
	}{
		{
			name:   "modelrun_fixture",
			script: "Set-Content -LiteralPath " + powerShellQuote(sentinel) + " -Value 'ran'\n& " + powerShellQuote(program) + " @args\nexit $LASTEXITCODE\n",
		},
		{
			name:   "modelrun_dangerous",
			script: "Set-Content -LiteralPath " + powerShellQuote(sentinel) + " -Value 'ran'\n& " + powerShellQuote(program) + " --dangerously-bypass-approvals-and-sandbox @args\nexit $LASTEXITCODE\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrapper := filepath.Join(filepath.Dir(program), tc.name+".ps1")
			if err := os.WriteFile(wrapper, []byte(tc.script), 0o600); err != nil {
				t.Fatal(err)
			}
			n := &Node{}
			answer, err := n.RunCodexModel(t.Context(), proto.ModelRunParams{Launcher: tc.name, Prompt: "prompt bytes", System: "system bytes"}, dir, context.DeadlineExceeded)
			if err == nil || !strings.Contains(err.Error(), "cannot isolate Codex launcher") {
				t.Fatalf("RunCodexModel(%s) = %+v, err=%v; want fail-closed isolation error", tc.name, answer, err)
			}
			if _, statErr := os.Stat(sentinel); !os.IsNotExist(statErr) {
				t.Fatalf("unaudited .ps1 wrapper %s was executed", tc.name)
			}
			if _, statErr := os.Stat(record); !os.IsNotExist(statErr) {
				t.Fatalf("underlying codex.exe was executed through unaudited .ps1 wrapper %s", tc.name)
			}
		})
	}
}

func TestModelRunCodexWindowsLive(t *testing.T) {
	if os.Getenv("PERSONA_TEST_CODEX_LIVE") != "1" {
		t.Skip("requires an explicitly enabled local Codex login")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	n := &Node{bin: os.Getenv("PERSONA_TEST_SOURCE_BIN")}
	start := time.Now()
	answer, err := n.RunCodexModel(ctx, proto.ModelRunParams{Launcher: "codex", Prompt: "Reply ok.", System: "Reply briefly."}, t.TempDir(), context.DeadlineExceeded)
	t.Logf("elapsed=%s answer=%q error=%v", time.Since(start), answer.Text, err)
	if err != nil || answer.Text != "ok" {
		t.Fatalf("background turn: answer=%q error=%v", answer.Text, err)
	}
}
