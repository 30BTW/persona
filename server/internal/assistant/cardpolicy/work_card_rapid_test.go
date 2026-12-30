package cardpolicy_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestRapidRuleUserWorkCardClassification(t *testing.T) {
	ruleHeaders := []string{
		i18n.T(i18n.En, "assistant-agents_work.header_wakes"),
		i18n.T(i18n.ZhHans, "assistant-agents_work.header_wakes"),
		i18n.T(i18n.Ja, "assistant-agents_work.header_wakes"),
		i18n.T(i18n.En, "assistant-agents_work.header_limit"),
		i18n.T(i18n.ZhHans, "assistant-agents_work.header_limit"),
		i18n.T(i18n.Ja, "assistant-agents_work.header_limit"),
		i18n.T(i18n.En, "assistant-agents_work.header_model"),
		i18n.T(i18n.ZhHans, "assistant-agents_work.header_model"),
		i18n.T(i18n.Ja, "assistant-agents_work.header_model"),
	}
	nonRuleHeaders := []string{
		"",
		"   ",
		i18n.T(i18n.En, "assistant-agents_work.header_auth"),
		i18n.T(i18n.ZhHans, "assistant-agents_work.header_auth"),
		"Custom Header",
	}
	allHeaders := append(slices.Clone(ruleHeaders), nonRuleHeaders...)

	rapid.Check(t, func(t *rapid.T) {
		kind := rapid.SampledFrom([]string{
			proto.IxQuestion, proto.IxPermission, proto.IxPlan, proto.IxScreen, proto.IxElicitation,
		}).Draw(t, "kind")
		tool := rapid.SampledFrom([]string{
			assistantwire.WorkCardTool, "AskUserQuestion", "ask_user", "Bash", "",
		}).Draw(t, "tool")
		priv := rapid.Bool().Draw(t, "private")
		qCount := rapid.IntRange(0, 2).Draw(t, "qCount")
		header := rapid.SampledFrom(allHeaders).Draw(t, "header")
		qText := rapid.SampledFrom([]string{"waiting on CI checks", "waiting on CI checks?", "等检查？"}).Draw(t, "qText")

		ix := proto.Interaction{
			ID: "work_prop", MachineID: "alias-box", SessionID: "s1",
			Private: priv, Kind: kind, ToolName: tool,
		}
		for i := range qCount {
			h := ""
			if i == 0 {
				h = header
			}
			ix.Questions = append(ix.Questions, proto.Question{Header: h, Question: qText})
		}

		hasWork := rapid.Bool().Draw(t, "hasWork")
		work := proto.WorkState{
			Phase: proto.WorkBlocked,
			By:    rapid.SampledFrom([]string{"rule", "model", "report", ""}).Draw(t, "by"),
			On:    rapid.SampledFrom([]string{proto.WaitUser, proto.WaitExternal, proto.WaitTransient, proto.WaitAgent, ""}).Draw(t, "on"),
		}
		if rapid.Bool().Draw(t, "hasCloseout") {
			work.Closeout = &proto.Closeout{Status: proto.CloseoutBlocked, Unblock: "user"}
		}
		if rapid.Bool().Draw(t, "hasLink") {
			work.Link = &proto.WorkLink{URL: "https://example.com/auth/login"}
		}

		got := cardpolicy.RuleUserWorkCard(ix, hasWork, work)
		mayBe := cardpolicy.MayBeRuleUserWorkCard(ix)

		// Soundness: RuleUserWorkCard must always be a subset of MayBeRuleUserWorkCard.
		if got && !mayBe {
			t.Fatalf("RuleUserWorkCard=true but MayBeRuleUserWorkCard=false for ix=%+v", ix)
		}

		// Independent specification oracle.
		eligible := !priv && kind == proto.IxQuestion && tool == assistantwire.WorkCardTool && qCount > 0
		var want bool
		switch {
		case !eligible:
			want = false
		case hasWork:
			want = work.By == "rule" && work.On == proto.WaitUser && work.Closeout == nil && work.Link == nil
		default:
			want = slices.Contains(ruleHeaders, strings.TrimSpace(header))
		}
		if got != want {
			t.Fatalf("RuleUserWorkCard(%+v, hasWork=%v, work=%+v) = %v, want %v", ix, hasWork, work, got, want)
		}

		// RuleUserWorkCardFor: direct match, canonical fallback, or ID-mismatch fallback to header.
		entryLocation := rapid.SampledFrom([]string{"none", "direct", "canonical", "wrong_id"}).Draw(t, "entryLoc")
		canon := "real-box"
		gotFor := cardpolicy.RuleUserWorkCardFor(ix, canon, func(m, sid string) (string, proto.WorkState, bool) {
			if sid != ix.SessionID {
				return "", proto.WorkState{}, false
			}
			switch entryLocation {
			case "direct":
				if m == ix.MachineID {
					return ix.ID, work, true
				}
			case "canonical":
				if m == canon {
					return ix.ID, work, true
				}
			case "wrong_id":
				if m == ix.MachineID {
					return "other_id", work, true
				}
			}
			return "", proto.WorkState{}, false
		})
		wantFor := cardpolicy.RuleUserWorkCard(ix, entryLocation == "direct" || entryLocation == "canonical", work)
		if gotFor != wantFor {
			t.Fatalf("RuleUserWorkCardFor(loc=%s) = %v, want %v", entryLocation, gotFor, wantFor)
		}
	})
}
