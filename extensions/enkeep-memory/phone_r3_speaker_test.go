package main

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func r3QuoteMetaAndLink(v *wire.View, quote string) (string, string) {
	items := viewItems(v)
	for i, it := range items {
		if it.Text == "「"+quote+"」" && i+1 < len(items) {
			link := ""
			if i+2 < len(items) && items[i+2].Action != nil {
				link = items[i+2].Action.Open
			}
			return items[i+1].Text, link
		}
	}
	return "", ""
}

func TestR3PortraitSpeakerConsistencyFromClick(t *testing.T) {
	const quote = "合成同一句原话"
	agentEv := func(ref, role, speaker string) entry.Evidence {
		ev := r3Evidence(ref, quote)
		ev.Source = entry.SrcAgent
		ev.Role = role
		ev.Speaker = speaker
		return ev
	}
	firstA := agentEv("agents/machine-a/two-persons", "other", "甲")
	secondB := agentEv("agents/machine-a/two-persons", "other", "乙")
	assistant := agentEv("agents/machine-a/enkeep.ses_legacy", "assistant", "")
	legacySelf := agentEv("agents/machine-a/enkeep.ses_legacy", "user", "")
	managedAssistant := agentEv("agents/machine-a/managed-conflict", "assistant", "")
	managedUser := agentEv("agents/machine-a/managed-conflict", "user", "")
	bothA1 := agentEv("agents/machine-a/both-a", "other", "甲")
	bothA2 := agentEv("agents/machine-a/both-a", "other", "甲")

	cases := []struct {
		name       string
		ref        string
		evs        [2]entry.Evidence
		want       string
		wantLink   string
		managedSes bool
	}{
		{"two-persons", firstA.Ref, [2]entry.Evidence{firstA, secondB}, "来源待核", "persona://session/machine-a/two-persons", false},
		{"assistant-legacy-self", assistant.Ref, [2]entry.Evidence{assistant, legacySelf}, "来源待核", "persona://session/machine-a/enkeep.ses_legacy", false},
		{"managed-assistant-user", managedAssistant.Ref, [2]entry.Evidence{managedAssistant, managedUser}, "来源待核", "persona://session/machine-a/managed-conflict", true},
		{"both-same-person", bothA1.Ref, [2]entry.Evidence{bothA1, bothA2}, "甲", "persona://session/machine-a/both-a", false},
	}
	for _, tc := range cases {
		for _, reverse := range []bool{false, true} {
			name := tc.name
			if reverse {
				name += "/reversed"
			}
			t.Run(name, func(t *testing.T) {
				a := v4App(t)
				evs := [2]entry.Evidence{tc.evs[0], tc.evs[1]}
				if reverse {
					evs[0], evs[1] = evs[1], evs[0]
				}
				a.c.St.Lock()
				a.c.St.S.Entries["e-speaker-consistency"] = &entry.Entry{ID: "e-speaker-consistency", Facet: entry.Persona,
					Text: "合成说话人一致性", Evidence: evs[:]}
				if tc.managedSes {
					if a.c.St.S.SeenSessions == nil {
						a.c.St.S.SeenSessions = map[string]*store.SeenSession{}
					}
					a.c.St.S.SeenSessions["machine-a/managed-conflict"] = &store.SeenSession{ByPersona: true, SessionClass: entry.SessionDispatchedTask}
				}
				a.c.St.Unlock()
				pt := portrait.New("zh-Hans")
				sec, _ := pt.Section(entry.PortraitDimThinkingDecision)
				sec.Claims = []portrait.PortraitClaim{{ID: "pt-speaker-consistency", Dimension: entry.PortraitDimThinkingDecision,
					Text: "合成线索", Status: entry.PortraitStatusProposed, SourceKind: portrait.SourceMultiScene,
					EvidenceIDs: []string{"e-speaker-consistency"}, Quotes: []portrait.PortraitQuote{{Ref: tc.ref, Text: quote}}}}
				pt.Normalize()
				a.setPortraitLocal(pt)
				v, _ := render(t, a, page{Tab: tabStart, Open: "pt:pt-speaker-consistency"}, "zh-Hans")
				meta, link := r3QuoteMetaAndLink(v, quote)
				if !strings.Contains(meta, tc.want) {
					t.Fatalf("speaker meta = %q, want %q", meta, tc.want)
				}
				if link != tc.wantLink {
					t.Fatalf("link = %q, want %q", link, tc.wantLink)
				}
			})
		}
	}
}

func TestR3PendingSourceAndExitLabelsFromClick(t *testing.T) {
	a := v4App(t)
	pt := portrait.New("zh-Hans")
	sec, _ := pt.Section(entry.PortraitDimThinkingDecision)
	sec.Claims = []portrait.PortraitClaim{{ID: "pt-pending-source", Dimension: entry.PortraitDimThinkingDecision,
		Text: "合成待确认线索", Status: entry.PortraitStatusProposed, SourceKind: portrait.SourceSelfStatement,
		Quotes: []portrait.PortraitQuote{{Source: entry.SrcAssistant, Text: "合成待确认原话", Day: "2026-12-28"}}}}
	pt.Normalize()
	a.setPortraitLocal(pt)
	v, _ := render(t, a, page{Tab: tabStart, Open: "portrait"}, "zh-Hans")
	foundPending := false
	for _, it := range viewItems(v) {
		text := it.Title + it.Subtitle + it.Text
		if strings.Contains(text, "合成待确认原话") {
			foundPending = true
			if !strings.Contains(text, "Persona 助手对话") || strings.Contains(text, "（S1）") {
				t.Fatalf("pending quote source was not localized: %q", text)
			}
		}
	}
	if !foundPending {
		t.Fatal("pending quote line not found")
	}

	manage, raw := render(t, a, page{Tab: tabStart, Open: "manage"}, "zh-Hans")
	_ = manage
	for _, old := range []string{"A 每轮说明块", "B 技能", "C 知识库", "D Agent 项目背景", "E 收件箱分拣和起草", "出口 F", "跟着 A"} {
		if strings.Contains(raw, old) {
			t.Fatalf("exit page still contains internal code label %q", old)
		}
	}
}
