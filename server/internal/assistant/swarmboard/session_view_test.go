package swarmboard_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/swarmboard"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestSessionViewOfWorksOutTheComputerOfAMissingRowOnly(t *testing.T) {
	asked := 0
	machine := func() string { asked++; return "box" }
	unplaced := &assistantwire.SessionView{SessionID: "unplaced"}
	views := map[string]*assistantwire.SessionView{"unplaced": unplaced}
	if got := swarmboard.SessionViewOf(views, "unplaced", machine); got != unplaced || got.MachineID != "" || asked != 0 {
		t.Fatalf("existing row %+v, computer asked %d times; want the row as it was, not asked", got, asked)
	}
	added := swarmboard.SessionViewOf(views, "added", machine)
	if added.SessionID != "added" || added.MachineID != "box" || views["added"] != added || asked != 1 {
		t.Fatalf("missing row %+v, computer asked %d times; want it kept on box, asked once", added, asked)
	}
	if again := swarmboard.SessionViewOf(views, "added", machine); again != added || asked != 1 {
		t.Fatalf("second look: row %p, want %p; computer asked %d times", again, added, asked)
	}
}
