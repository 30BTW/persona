//go:build unix

package assistant

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
)

// A message written to a bridge's stdin belongs to that launch: the bridge itself does not replay it, a later one does.
func TestWrittenInputBelongsToItsLaunch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inputs.json")
	p := newProcess(agentexec.ProcessStart{Agent: "claude", TUI: true, Stdin: &quietStdin{}, InputJournal: path, InputLaunch: "first"})
	if err := p.WriteInput(agentexec.ProcessInput{Text: "B", RecoverID: "B", Content: agentexec.MessageContent(`"B"`)}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		launch string
		want   int
	}{{"first", 0}, {"second", 1}} {
		journal, replay, _, err := tuisubmit.PrepareBridgeInputs(t.Context(), path, tc.launch, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		journal.Close()
		if len(replay) != tc.want {
			t.Fatalf("launch %s replays %d messages, want %d", tc.launch, len(replay), tc.want)
		}
	}
}
