package export

import (
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"strings"
	"testing"
)

// Cover old stored stable rows before the next settlement pass. Check the written
// artifact so the tool index and skill rendering share the admission decision.
func TestToolSkillRequiresSupport(t *testing.T) {
	st := fixture()
	tool := st.Entries["t-0000000001"]
	tool.Count = 1
	dir := t.TempDir()
	skill := func() string {
		compile(t, st, dir, &echo{})
		return read(t, dir, "assistant/skills/enkeep-machines-and-tools/SKILL.md")
	}
	if strings.Contains(skill(), tool.Object) {
		t.Fatal("one tool result entered skill")
	}
	tool.Evidence = []entry.Evidence{{Source: entry.SrcAssistant, Authority: entry.AuthDirectSelfCorrection, Who: entry.WhoSelf, Role: "user", Quote: "Use the alternate reader"}}
	if !strings.Contains(skill(), tool.Object) {
		t.Fatal("direct user correction missing")
	}
	tool.Evidence = nil
	tool.Count = 2
	if !strings.Contains(skill(), tool.Object) {
		t.Fatal("independent observations missing")
	}
	tool.Fix = "Simply retry the same request."
	if strings.Contains(skill(), tool.Object) {
		t.Fatal("old unverified retry advice entered skill")
	}
}

func TestUsablePreservesExplicitUserConfirmationAndPrimaryEvidence(t *testing.T) {
	st := fixture()
	directPrimary := entry.Evidence{
		Source:    entry.SrcAssistant,
		Ref:       "chats/direct-1",
		Who:       entry.WhoSelf,
		Role:      "user",
		Authority: entry.AuthDirectSelfStatement,
		Quote:     "Keep status updates short",
	}
	memoryRow := entry.Evidence{
		Source: entry.SrcMemory,
		Ref:    "memory/notes.md",
		Quote:  "Keep status updates short",
	}
	dispatchRow := entry.Evidence{
		Source:    entry.SrcAgent,
		Ref:       "agents/host/session-1",
		Who:       entry.WhoSelf,
		Role:      "user",
		Authority: entry.AuthAutomatedDispatch,
		Quote:     "Keep status updates short",
	}

	cases := []struct {
		name string
		e    *entry.Entry
		want bool
	}{
		{
			name: "pinned assistant note stays usable",
			e: &entry.Entry{
				ID:     "i-pinned-note",
				Facet:  entry.Interaction,
				Origin: entry.OriginAssistantNote,
				Status: entry.Stable,
				Pinned: true,
			},
			want: true,
		},
		{
			name: "user-edited assistant note stays usable",
			e: &entry.Entry{
				ID:     "i-edited-note",
				Facet:  entry.Interaction,
				Origin: entry.OriginAssistantNote,
				Status: entry.Stable,
				User:   &entry.UserEdit{Text: "Keep status updates short"},
			},
			want: true,
		},
		{
			name: "user verdict right keeps assistant note usable",
			e: &entry.Entry{
				ID:       "i-right-note",
				Facet:    entry.Interaction,
				Origin:   entry.OriginAssistantNote,
				Status:   entry.Stable,
				Verdicts: []entry.Verdict{{By: "user", Mark: "right"}},
			},
			want: true,
		},
		{
			name: "mixed primary and secondary evidence stays usable",
			e: &entry.Entry{
				ID:       "i-mixed",
				Facet:    entry.Interaction,
				Status:   entry.Stable,
				Evidence: []entry.Evidence{memoryRow, dispatchRow, directPrimary},
			},
			want: true,
		},
		{
			name: "unconfirmed pure assistant note excluded",
			e: &entry.Entry{
				ID:     "i-pure-note",
				Facet:  entry.Interaction,
				Origin: entry.OriginAssistantNote,
				Status: entry.Stable,
			},
			want: false,
		},
		{
			name: "pure personal dispatch excluded",
			e: &entry.Entry{
				ID:       "i-pure-dispatch",
				Facet:    entry.Interaction,
				Status:   entry.Stable,
				Evidence: []entry.Evidence{dispatchRow},
			},
			want: false,
		},
		{
			name: "latest user verdict wrong excluded even when pinned",
			e: &entry.Entry{
				ID:       "i-wrong-pinned",
				Facet:    entry.Interaction,
				Origin:   entry.OriginAssistantNote,
				Status:   entry.Stable,
				Pinned:   true,
				Verdicts: []entry.Verdict{{By: "user", Mark: "right"}, {By: "user", Mark: "wrong"}},
			},
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Usable(st, tc.e); got != tc.want {
				t.Fatalf("Usable() = %v, want %v", got, tc.want)
			}
		})
	}
}
