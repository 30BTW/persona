package assistant

import (
	"cmp"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/decisionformat"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
)

// The decision text helpers live in decisionformat (#25309); the root keeps its names for them.
const (
	decisionHeadlineMaxRunes        = decisionformat.HeadlineMaxRunes
	decisionEvidenceMaxRunes        = decisionformat.EvidenceMaxRunes
	decisionCardOptionsMaxRunes     = decisionformat.CardOptionsMaxRunes
	decisionCardRecommendMaxRunes   = decisionformat.CardRecommendMaxRunes
	decisionCardMetaMaxRunes        = decisionformat.CardMetaMaxRunes
	decisionCardVerdictPrefixMargin = decisionformat.CardVerdictPrefixMargin
	decisionCardFirstScreenMaxRunes = decisionformat.CardFirstScreenMaxRunes
)

var (
	splitDecisionText    = decisionformat.Split
	clipWordSafe         = decisionformat.ClipWordSafe
	appendDecisionDetail = decisionformat.AppendDetail
	closeOpenMarkdown    = decisionformat.CloseOpenMarkdown
	cleanDecisionText    = decisionformat.Clean
)

// decisionHeadlineAndDetail resolves a decision ask's concise first-screen headline (<= 120 runes) and
// collapsible detail text for both new (Headline + EvidenceDetail) and legacy (Reason-only) records.
func decisionHeadlineAndDetail(a *acceptance.Ask) (headline, detail string) {
	if a == nil {
		return "", ""
	}
	if strings.TrimSpace(a.Headline) != "" {
		head, overflow := splitDecisionText(a.Headline, decisionHeadlineMaxRunes)
		return head, appendDecisionDetail(overflow, a.EvidenceDetail)
	}
	head, overflow := splitDecisionText(a.Reason, decisionHeadlineMaxRunes)
	return head, appendDecisionDetail(overflow, a.EvidenceDetail)
}

func decisionFullQuestion(a *acceptance.Ask) string {
	if a == nil {
		return ""
	}
	return decisionformat.FullQuestion(a.Reason, a.Headline, a.EvidenceDetail)
}

var fullOptionLeadsToSlice = decisionformat.FullOptionLeadsToSlice

func fullOptionLeadsTo(a *acceptance.Ask, idx int) string {
	if a == nil {
		return ""
	}
	return fullOptionLeadsToSlice(a.Options, a.OptionLeadsFull, idx)
}

func hasOptionLeadsOverflow(a *acceptance.Ask) bool {
	return a != nil && decisionformat.HasOptionLeadsOverflow(a.OptionLeadsFull)
}

func fullDecisionOptions(a *acceptance.Ask) []DecisionOption {
	if a == nil {
		return nil
	}
	return decisionformat.FullDecisionOptions(a.Options, a.OptionLeadsFull)
}

func fullCostOfWaiting(a *acceptance.Ask) string {
	if a == nil {
		return ""
	}
	return cmp.Or(a.CostOfWaitingFull, a.CostOfWaiting)
}
