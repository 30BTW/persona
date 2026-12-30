package local_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

func TestCodexReadRolloutMetaAndScopeCwdStripWinExtended(t *testing.T) {
	const (
		thread   = "01961234-5678-7000-8000-000000000005"
		plainCwd = `C:\Users\dev\.persona\assistant`
		verbCwd  = `\\?\` + plainCwd
	)

	rollout := filepath.Join(t.TempDir(), "rollout-2026-12-14T10-00-00-"+thread+".jsonl")
	line := fmt.Sprintf(`{"timestamp":"2026-12-14T10:00:00Z","type":"session_meta","payload":{"id":%q,"cwd":%q,"originator":"persona","source":"vscode"}}`+"\n", thread, verbCwd)
	if err := os.WriteFile(rollout, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}

	meta, whole := codexhistory.ReadSessionMeta(rollout, nil)
	if !whole || !meta.Valid() {
		t.Fatalf("readRolloutMeta failed: meta=%+v whole=%v", meta, whole)
	}
	if meta.Cwd() != plainCwd {
		t.Fatalf("readRolloutMeta cwd = %q, want %q", meta.Cwd(), plainCwd)
	}
	if got := usagemeterlocal.TranscriptCwd(strings.NewReader(line)); got != plainCwd {
		t.Fatalf("scopeTranscriptCwd = %q, want %q", got, plainCwd)
	}
}
