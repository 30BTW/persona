package startops

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/workspace"
)

func TestWorkspaceQueueFormats(t *testing.T) {
	ordinary := db.ExtensionTurnInput{Text: "hello"}
	raw, err := marshalWorkspace(ordinary, "")
	var legacy struct{ Workspace *db.ExtensionTurnInput }
	if err != nil || json.Unmarshal(raw, &legacy) != nil || legacy.Workspace == nil || *legacy.Workspace != ordinary {
		t.Fatalf("ordinary envelope changed: %s", raw)
	}
	protected := ordinary
	protected.Policy = &workspace.Policy{Space: "notes"}
	if _, err := DecodeWorkspace(nil, &protected, false); err == nil {
		t.Fatal("accepted an unstamped protected operation")
	}
	protected.Revision = 1
	if _, err := DecodeWorkspace(&ordinary, &protected, false); err == nil {
		t.Fatal("accepted two workspaces")
	}
	if _, err := DecodeWorkspace(nil, &protected, true); err == nil {
		t.Fatal("accepted another launch path")
	}
	if _, err := DecodeWorkspace(&protected, nil, false); err == nil {
		t.Fatal("accepted protected work in a legacy envelope")
	}
}
