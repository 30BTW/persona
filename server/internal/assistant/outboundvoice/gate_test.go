package outboundvoice

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/voicelint"
)

func boolPtr(b bool) *bool { return &b }

func TestScrubIngressClearsLintReportAndDraftSHA(t *testing.T) {
	ix := proto.Interaction{
		ID:          "ix_1",
		DraftSHA256: "deadbeef",
		LintReport: &proto.VoiceLintReport{
			Lang: proto.VoiceLintLangEn,
			HardBlocks: []proto.VoiceLintHardBlock{
				{Code: proto.VoiceLintHardBlockCodePOLARITYFLIP, Msg: "forged"},
			},
		},
	}
	ScrubIngress(&ix)
	if ix.LintReport != nil || ix.DraftSHA256 != "" {
		t.Fatalf("ScrubIngress did not clear lint fields: report=%+v sha=%q", ix.LintReport, ix.DraftSHA256)
	}
	ScrubIngress(nil) // safe no-op
}

func TestShouldApplyStyleAndAutoFixMixedPolicy(t *testing.T) {
	botOnly := []proto.SenderOption{
		{Key: "c:bot", Identity: proto.OutboundIdentityBot},
	}
	mixed := []proto.SenderOption{
		{Key: "c:bot", Identity: proto.OutboundIdentityBot},
		{Key: "c:user", Identity: proto.OutboundIdentityUser},
	}
	disabledUser := []proto.SenderOption{
		{Key: "c:bot", Identity: proto.OutboundIdentityBot},
		{Key: "c:user", Identity: proto.OutboundIdentityUser, Disabled: true},
	}

	if ShouldApplyStyleAndAutoFix("bot", botOnly, false) {
		t.Fatal("bot-only message_send must not enable user style/auto-fix")
	}
	if ShouldApplyStyleAndAutoFix("bot", disabledUser, false) {
		t.Fatal("bot default with disabled user option must not enable user style/auto-fix")
	}
	if !ShouldApplyStyleAndAutoFix("user", botOnly, false) {
		t.Fatal("user default identity must enable style/auto-fix")
	}
	if !ShouldApplyStyleAndAutoFix("bot", mixed, false) {
		t.Fatal("mixed bot/user options with enabled user identity must enable style/auto-fix")
	}
	if !ShouldApplyStyleAndAutoFix("bot", botOnly, true) {
		t.Fatal("trusted node larkgate outward write must enable style/auto-fix")
	}
}

func TestAutoFixAndLintMessageSendPolicySeparation(t *testing.T) {
	// i18n-ignore: Chinese linguistic test fixture
	raw := "这个 API 已经就绪。"

	// User identity applies mechanical auto-fixes before freezing the card.
	fixed, fixes := AutoFixMessageSendRaw(raw, "user", nil)
	if fixed == raw || len(fixes) != 2 || fixes[0] != proto.VoiceAutoFixCodeCjkLatinSpace || fixes[1] != proto.VoiceAutoFixCodeTrailingPeriod {
		t.Fatalf("expected canonical user auto-fixes [cjk_latin_space trailing_period]; got %q fixes=%v", fixed, fixes)
	}
	rep, sha := LintMessageSend(fixed, "", "user", nil, fixes)
	if rep == nil || len(rep.AutoFixes) != len(fixes) || rep.AutoFixes[0] != proto.VoiceAutoFixCodeCjkLatinSpace {
		t.Fatalf("expected canonical AutoFixes carried in report, got %+v", rep)
	}
	if sha != voicelint.DraftSHA256(fixed) {
		t.Fatalf("sha = %q, want %q", sha, voicelint.DraftSHA256(fixed))
	}
	if !HasHardBlocks("我直接帮你把配置改掉") || HasHardBlocks("今天先看下日志") { // i18n-ignore: Chinese linguistic test fixture
		t.Fatal("HasHardBlocks did not distinguish commitment from benign draft")
	}

	// Bot-only identity skips auto-fix and soft hints, but still enforces hard blocks.
	botFixed, botFixes := AutoFixMessageSendRaw(raw, "bot", []proto.SenderOption{{Key: "c:bot", Identity: proto.OutboundIdentityBot}})
	if botFixed != raw || len(botFixes) != 0 {
		t.Fatalf("bot-only auto-fix must be no-op, got %q fixes=%v", botFixed, botFixes)
	}
	// i18n-ignore: Chinese linguistic test fixture
	botCommitment := "我直接帮你把这个问题改掉。"
	botRep, _ := LintMessageSend(botCommitment, "", "bot", []proto.SenderOption{{Key: "c:bot", Identity: proto.OutboundIdentityBot}}, nil)
	if botRep == nil || len(botRep.HardBlocks) == 0 {
		t.Fatalf("bot-only card must still surface hard blocks, got %+v", botRep)
	}
	if len(botRep.SoftHints) != 0 {
		t.Fatalf("bot-only card must omit soft hints, got %+v", botRep.SoftHints)
	}
}

