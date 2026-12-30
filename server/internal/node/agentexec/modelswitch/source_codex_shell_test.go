package modelswitch_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
)

func writeExecFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCodexSourceShellRunsAfterLauncherEnvironment(t *testing.T) {
	shell, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh is not installed")
	}
	home := t.TempDir()
	out := filepath.Join(home, "seen")
	helper := filepath.Join(home, "helper")
	writeExecFile(t, helper, "#!/bin/sh\nprintf '%s\\n' \"$OPENAI_BASE_URL\" \"$@\" > \"$SOURCE_OUT\"\n")
	if err := os.Chmod(helper, 0o700); err != nil {
		t.Fatal(err)
	}
	writeExecFile(t, filepath.Join(home, ".zshrc"), "provider() { OPENAI_BASE_URL=https://gw.example.com command codex -c 'model_provider=custom' \"$@\"; }\n")
	cmd := exec.Command(shell, "-ic", codexstart.CodexShell("provider", "app-server"), "persona", "-c", "features.memories=false")
	cmd.Env = []string{"HOME=" + home, "ZDOTDIR=" + home, "PATH=/usr/bin:/bin", "SOURCE_OUT=" + out, modelhttp.SourceHostsEnv + "=*.example.com", modelswitch.ModelSourceBinEnv + "=" + helper}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("shell failed: %v: %s", err, output)
	}
	seen, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(seen) != "https://gw.example.com\nmodel-source\ncodex\n-c\nmodel_provider=custom\napp-server\n-c\nfeatures.memories=false\n" {
		t.Fatalf("final helper arguments=%s", seen)
	}
}
