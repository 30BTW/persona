package prompts

import "strings"

// LeaderRulebooks is the snapshot section of the managed rulebooks a leader or the direct main conversation reads
// (assistant/snapshot_rulebooks, docs/assistant/rulebooks.md): each rulebook whose audience includes it and asks for
// the snapshot, rendered from its active rules. It sits in the <persona-context> snapshot, so the node's context diff
// (node/assistant_context.go) carries it: each rulebook is one top-level line whose heading never changes, its rules
// indented under it, so an unchanged rulebook adds nothing to the next message and a changed one is sent alone.
type LeaderRulebooks struct {
	Language string // the answer language's own name; "" is Chinese
	Main     bool   // the main conversation's general rules, not a direction's
	Books    []LeaderRulebook
}

// LeaderRulebook is one rulebook's part: its slug, its active rules as Markdown, and how many lower-priority rules
// were left out to keep it within its snapshot size.
type LeaderRulebook struct {
	Slug     string
	Markdown string
	Omitted  int
}

// leaderRulebookView is a LeaderRulebook as the template reads it: the Markdown's non-blank lines.
type leaderRulebookView struct {
	Slug    string
	Lines   []string
	Omitted int
}

// RenderLeaderRulebooks is the section; empty when there are no rulebooks.
func RenderLeaderRulebooks(d LeaderRulebooks) string {
	if len(d.Books) == 0 {
		return ""
	}
	view := struct {
		Language string
		Main     bool
		Books    []leaderRulebookView
	}{Language: d.Language, Main: d.Main}
	for _, b := range d.Books {
		v := leaderRulebookView{Slug: b.Slug, Omitted: b.Omitted}
		for line := range strings.SplitSeq(b.Markdown, "\n") {
			if line = strings.TrimRight(line, " \t\r"); line != "" {
				v.Lines = append(v.Lines, line)
			}
		}
		view.Books = append(view.Books, v)
	}
	return render("assistant/snapshot_rulebooks", view)
}
