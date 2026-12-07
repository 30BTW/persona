package node

import (
	"context"
	"encoding/json"
	toml "github.com/pelletier/go-toml/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestModelRunCodexWindowsScript(t *testing.T) {
	ps := powerShell7ForTest(t)
	program := powerShell7FakeProgram(t, "codex.exe")
	record := filepath.Join(t.TempDir(), "record.json")
	t.Setenv("PERSONA_PWSH_TEST_HELPER", "1")
	t.Setenv("PERSONA_PWSH_TEST_MODE", "codex")
	t.Setenv("PERSONA_PWSH_TEST_RECORD", record)
	wrapper := filepath.Join(filepath.Dir(program), "modelrun_fixture.ps1")
	if err := os.WriteFile(wrapper, []byte("& "+powerShellQuote(program)+" @args\nexit $LASTEXITCODE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(program))
	t.Setenv("PERSONA_PWSH", ps)
	n := &Node{}
	dir := filepath.Join(t.TempDir(), "work space ' 中文")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	answer, err := n.modelRunCodex(t.Context(), proto.ModelRunParams{Launcher: "modelrun_fixture", Prompt: "prompt bytes 中文", System: "system bytes"}, dir, context.DeadlineExceeded)
	if err != nil || answer.Text != "ok" {
		t.Fatalf("%+v %v", answer, err)
	}
	raw, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Args               []string
		Cwd, Input, Source string
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Cwd != dir || got.Input != "prompt bytes 中文" || !strings.Contains(got.Source, `"role":"background"`) {
		t.Fatal(string(raw))
	}
	for i, arg := range got.Args {
		if arg == "-c" && i+1 < len(got.Args) && strings.HasPrefix(got.Args[i+1], "model_instructions_file=") {
			var cfg struct {
				Path string `toml:"model_instructions_file"`
			}
			if err := toml.Unmarshal([]byte(got.Args[i+1]), &cfg); err != nil || cfg.Path != filepath.Join(dir, "system.md") {
				t.Fatalf("%v %v", cfg, err)
			}
		}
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
	answer, err := n.modelRunCodex(ctx, proto.ModelRunParams{Launcher: "codex", Prompt: "Reply ok.", System: "Reply briefly."}, t.TempDir(), context.DeadlineExceeded)
	t.Logf("elapsed=%s answer=%q error=%v", time.Since(start), answer.Text, err)
	if err != nil || answer.Text != "ok" {
		t.Fatalf("background turn: answer=%q error=%v", answer.Text, err)
	}
}