func TestPrepareNodeInteractionIsLintOnlyAndNeverMutatesEditableText(t *testing.T) {
	// i18n-ignore: Chinese linguistic test fixture
	original := "这个 API 已经就绪，我直接帮你把配置改掉。"
	ix := proto.Interaction{
		ID:           "ix_node_1",
		Kind:         proto.IxPermission,
		OutwardWrite: true,
		Summary:      "Run outbound message tool",
		EditableText: original,
		// Forged ingress metadata must be scrubbed and recomputed by manager.
		DraftSHA256: "0000000000000000",
		LintReport: &proto.VoiceLintReport{
			Lang: proto.VoiceLintLangEn,
			HardBlocks: []proto.VoiceLintHardBlock{
				{Code: proto.VoiceLintHardBlockCodeMISSINGURL, Msg: "forged"},
			},
		},
	}

	PrepareNodeInteraction(&ix, i18n.En)

	if ix.EditableText != original {
		t.Fatalf("PrepareNodeInteraction MUST NEVER mutate EditableText: got %q, want %q", ix.EditableText, original)
	}
	if ix.DraftSHA256 != voicelint.DraftSHA256(original) {
		t.Fatalf("DraftSHA256 = %q, want %q", ix.DraftSHA256, voicelint.DraftSHA256(original))
	}
	if ix.LintReport == nil || len(ix.LintReport.HardBlocks) == 0 {
		t.Fatalf("expected UNPROMPTED_COMMITMENT hard block, got %+v", ix.LintReport)
	}
	for _, hb := range ix.LintReport.HardBlocks {
		if hb.Code == proto.VoiceLintHardBlockCodeMISSINGURL && hb.Msg == "forged" {
			t.Fatal("forged ingress hard block survived PrepareNodeInteraction")
		}
	}
	if len(ix.LintReport.AutoFixes) != 0 {
		t.Fatalf("nodeInteraction must never apply auto-fixes, got %v", ix.LintReport.AutoFixes)
	}
	if !strings.Contains(ix.Summary, HardBlockSummaryLine(i18n.En, ix.LintReport)) {
		t.Fatalf("expected N-1 hard-block warning prepended to Summary, got %q", ix.Summary)
	}
}

func TestPrepareNodeInteractionIgnoresNonOutwardCards(t *testing.T) {
	ix := proto.Interaction{
		ID:           "ix_local",
		Kind:         proto.IxPermission,
		OutwardWrite: false,
		EditableText: "Hello world",
		DraftSHA256:  "forged",
		LintReport:   &proto.VoiceLintReport{Lang: proto.VoiceLintLangEn},
	}
	PrepareNodeInteraction(&ix, i18n.En)
	if ix.LintReport != nil || ix.DraftSHA256 != "" {
		t.Fatalf("non-outward card should stay scrubbed, got report=%+v sha=%q", ix.LintReport, ix.DraftSHA256)
	}
}

func TestLintInboxReplySourceOnlyFactsAvoidsFalseMissingURL(t *testing.T) {
	itemCtx := "Alice: Please see https://example.com/tickets/10042 for the rollout notes. Status is blocked."
	// Short benign reply should NOT raise MISSING_URL from historical thread context.
	rep := LintInboxReply("Got it, checking now.", itemCtx, "")
	if rep != nil && len(rep.HardBlocks) > 0 {
		t.Fatalf("benign inbox reply triggered false hard blocks: %+v", rep.HardBlocks)
	}
	// Answering another person's incoming question with a new time/status or a polite decline must NOT trigger false hard blocks.
	incomingQ := "今天下午方便约个会吗？" // i18n-ignore: Chinese linguistic test fixture
	for _, benignReply := range []string{
		"没问题，15点聊",     // i18n-ignore: Chinese linguistic test fixture
		"今天下午不方便，改明天吧", // i18n-ignore: Chinese linguistic test fixture
	} {
		if r := LintInboxReply(benignReply, incomingQ, ""); r != nil && len(r.HardBlocks) > 0 {
			t.Fatalf("benign reply %q to incoming question triggered false hard blocks: %+v", benignReply, r.HardBlocks)
		}
	}
	// Unprompted commitment MUST still trigger hard block even without owner instruction.
	for _, commitReply := range []string{
		"I'll go ahead and update your rollout config now.",
		"我直接帮你把配置改掉", // i18n-ignore: Chinese linguistic test fixture
	} {
		badRep := LintInboxReply(commitReply, incomingQ, "")
		if badRep == nil || len(badRep.HardBlocks) == 0 || badRep.HardBlocks[0].Code != proto.VoiceLintHardBlockCodeUNPROMPTEDCOMMITMENT {
			t.Fatalf("expected UNPROMPTED_COMMITMENT on %q, got %+v", commitReply, badRep)
		}
	}
	// Contradicting an explicit owner instruction MUST still trigger POLARITY_FLIP.
	flipRep := LintInboxReply("The rollout is ready now.", incomingQ, "Tell them the rollout is not ready yet.")
	if flipRep == nil || len(flipRep.HardBlocks) == 0 || flipRep.HardBlocks[0].Code != proto.VoiceLintHardBlockCodePOLARITYFLIP {
		t.Fatalf("expected POLARITY_FLIP against owner instruction, got %+v", flipRep)
	}
}

