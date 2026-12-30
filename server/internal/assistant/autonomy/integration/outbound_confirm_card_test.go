package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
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
		{
			name: "ledger_fallback_owner_only_with_preview",
			ix: proto.Interaction{
				ID: "ix_ledger_owner_only", MachineID: "server", SessionID: "main-sess",
				Kind: proto.IxPermission, ToolName: "samplebook_rule_import",
				OutwardWrite: true, DecisionClass: proto.DecisionOutward,
				Summary:        "Import 3 rules into shared-rules",
				ToolInput:      json.RawMessage(`{"rulebook":"shared-rules","items":[{"key":"k1","text":"r1"}]}`),
				MessagePreview: fullPreview,
				CreatedAt:      now, ExpiresAt: now.Add(5 * time.Minute),
			},
			op: approval.Operation{OwnerOnly: true},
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

func TestAskPreparedCardReportsCannotAskAndCardRegistration(t *testing.T) {
	ctx := context.Background()
	svc, hub, _ := seedTrustedService(t, permissions.OrchestrationAutonomous)
	now := time.Now().UTC()

	t.Run("cannot_ask_wraps_not_applied_without_card", func(t *testing.T) {
		ix := proto.Interaction{
			ID: "ix_cannot_ask", MachineID: "server", SessionID: "main-sess",
			Kind: proto.IxPermission, ToolName: "samplebook_rule_import",
			CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute),
		}
		out, err := svc.AskPreparedCard(ctx, ix, approval.Operation{}) // Apply == nil -> ErrCannotAsk
		if !errors.Is(err, cardbook.ErrCannotAsk) || !errors.Is(err, approval.ErrNotApplied) || out.CardRegistered {
			t.Fatalf("AskPreparedCard(nil Apply) = (%+v, %v), want ErrNotApplied+ErrCannotAsk with CardRegistered=false", out, err)
		}
		select {
		case card := <-hub.cards:
			t.Fatalf("unexpected card sent on ErrCannotAsk: %+v", card)
		default:
		}
	})

	t.Run("cancel_after_registration_marks_card_registered", func(t *testing.T) {
		ix := proto.Interaction{
			ID: "ix_cancel_after_reg", MachineID: "server", SessionID: "main-sess",
			Kind: proto.IxPermission, ToolName: "samplebook_rule_import",
			OutwardWrite: true, DecisionClass: proto.DecisionOutward,
			Summary: "Import rules", ToolInput: json.RawMessage(`{"rulebook":"shared-rules"}`),
			CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute),
		}
		op := approval.Operation{
			OwnerOnly: true,
			Apply:     func(context.Context, proto.Resolution) (string, error) { return "ok", nil },
		}
		callCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		type waitRes struct {
			out approval.Outcome
			err error
		}
		done := make(chan waitRes, 1)
		go func() {
			out, err := svc.AskPreparedCard(callCtx, ix, op)
			done <- waitRes{out: out, err: err}
		}()
		select {
		case card := <-hub.cards:
			if card.ID != ix.ID {
				t.Fatalf("card.ID = %q, want %q", card.ID, ix.ID)
			}
		case got := <-done:
			t.Fatalf("AskPreparedCard returned before card registration: out=%+v err=%v", got.out, got.err)
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for card registration")
		}
		cancel()
		select {
		case got := <-done:
			if !errors.Is(got.err, context.Canceled) || !got.out.CardRegistered {
				t.Fatalf("cancel after reg = (%+v, %v), want context.Canceled with CardRegistered=true", got.out, got.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for AskPreparedCard after cancel")
		}
	})
}
