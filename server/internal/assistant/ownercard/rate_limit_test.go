package ownercard

import (
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func TestExternalImportsScreenIsUserOnly(t *testing.T) {
	ix := proto.Interaction{Kind: proto.IxScreen, Dialog: &screen.Dialog{Question: "Allow external CLAUDE.md file imports?",
		Options: []screen.Option{{Key: "1", Label: " Yes, allow external imports "}, {Key: "2", Label: "No, continue without external imports"}}}}
	if why := Screen(ix); why != "authorizes the agent's access, which only the user grants" {
		t.Fatalf("Screen = %q", why)
	}
}

func TestSupervisedScreensReserveOwnerChoices(t *testing.T) {
	for name, change := range map[string]func(*screen.Dialog){
		"delete":  func(d *screen.Dialog) { d.Risk = screen.RiskDelete },
		"trust":   func(d *screen.Dialog) { d.Options[0].Label = "Yes, I trust this folder" },
		"outward": func(d *screen.Dialog) { d.Command = "gh pr comment 12 --body done" },
	} {
		ix := proto.Interaction{Kind: proto.IxScreen, Dialog: &screen.Dialog{Question: "Proceed?", Options: []screen.Option{{Key: "1", Label: "Yes"}, {Key: "2", Label: "No"}}}}
		change(ix.Dialog)
		if !SupervisedScreen(ix) || Screen(ix) == "" {
			t.Errorf("%s: readable %v, owner reason %q", name, SupervisedScreen(ix), Screen(ix))
		}
	}
}

func TestCodexRateLimitPickerIsOwnersChoice(t *testing.T) {
	b, err := os.ReadFile("../../screen/testdata/codex-0.175-rate-limit-picker.txt")
	if err != nil {
		t.Fatal(err)
	}
	ix := proto.Interaction{Kind: proto.IxScreen, Dialog: screen.ParseDialog(string(b))}
	if why := Screen(ix); !strings.Contains(why, "only the user") {
		t.Fatalf("supervisor could choose: %q", why)
	}
	if class := ScreenClass(ix); class != proto.DecisionInPerson {
		t.Fatalf("class = %q", class)
	}
}
