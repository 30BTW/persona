// Package screencard is the dialog on an Agent's terminal as its screen card shows it: read off a session.screen read,
// with the revision the node checks the answer against, the countdown's end by the hub's clock, and, for a command whose
// start is above the read, the card's words for that (#23309). The assistant's root package calls it when it makes a
// screen card (fleet_ix_screen.go).
//
//persona:layer application
package screencard

import (
	"cmp"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/screen"
)

// Dialog is the dialog on a screen read (text) as its card shows it, nil when there is none. Its revision is nodeRev,
// the node's own (dialog_rev), so a hub and a node of different builds, whose parsing may differ, still agree (#5538);
// a node from before it sends none and checks the old formula (LegacyRev). The countdown's end is dated for the apps to
// count down to (it is not in Rev: the card stays answerable while it runs).
//
// A command whose start is above the read shows only its last rows. Detail then leads with Claude Code's warning, which
// only a command card shows on its own and which matters most here, and says the command is cut right above its rows,
// so the card never passes them for the whole command. Detail is not in Rev.
func Dialog(text, nodeRev string, l i18n.Lang) *screen.Dialog {
	d := screen.ParseDialog(text)
	if d == nil {
		return nil
	}
	d.Rev = cmp.Or(nodeRev, d.LegacyRev)
	if d.DeadlineIn > 0 {
		d.DeadlineAt = time.Now().Add(time.Duration(d.DeadlineIn) * time.Second).UTC().Truncate(time.Second)
	}
	if d.CommandCut {
		d.Detail = strings.TrimLeft(d.Warning+"\n"+i18n.T(l, "assistant-screen_cards.command_cut")+"\n"+d.Detail, "\n")
	}
	return d
}
