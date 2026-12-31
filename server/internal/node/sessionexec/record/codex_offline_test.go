package record

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestOnlyUntouchedAssistantRowsRestoreACodexAssistant(t *testing.T) {
	if !viewOf("s", wireRow{Launcher: "codex"}).CanRestoreCodexAssistant() {
		t.Fatal("a fresh codex row should be restorable")
	}
	backend := row{launch: launchedAt("codex", "", noTime)}
	backend.pane.markBackend()
	if (View{row: backend}).CanRestoreCodexAssistant() {
		t.Error("a row in an Orca backend workspace must not be restorable")
	}
	for name, w := range map[string]wireRow{
		"pane":              {Launcher: "codex", Pane: "p1"},
		"persona tab":       {Launcher: "codex", PersonaTab: true},
		"orca terminal":     {Launcher: "codex", OrcaTerminal: &recordwire.OrcaTerminal{}},
		"runtime assistant": {Launcher: "codex", RuntimeAssistant: true},
		"engine runtime":    {Launcher: "codex", EngineRuntime: "herdr"},
		"launch transcript": {Launcher: "codex", LaunchTranscript: "t.jsonl"},
		"remote":            {Launcher: "codex", RemoteAgent: true},
		"external resume":   {Launcher: "codex", ExternalResume: true},
		"subagent":          {Launcher: "codex", IsSubagent: true},
		"retired":           {Launcher: "codex", SegmentRetired: true},
		"side of":           {Launcher: "codex", SideOf: "parent"},
		"fork of":           {Launcher: "codex", RoundForkOf: "base"},
		"external launcher": {Launcher: proto.ExternalLauncherName("adapter", "target")},
	} {
		if viewOf("s", w).CanRestoreCodexAssistant() {
			t.Errorf("a row with %s must not be restorable", name)
		}
	}
}

// A profile nobody here knows, the router's prompt and what correlates its start outlive a start that names none.
func TestAStartKeepsAnUnknownSessionProfile(t *testing.T) {
	s := testStore(map[string]wireRow{"s": {SessionProfile: "future-restricted", SystemPrompt: "Strict rules", RouterPreassignedID: "pre-1", StartOpID: "op-1"}})
	s.put("s", row{launch: launchedAt("cl", "/w", noTime)})
	if got, _ := s.stored("s"); got.SessionProfile != "future-restricted" || got.SystemPrompt != "Strict rules" || got.RouterPreassignedID != "pre-1" || got.StartOpID != "op-1" {
		t.Fatalf("a start cleared who the session is: %+v", got)
	}
}
