//go:build !node_shard || node_assistant

package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

// The main conversation whose stored folder is gone starts in the assistant directory of the data directory it moved
// to, and nothing is made at the old path.
func TestAssistantResumesInTheMovedFolder(t *testing.T) {
	fakeClaudeHome(t, "pwd -P > \"$HOME/cwd.txt\"\nread line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
	t.Setenv("PERSONA_HOME", "")
	fake := os.Getenv("HOME")
	n := codexTestNode(t)
	withFakeHub(t, n)
	moved := identity.AssistantDir(n.home)
	if err := os.MkdirAll(moved, 0o700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(t.TempDir(), ".previous", "assistant")
	id := newUUID()
	recordtest.Put(n.state, id, recordtest.Row{Launcher: "claude", Cwd: old})

	if _, err := n.admitAssistant(context.Background(), assistantMessage{id: id, launcher: "claude", text: "hello"}); err != nil {
		t.Fatal(err)
	}
	defer n.stopAssistant(id)
	var ran string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if b, err := os.ReadFile(filepath.Join(fake, "cwd.txt")); err == nil && len(b) > 0 {
			ran = strings.TrimSpace(string(b))
			break
		}
	}
	want, _ := filepath.EvalSymlinks(moved)
	if ran != want {
		t.Fatalf("the conversation ran in %q, want %q", ran, want)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("the old folder was made again: %v", err)
	}
	if st, _ := recordtest.Get(n.state, id); st.Cwd != moved {
		t.Fatalf("stored folder %q, want it corrected to %q", st.Cwd, moved)
	}
}
