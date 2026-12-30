package integration_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAutonomousAskPreparedOpensOwnerCardForReviewAndOwnerOnlyBoundaries(t *testing.T) {
	ctx := context.Background()
	svc, hub, _ := seedTrustedService(t, permissions.OrchestrationAutonomous)
	now := time.Now().UTC()
	fullPreview := &proto.ApprovalMessagePreview{
		Channel: "exampleim_send", Operation: "send", TargetID: "oc_1", Body: "hello team",
	}

	for _, tc := range []struct {
		name string
		ix   proto.Interaction
		op   approval.Operation
	}{
		{
			name: "owner_only_confirm_each_with_full_preview",
			ix: proto.Interaction{
				ID: "ix_confirm_each", MachineID: "server", SessionID: "main-sess",
				Kind: proto.IxPermission, ToolName: "exampleim_send",
				OutwardWrite: true, DecisionClass: proto.DecisionOutward,
				Summary: "Send update", ToolInput: json.RawMessage(`{"chat":"oc_1","text":"hello team"}`),
				MessagePreview: fullPreview, CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute),
			},
			op: approval.Operation{OwnerOnly: true},
		},
		{
			name: "private_privacy_review_with_full_preview",
			ix: proto.Interaction{
				ID: "ix_privacy_review", MachineID: "server", SessionID: "main-sess",
				Kind: proto.IxPermission, ToolName: "exampleim_send",
				OutwardWrite: true, DecisionClass: proto.DecisionOutward, Private: true,
				Summary: "Privacy review required", ToolInput: json.RawMessage(`{"chat":"oc_1","text":"hello team"}`),
				MessagePreview: fullPreview, CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute),
			},
			op: approval.Operation{OwnerOnly: true},
		},
		{
			name: "outward_missing_preview_requires_review",
			ix: proto.Interaction{
				ID: "ix_missing_preview", MachineID: "server", SessionID: "main-sess",
				Kind: proto.IxPermission, ToolName: "exampleim_send",
				OutwardWrite: true, DecisionClass: proto.DecisionOutward,
				Summary: "Send update", RequiresReview: true,
				ToolInput: json.RawMessage(`{"chat":"oc_1","text":"hello team"}`),
				CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute),
			},
			op: approval.Operation{},
		},
		{
			name: "non_outward_requires_review",
			ix: proto.Interaction{
				ID: "ix_non_outward_review", MachineID: "server", SessionID: "main-sess",
				Kind: proto.IxPermission, ToolName: "mail_move",
				DecisionClass: proto.DecisionOwnerKnows,
				Summary:       "Move mail", RequiresReview: true,
				ToolInput: json.RawMessage(`{"uid":1}`),
				CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute),
			},
			op: approval.Operation{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			applied := 0
			op := tc.op
			op.Apply = func(_ context.Context, r proto.Resolution) (string, error) {
				if !r.UserAllowed() {
					return "", approval.ErrNotApplied
				}
				applied++
				return "sent", nil
			}
			callCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := svc.AskPreparedCard(callCtx, tc.ix, op)
				done <- err
			}()
			select {
			case card := <-hub.cards:
				if card.ID != tc.ix.ID {
					t.Fatalf("card.ID = %q, want %q", card.ID, tc.ix.ID)
				}
			case err := <-done:
				t.Fatalf("settled without opening owner confirmation card: %v", err)
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for owner confirmation card")
			}
			cancel()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for AskPreparedCard to exit after cancel")
			}
			if applied != 0 {
				t.Fatalf("write executed %d times without owner approval", applied)
			}
		})
	}
}
