//go:build !assistant_shard || assistant_task

package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestReconcileFoldedEffortOnSessionRow(t *testing.T) {
	row := proto.Session{
		Model:     "gemini-4-neon-high",
		Effort:    "medium",
		ModelPick: &proto.ModelPick{Model: "gemini-4-neon", Effort: "high"},
	}
	reconcileFoldedEffort(&row)
	if row.Effort != "high" {
		t.Fatalf("reconciled effort = %q, want high", row.Effort)
	}
	// Before the next turn runs on the new folded model, keep the previous model's actual effort.
	pending := proto.Session{
		Model:     "claude-sonnet-5-5",
		Effort:    "medium",
		ModelPick: &proto.ModelPick{Model: "gemini-4-neon", Effort: "high"},
	}
	reconcileFoldedEffort(&pending)
	if pending.Effort != "medium" {
		t.Fatalf("pending turn effort = %q, want medium", pending.Effort)
	}
}
