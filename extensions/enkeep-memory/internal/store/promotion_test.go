package store

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestSecondaryObservationExplicitUserConfirmation(t *testing.T) {
	st := &State{}
	cases := []struct {
		name string
		e    *entry.Entry
		want bool
	}{
		{
			name: "pure assistant note stays blocked",
			e: &entry.Entry{
				Facet:  entry.Interaction,
				Origin: entry.OriginAssistantNote,
			},
			want: true,
		},
		{
			name: "legacy handwritten note stays blocked",
			e: &entry.Entry{
				Facet:  entry.World,
				Origin: entry.Handwritten,
			},
			want: true,
		},
		{
			name: "pinned assistant note allowed",
			e: &entry.Entry{
				Facet:  entry.Interaction,
				Origin: entry.OriginAssistantNote,
				Pinned: true,
			},
			want: false,
		},
		{
			name: "user-edited assistant note allowed",
			e: &entry.Entry{
				Facet:  entry.Interaction,
				Origin: entry.OriginAssistantNote,
				User:   &entry.UserEdit{Text: "Keep responses brief."},
			},
			want: false,
		},
		{
			name: "user confirmed seed with memory evidence allowed",
			e: &entry.Entry{
				Facet:      entry.Interaction,
				Origin:     entry.Seed,
				TrustLevel: entry.SeedTrustUserConfirmed,
				Evidence:   []entry.Evidence{{Source: entry.SrcMemory, Ref: "memory/notes.md", Quote: "Keep responses brief"}},
			},
			want: false,
		},
		{
			name: "hypothesis seed with memory evidence stays blocked",
			e: &entry.Entry{
				Facet:      entry.Interaction,
				Origin:     entry.Seed,
				TrustLevel: entry.SeedTrustHypothesis,
				Evidence:   []entry.Evidence{{Source: entry.SrcMemory, Ref: "memory/notes.md", Quote: "Keep responses brief"}},
			},
			want: true,
		},
		{
			name: "latest user verdict right allows assistant note",
			e: &entry.Entry{
				Facet:  entry.Interaction,
				Origin: entry.OriginAssistantNote,
				Verdicts: []entry.Verdict{
					{By: "user", Mark: "wrong"},
					{By: "user", Mark: "right"},
					{By: "model", Mark: "wrong"},
				},
			},
			want: false,
		},
		{
			name: "latest user verdict wrong blocks even when pinned",
			e: &entry.Entry{
				Facet:  entry.Interaction,
				Origin: entry.OriginAssistantNote,
				Pinned: true,
				Verdicts: []entry.Verdict{
					{By: "user", Mark: "right"},
					{By: "user", Mark: "wrong"},
				},
			},
			want: true,
		},
		{
			name: "latest user verdict wrong blocks confirmed seed with secondary evidence",
			e: &entry.Entry{
				Facet:      entry.Interaction,
				Origin:     entry.Seed,
				TrustLevel: entry.SeedTrustUserConfirmed,
				Evidence:   []entry.Evidence{{Source: entry.SrcMemory, Ref: "memory/notes.md"}},
				Verdicts: []entry.Verdict{
					{By: "user", Mark: "wrong"},
					{By: "model", Mark: "right"},
				},
			},
			want: true,
		},
		{
			name: "non-user right verdict does not bypass secondary gate",
			e: &entry.Entry{
				Facet:    entry.Interaction,
				Origin:   entry.OriginAssistantNote,
				Verdicts: []entry.Verdict{{By: "model", Mark: "right"}},
			},
			want: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := st.SecondaryObservation(tc.e); got != tc.want {
				t.Fatalf("SecondaryObservation() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSecondaryObservationMixedAndPureEvidence(t *testing.T) {
	st := &State{}
	directOwner := entry.Evidence{
		Source:    entry.SrcAssistant,
		Ref:       "chats/direct-1",
		Who:       entry.WhoSelf,
		Role:      "user",
		Authority: entry.AuthDirectSelfStatement,
		Quote:     "Run unit checks before opening a pull request",
	}
	weakAgreement := entry.Evidence{
		Source:    entry.SrcAssistant,
		Ref:       "chats/direct-1",
		Who:       entry.WhoSelf,
		Role:      "user",
		Authority: entry.AuthDirectSelfStatement,
		Quote:     "ok",
	}
	dispatchRow := entry.Evidence{
		Source:    entry.SrcAgent,
		Ref:       "agents/host/session-1",
		Who:       entry.WhoSelf,
		Role:      "user",
		Authority: entry.AuthAutomatedDispatch,
		Quote:     "Follow the short checklist",
	}
	memoryRow := entry.Evidence{
		Source: entry.SrcMemory,
		Ref:    "memory/summary.md",
		Quote:  "Follow the short checklist",
	}

	cases := []struct {
		name string
		e    *entry.Entry
		want bool
	}{
		{
			name: "pure memory evidence blocked",
			e: &entry.Entry{
				Facet:    entry.World,
				Evidence: []entry.Evidence{memoryRow},
			},
			want: true,
		},
		{
			name: "pure personal dispatch blocked",
			e: &entry.Entry{
				Facet:    entry.Interaction,
				Evidence: []entry.Evidence{dispatchRow},
			},
			want: true,
		},
		{
			name: "interaction with memory and direct owner primary allowed",
			e: &entry.Entry{
				Facet:    entry.Interaction,
				Evidence: []entry.Evidence{memoryRow, directOwner},
			},
			want: false,
		},
		{
			name: "interaction with dispatch and direct owner primary allowed",
			e: &entry.Entry{
				Facet:    entry.Interaction,
				Evidence: []entry.Evidence{dispatchRow, directOwner},
			},
			want: false,
		},
		{
			name: "assistant note corroborated by direct owner primary allowed",
			e: &entry.Entry{
				Facet:    entry.Interaction,
				Origin:   entry.OriginAssistantNote,
				Evidence: []entry.Evidence{memoryRow, directOwner},
			},
			want: false,
		},
		{
			name: "workflow grounded ruling plus dispatch context allowed",
			e: &entry.Entry{
				Facet:    entry.Workflow,
				Evidence: []entry.Evidence{directOwner, dispatchRow},
			},
			want: false,
		},
		{
			name: "workflow coding-agent user ruling plus stimulus dispatch allowed",
			e: &entry.Entry{
				Facet: entry.Workflow,
				Evidence: []entry.Evidence{
					{
						Source:       entry.SrcAgent,
						Ref:          "agents/host/coding-1",
						SessionClass: entry.SessionCodingAgent,
						Who:          entry.WhoSelf,
						Role:         "user",
						Authority:    entry.AuthDirectSelfStatement,
						Quote:        "Always inventory records and validate identifiers before moving shelves",
					},
					dispatchRow,
				},
			},
			want: false,
		},
		{
			name: "workflow weak agreement plus dispatch context stays blocked",
			e: &entry.Entry{
				Facet:    entry.Workflow,
				Evidence: []entry.Evidence{weakAgreement, dispatchRow},
			},
			want: true,
		},
		{
			name: "workflow empty quote plus dispatch context stays blocked",
			e: &entry.Entry{
				Facet: entry.Workflow,
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Ref: "chats/direct-1", Who: entry.WhoSelf, Role: "user"},
					dispatchRow,
				},
			},
			want: true,
		},
		{
			name: "tools mixed memory and live tool observation allowed",
			e: &entry.Entry{
				Facet: entry.Tools,
				Evidence: []entry.Evidence{
					memoryRow,
					{Source: entry.SrcTools, Ref: "units/a", Role: "tool", Quote: "missing format"},
				},
			},
			want: false,
		},
		{
			name: "world mixed memory and history-only row stays blocked",
			e: &entry.Entry{
				Facet: entry.World,
				Evidence: []entry.Evidence{
					memoryRow,
					{Source: entry.SrcChat, Ref: "chats/old", Era: entry.EraHistory, Who: "person:sample", Quote: "old fact"},
				},
			},
			want: true,
		},
		{
			name: "world mixed memory and dispatch-only row stays blocked",
			e: &entry.Entry{
				Facet:    entry.World,
				Evidence: []entry.Evidence{memoryRow, dispatchRow},
			},
			want: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := st.SecondaryObservation(tc.e); got != tc.want {
				t.Fatalf("SecondaryObservation() = %v, want %v", got, tc.want)
			}
		})
	}
}
