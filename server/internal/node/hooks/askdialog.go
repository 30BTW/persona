package hooks

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"mvdan.cc/sh/v3/syntax"
)

// Replaced reports that hooks of session id wait, and none of them on the question dialog d asks: d was answered and
// another took its place, though the screen d was read from does not show that (#45688). Only a shell command and an
// AskUserQuestion of one question can be compared whole. Of several questions the hook does not say which one the
// terminal is at, so they count as another question, like any other ask (an edit, a plan, an MCP tool): the ask's own
// card takes the answer. False while nothing waits: the node then has the screen alone to go by.
func (a *ActiveAsks) Replaced(id string, d *dialogwire.Dialog) bool {
	if d == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	replaced := false
	for _, w := range a.waiting[id] {
		// An app-server's approval (codex) is on no terminal: it says nothing of the dialog there.
		if w.ctx.Err() != nil || w.ix.Agent == "codex" {
			continue
		}
		if asks(d, w.ix) {
			return false
		}
		replaced = true
	}
	return replaced
}

// asks reports that dialog d asks what ix does.
func asks(d *dialogwire.Dialog, ix proto.Interaction) bool {
	if len(ix.Questions) == 0 {
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(ix.ToolInput, &fields)
		return ix.ToolName == "Bash" && d.Command != "" && sameCommand(d.Command, stringField(fields, "command"))
	}
	q := ix.Questions[0]
	if d.Review { // the page before the answers go in lists the question
		return len(ix.Questions) == 1 && strings.Contains(squash(d.Detail), squash(q.Question))
	}
	return len(ix.Questions) == 1 && asksQuestion(d, q)
}

// sameCommand proves that the displayed command and the hook's command are the same. Exact text also covers shell
// syntax the parser does not follow; different text that either parse cannot prove fails closed.
func sameCommand(shown, asked string) bool {
	if shown == asked {
		return true
	}
	shownTree, shownErr := shellcmd.ParseAST(shown)
	askedTree, askedErr := shellcmd.ParseAST(asked)
	if shownErr != nil || askedErr != nil {
		return false
	}
	var shownText, askedText strings.Builder
	if syntax.NewPrinter().Print(&shownText, shownTree) != nil || syntax.NewPrinter().Print(&askedText, askedTree) != nil {
		return false
	}
	return shownText.String() == askedText.String()
}

// asksQuestion reports that d shows q and its choices. A narrow terminal wraps the question onto rows of which d keeps
// the last apart, and an option's label onto its detail.
func asksQuestion(d *dialogwire.Dialog, q proto.Question) bool {
	asked, shown := squash(q.Question), 0
	for _, row := range strings.Split(d.Question+"\n"+d.Detail, "\n") {
		row = squash(row)
		if !strings.Contains(asked, row) {
			return false
		}
		shown += len(row)
	}
	if shown != len(asked) || len(d.Options) < len(q.Options) {
		return false
	}
	// The option's name and its description are one whole text: a screen whose option
	// starts with the waited label ("Run anyway" vs "Run"), or whose description was
	// cut by a narrow pane, is a different question, never a prefix match.
	for i, o := range q.Options {
		if d.Options[i].Kind != "" {
			return false
		}
		shown := squash(d.Options[i].Label + d.Options[i].Detail)
		askedOption := squash(o.Label + o.Description)
		if shown != askedOption {
			return false
		}
	}
	return len(d.Options) == len(q.Options) || d.Options[len(q.Options)].Kind != ""
}

// squash is prose s without its white space, which wrapping changes. Not for a command.
func squash(s string) string { return strings.Join(strings.Fields(s), "") }
