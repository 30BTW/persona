package entry

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

func TestVerifiedSourceAllowsAskConfirmButCorrectionActionKeepsChannelGate(t *testing.T) {
	ev := Evidence{
		Source: SrcAsk, Ref: "asks/synthetic-card", Day: "2026-12-20",
		Who: WhoSelf, Role: evidenceRoleUser, Authority: AuthDirectSelfCorrection,
		SessionClass: SessionDirectHuman, Quote: "do not mix the synthetic groups",
	}
	if got := ChannelOfWithHint(ev, UnitMeta{}, SessionQuoteHint{}); got != ChannelConfirm {
		t.Fatalf("ask channel = %q, want confirm", got)
	}
	if !IsVerifiedOwnerEvidenceResolved(ev, SessionQuoteHint{}, ev.Quote, true) {
		t.Fatal("structured ask confirmation must pass the shared source layer")
	}
	if IsDirectUserCorrectionEvidenceResolved(ev, SessionQuoteHint{}, ev.Quote, true) {
		t.Fatal("automatic correction actions must retain their original correct/typed channel gate")
	}
}

func TestVerifiedSourceRejectsUnresolvedSpeakerWithoutCueJudgment(t *testing.T) {
	ev := Evidence{
		Source: SrcAssistant, Ref: "chats/persona-synthetic", Day: "2026-12-20",
		Who: "", Role: "", Speaker: norm.UnverifiedSpeaker, Authority: "",
		SessionClass: "", Quote: "synthetic unresolved requirement",
	}
	if IsVerifiedOwnerEvidenceResolved(ev, SessionQuoteHint{SessionClass: SessionDispatchedTask}, ev.Quote, true) {
		t.Fatal("unresolved speaker passed the source layer")
	}
}
