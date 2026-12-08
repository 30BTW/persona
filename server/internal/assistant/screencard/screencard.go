// Package screencard is the dialog on an Agent's terminal as its screen card shows it: read off a session.screen read,
// with the revision the node checks the answer against, the countdown's end by the hub's clock, and, for a command whose
// start is above the read, the card's words for that (#23309). The assistant's root package calls it when it makes a
// screen card (fleet_ix_screen.go).
//
//persona:layer application
package screencard

import (
	"cmp"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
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

// WithHeld is d as a held message's card shows it (#25941), d itself for any other dialog: who wrote the message and
// all of it from what the node that sent it kept (sent; nil when it kept nothing the screen shows), and the card's
// words in l, so an app without the held card still shows a fitting one. Rev is not touched: the node checks the
// answer against the screen, whose labels are Claude Code's.
func WithHeld(d *screen.Dialog, sent *dialogwire.HeldSend, l i18n.Lang) *screen.Dialog {
	if d == nil || d.Held == nil {
		return d
	}
	if d.Held.Deliver == "" || d.Held.Deny == "" {
		d.Options = []screen.Option{} // no key can be worked out from where the cursor is: answered at the computer, or handed back
	}
	if sent != nil {
		d.Held.HeldSend = *sent
		d.Detail = cmp.Or(strings.TrimSpace(sent.Text), d.Detail)
	} else {
		d.Detail = heldShown(d.Detail)
	}
	d.Header = i18n.T(l, "assistant-screen_cards.held_header")
	d.Question = i18n.T(l, "assistant-screen_cards.held_title_unknown")
	if d.Held.From != "" {
		d.Question = i18n.T(l, "assistant-screen_cards.held_title", i18n.Args{"from": d.Held.From})
	}
	for i := range d.Options {
		switch d.Options[i].Key {
		case d.Held.Deliver:
			d.Options[i].Label = i18n.T(l, "assistant-screen_cards.held_deliver")
		case d.Held.Deny:
			d.Options[i].Label = i18n.T(l, "assistant-screen_cards.held_deny")
		}
	}
	return d
}

// HeldAnswer refuses any answer to a held message's card but its Deliver or Deny option (#25941): no typed text, no
// keys of the caller's, no other option. An app that does not know the card offers a text field when it shows no
// choice; Enter there would pick whatever the cursor is on, an "always deliver" row included. nil for any other dialog.
func HeldAnswer(d *screen.Dialog, option, text string, keys []string) error {
	if d == nil || d.Held == nil {
		return nil
	}
	if text != "" || len(keys) > 0 || option == "" || (option != d.Held.Deliver && option != d.Held.Deny) {
		return errors.New("a held message is only delivered or declined here, or handed back to the computer")
	}
	return nil
}

// heldCutRE is the row Claude Code puts under a held message it shows only the start of: "…[7 lines, 683 chars total
// — expand to review before approving]".
var heldCutRE = lazyre.New(`(?m)^\s*…\[[^\]\n]*\bchars total\b[^\]\n]*\]\s*$`)

// heldShown is a held message as the dialog shows it (detail), as its card shows it when the node that sent it kept
// nothing (#25941): without Persona's head, which is for the model (prompts.PeerShownBody, any language; a screen that
// shows only the head leaves nothing), and with Claude Code's cut row as "…". The sender a relay head names is text of
// the message and is not taken for the sender.
func heldShown(detail string) string {
	cut := heldCutRE.MatchString(detail)
	body, _ := prompts.PeerShownBody(strings.TrimSpace(heldCutRE.ReplaceAllString(detail, "")))
	if cut && body != "" {
		return body + "…"
	}
	return body
}
