package node

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSummarizeAgyTurnClassifies503NoCapacity(t *testing.T) {
	const msg = "API error (attempt 1): transport error (Unavailable, HTTP 503): No capacity available for model gemini-4-neon-high"

	// Structured TurnError from integrations/antigravity/src/errors.ts passes through intact.
	structured := summarizeAgyTurn([]agyStep{
		{seq: 1, Type: "USER_INPUT", Source: "USER_EXPLICIT", Content: "Run tests"},
		{
			seq:     2,
			Type:    "ERROR_MESSAGE",
			Content: msg,
			TurnError: &agyStepTurnError{
				TurnError:     msg,
				TurnErrorKind: proto.TurnErrorTransient,
				TurnErrorCode: proto.TurnErrorCapacityUnavailable,
			},
		},
	})
	if structured.turnErrorKind != proto.TurnErrorTransient || structured.turnErrorCode != proto.TurnErrorCapacityUnavailable {
		t.Fatalf("structured 503: kind=%q code=%q, want transient/%s", structured.turnErrorKind, structured.turnErrorCode, proto.TurnErrorCapacityUnavailable)
	}

	// Text-only exported step (without structured TurnError) falls back to transient + capacity_unavailable.
	exported := summarizeAgyTurn([]agyStep{
		{seq: 1, Type: "USER_INPUT", Source: "USER_EXPLICIT", Content: "Run tests"},
		{seq: 2, Type: "ERROR_MESSAGE", Error: msg},
	})
	if exported.turnErrorKind != proto.TurnErrorTransient || exported.turnErrorCode != proto.TurnErrorCapacityUnavailable {
		t.Fatalf("exported 503: kind=%q code=%q, want transient/%s", exported.turnErrorKind, exported.turnErrorCode, proto.TurnErrorCapacityUnavailable)
	}

	// Real usage-limit quota exhaustion must keep usage_limit and must not become capacity_unavailable.
	quota := summarizeAgyTurn([]agyStep{
		{seq: 1, Type: "USER_INPUT", Source: "USER_EXPLICIT", Content: "Run tests"},
		{seq: 2, Type: "ERROR_MESSAGE", Error: "Individual quota reached. Resets in 5h."},
	})
	if quota.turnErrorKind != proto.TurnErrorUsageLimit || quota.turnErrorCode == proto.TurnErrorCapacityUnavailable {
		t.Fatalf("quota exhaustion misclassified: kind=%q code=%q", quota.turnErrorKind, quota.turnErrorCode)
	}
}