func TestValidateVoiceGateResolutionAllPaths(t *testing.T) {
	// i18n-ignore: Chinese linguistic test fixture
	draftWithCommit := "我直接帮你把配置改掉"
	cleanEdit := "今天先排查原因，有进展再同步" // i18n-ignore: Chinese linguistic test fixture
	stillBadEdit := "要不我先帮你把分支合了" // i18n-ignore: Chinese linguistic test fixture

	rep, sha := LintMessageSend(draftWithCommit, "", "user", nil, nil)
	if rep == nil || len(rep.HardBlocks) == 0 {
		t.Fatalf("test fixture must trigger hard block, got %+v", rep)
	}
	ix := proto.Interaction{
		ID:           "ix_gate_1",
		Kind:         proto.IxPermission,
		ToolName:     "message_send",
		EditableText: draftWithCommit,
		DraftSHA256:  sha,
		LintReport:   rep,
	}

	t.Run("invalid_edit_reason_rejected", func(t *testing.T) {
		err := ValidateVoiceGateResolution(ix, proto.Resolution{
			Allow:      boolPtr(false),
			EditReason: proto.VoiceLintEditReason("made_up"),
		}, "")
		if !errors.Is(err, ErrInvalidEditReason) {
			t.Fatalf("err = %v, want ErrInvalidEditReason", err)
		}
	})

	t.Run("edit_reason_on_unedited_allow_rejected", func(t *testing.T) {
		err := ValidateVoiceGateResolution(ix, proto.Resolution{
			Allow:         boolPtr(true),
			AckHardBlocks: true,
			EditReason:    proto.VoiceLintEditReasonTone,
		}, "")
		if !errors.Is(err, ErrInvalidEditReason) {
			t.Fatalf("err = %v, want ErrInvalidEditReason", err)
		}
	})

	t.Run("edit_reason_on_dismiss_rejected", func(t *testing.T) {
		err := ValidateVoiceGateResolution(ix, proto.Resolution{
			Dismiss:    true,
			EditReason: proto.VoiceLintEditReasonTooLong,
		}, "")
		if !errors.Is(err, ErrInvalidEditReason) {
			t.Fatalf("err = %v, want ErrInvalidEditReason", err)
		}
	})

	t.Run("edit_reason_on_deny_allowed", func(t *testing.T) {
		err := ValidateVoiceGateResolution(ix, proto.Resolution{
			Allow:      boolPtr(false),
			EditReason: proto.VoiceLintEditReasonOverstepped,
		}, "")
		if err != nil {
			t.Fatalf("valid edit_reason on Deny should pass, got %v", err)
		}
	})

	t.Run("approved_text_sha_mismatch_returns_conflict_err", func(t *testing.T) {
		err := ValidateVoiceGateResolution(ix, proto.Resolution{
			Allow:              boolPtr(true),
			AckHardBlocks:      true,
			ApprovedTextSHA256: strings.Repeat("a", 64),
		}, "")
		if !errors.Is(err, ErrApprovedTextMismatch) {
			t.Fatalf("err = %v, want ErrApprovedTextMismatch", err)
		}
	})

	t.Run("unedited_allow_on_hard_block_requires_ack", func(t *testing.T) {
		err := ValidateVoiceGateResolution(ix, proto.Resolution{
			Allow:              boolPtr(true),
			ApprovedTextSHA256: sha,
		}, "")
		if !errors.Is(err, ErrAckRequired) {
			t.Fatalf("err = %v, want ErrAckRequired", err)
		}
	})

	t.Run("unedited_allow_with_ack_and_matching_sha_passes", func(t *testing.T) {
		err := ValidateVoiceGateResolution(ix, proto.Resolution{
			Allow:              boolPtr(true),
			AckHardBlocks:      true,
			ApprovedTextSHA256: strings.ToUpper(sha),
		}, "")
		if err != nil {
			t.Fatalf("expected acked unedited Allow to pass, got %v", err)
		}
	})

	t.Run("edited_allow_that_fixes_hard_block_passes_without_ack", func(t *testing.T) {
		err := ValidateVoiceGateResolution(ix, proto.Resolution{
			Allow:              boolPtr(true),
			EditedText:         cleanEdit,
			ApprovedTextSHA256: voicelint.DraftSHA256(cleanEdit),
			EditReason:         proto.VoiceLintEditReasonOverstepped,
		}, "")
		if err != nil {
			t.Fatalf("expected clean edited Allow to pass without ack, got %v", err)
		}
	})

	t.Run("edited_allow_with_crlf_matches_canonical_sha", func(t *testing.T) {
		editedCRLF := cleanEdit + "\r\nLine 2"
		err := ValidateVoiceGateResolution(ix, proto.Resolution{
			Allow:              boolPtr(true),
			EditedText:         editedCRLF,
			ApprovedTextSHA256: voicelint.DraftSHA256(cleanEdit + "\nLine 2"),
		}, "")
		if err != nil {
			t.Fatalf("expected canonical LF SHA match for CRLF edited text, got %v", err)
		}
	})

	t.Run("edited_allow_still_triggering_hard_block_requires_ack", func(t *testing.T) {
		err := ValidateVoiceGateResolution(ix, proto.Resolution{
			Allow:              boolPtr(true),
			EditedText:         stillBadEdit,
			ApprovedTextSHA256: voicelint.DraftSHA256(stillBadEdit),
		}, "")
		if !errors.Is(err, ErrAckRequired) {
			t.Fatalf("err = %v, want ErrAckRequired when edited text still triggers hard block", err)
		}
		err = ValidateVoiceGateResolution(ix, proto.Resolution{
			Allow:              boolPtr(true),
			EditedText:         stillBadEdit,
			AckHardBlocks:      true,
			ApprovedTextSHA256: voicelint.DraftSHA256(stillBadEdit),
		}, "")
		if err != nil {
			t.Fatalf("expected acked edited Allow to pass, got %v", err)
		}
	})

	t.Run("edited_allow_rechecks_against_durable_source_facts", func(t *testing.T) {
		// Source says "not ready"; edited text flips polarity to "ready" without ack.
		src := "The release is not ready yet."
		srcRep, srcSHA := LintMessageSend("The release is ready now.", src, "user", nil, nil)
		srcIx := proto.Interaction{
			ID:           "ix_src_1",
			Kind:         proto.IxPermission,
			ToolName:     "message_send",
			EditableText: "The release is ready now.",
			DraftSHA256:  srcSHA,
			LintReport:   srcRep,
		}
		meta, _ := json.Marshal(map[string]any{"source_facts": src})
		if got := DurableSourceFacts(meta); got != src {
			t.Fatalf("DurableSourceFacts = %q, want %q", got, src)
		}
		stillFlipped := "Yes, the release is ready today."
		err := ValidateVoiceGateResolution(srcIx, proto.Resolution{
			Allow:              boolPtr(true),
			EditedText:         stillFlipped,
			ApprovedTextSHA256: voicelint.DraftSHA256(stillFlipped),
		}, src)
		if !errors.Is(err, ErrAckRequired) {
			t.Fatalf("expected ErrAckRequired when edited text still flips source polarity, got %v", err)
		}
		fixedText := "The release is not ready yet; we will update once checks pass."
		err = ValidateVoiceGateResolution(srcIx, proto.Resolution{
			Allow:              boolPtr(true),
			EditedText:         fixedText,
			ApprovedTextSHA256: voicelint.DraftSHA256(fixedText),
			EditReason:         proto.VoiceLintEditReasonFactError,
		}, src)
		if err != nil {
			t.Fatalf("expected fixed text aligned with source facts to pass, got %v", err)
		}
	})
}

func TestPrependHardBlockSummaryIdempotent(t *testing.T) {
	rep := &proto.VoiceLintReport{
		Lang: proto.VoiceLintLangEn,
		HardBlocks: []proto.VoiceLintHardBlock{
			{Code: proto.VoiceLintHardBlockCodePOLARITYFLIP, Msg: "Polarity reversed"},
		},
	}
	once := PrependHardBlockSummary(i18n.En, "Original summary", rep)
	twice := PrependHardBlockSummary(i18n.En, once, rep)
	if once != twice {
		t.Fatalf("PrependHardBlockSummary not idempotent:\nonce=%q\ntwice=%q", once, twice)
	}
	if !strings.Contains(once, "Polarity reversed") || !strings.Contains(once, "Original summary") {
		t.Fatalf("unexpected summary: %q", once)
	}
}
