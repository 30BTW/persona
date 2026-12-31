package codexmodels_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodels"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// fakeModelServer answers like codex app-server: initialize, then model/list in two pages, with a notification and a
// request of its own in between.
func fakeModelServer(t *testing.T, in io.Reader, out io.WriteCloser) {
	t.Helper()
	defer out.Close()
	sc := bufio.NewScanner(in)
	for sc.Scan() {
		var req struct {
			ID     *int           `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil || req.ID == nil {
			continue
		}
		reply := func(result string) {
			io.WriteString(out, `{"jsonrpc":"2.0","method":"thread/status","params":{}}`+"\n")
			io.WriteString(out, `{"jsonrpc":"2.0","id":99,"method":"account/refresh","params":{}}`+"\n")
			b, _ := json.Marshal(*req.ID)
			io.WriteString(out, `{"jsonrpc":"2.0","id":`+string(b)+`,"result":`+result+"}\n")
		}
		switch {
		case req.Method == "initialize":
			reply(`{"userAgent":"codex"}`)
		case req.Method == "model/list" && req.Params["cursor"] == nil:
			reply(`{"data":[{"id":"preset-a","model":"model-a","displayName":"Model A","description":"default one","isDefault":true,"hidden":false,` +
				`"defaultReasoningEffort":"medium","supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"medium"},{"reasoningEffort":"high"}],` +
				`"serviceTiers":[{"id":"priority","name":"Fast","description":"Increased usage"}]},` +
				`{"id":"old","model":"old","displayName":"Old","hidden":true}],"nextCursor":"p2"}`)
		case req.Method == "model/list" && req.Params["cursor"] == "p2":
			reply(`{"data":[{"id":"gateway/model-b","model":"gateway/model-b","displayName":"","hidden":false,` +
				`"defaultReasoningEffort":"none","supportedReasoningEfforts":[]}],"nextCursor":null}`)
		default:
			io.WriteString(out, `{"jsonrpc":"2.0","id":1,"error":{"message":"unexpected"}}`+"\n")
		}
	}
}

func TestCodexModelListPagesAndHides(t *testing.T) {
	toServer, fromClient := io.Pipe()
	fromServer, toClient := io.Pipe()
	go fakeModelServer(t, toServer, toClient)
	got, err := codexmodels.List(fromClient, fromServer)
	fromClient.Close()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	a, b := got[0], got[1]
	if a.ID != "model-a" || a.Name != "Model A" || !a.Default || a.DefaultEffort != "medium" || !slices.Equal(a.Efforts, []string{"low", "medium", "high"}) {
		t.Fatalf("first %+v", a)
	}
	raw, _ := json.Marshal(a)
	if !strings.Contains(string(raw), `"service_tiers":[{"id":"priority","name":"Fast","description":"Increased usage"}]`) {
		t.Fatalf("first lost its native speed choices: %s", raw)
	}
	// A model that takes no level (a gateway catalog's) offers none, and no default one either.
	if b.ID != "gateway/model-b" || b.Name != "gateway/model-b" || b.Default || len(b.Efforts) != 0 || b.DefaultEffort != "" {
		t.Fatalf("second %+v", b)
	}
}

// TestCodexModelListThroughCustomZshCodexFunction reproduces a user-defined zsh codex() function that exports
// environment variables and execs a resolved binary path directly. Without app-server forwarded, a real codex
// binary exits immediately with "Error: stdin is not a terminal" on non-TTY stdin.
func TestCodexModelListThroughCustomZshCodexFunction(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX zsh shell test")
	}
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh is not installed")
	}
	home := t.TempDir()
	alt := filepath.Join(home, "npm-global", "bin")
	if err := os.MkdirAll(alt, 0o700); err != nil {
		t.Fatal(err)
	}
	fakeCodex := `#!/bin/sh
if [ "$1" != "app-server" ]; then
  echo "Error: stdin is not a terminal" >&2
  exit 1
fi
if [ "$CODEX_PROXY_MARK" != "http://127.0.0.1:18888" ]; then
  echo "Error: missing proxy env" >&2
  exit 1
fi
while IFS= read -r line; do
  case "$line" in
    *'"method":"initialize"'*)
      printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"userAgent":"codex"}}'
      ;;
    *'"method":"model/list"'*)
      printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{"data":[{"id":"m1","model":"gpt-custom","displayName":"GPT Custom","isDefault":true,"hidden":false}],"nextCursor":null}}'
      exit 0
      ;;
  esac
done
`
	fakeexe.WriteMode(t, filepath.Join(alt, "codex"), fakeCodex, 0o700)
	rc := "codex() {\n" +
		"  local real=\"$HOME/npm-global/bin/codex\"\n" +
		"  [[ -x \"$real\" ]] || real=\"$(command -v codex)\"\n" +
		"  (\n" +
		"    export CODEX_PROXY_MARK=\"http://127.0.0.1:18888\"\n" +
		"    exec \"$real\" \"$@\"\n" +
		"  )\n" +
		"}\n"
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte(rc), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, zsh, "-ic", codexstart.CodexShell("codex", "app-server"), "persona")
	cmd.Env = []string{"HOME=" + home, "ZDOTDIR=" + home, "PATH=/usr/bin:/bin"}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	got, listErr := codexmodels.List(stdin, stdout)
	_ = stdin.Close()
	waitErr := cmd.Wait()
	if listErr != nil {
		t.Fatalf("codexmodels.List failed: %v (wait=%v stderr=%q)", listErr, waitErr, stderr.String())
	}
	if len(got) != 1 || got[0].ID != "gpt-custom" || !got[0].Default {
		t.Fatalf("models = %+v, want [gpt-custom default]", got)
	}
}
