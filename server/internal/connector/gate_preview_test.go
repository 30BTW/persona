package connector

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

type previewGateFake struct {
	*approvalFake
	policies []WritePolicy
}

func (f *previewGateFake) Manifest() Manifest {
	m := f.approvalFake.Manifest()
	m.WritePolicies = f.policies
	return m
}

func TestOutboundPreviewCheckClampsAllowRuleAndPreservesTurnLimit(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	prevNow := userRuleNow
	userRuleNow = func() time.Time { return now }
	t.Cleanup(func() { userRuleNow = prevNow })

	c := &approvalFake{
		id:      "github",
		actions: []string{"github_comment"},
		describeHook: func(_ context.Context, name string, _ json.RawMessage, _ string) (Action, string, *AutoConfirmGrant, error) {
			return Action{
				Name:    name,
				Preview: &proto.ApprovalMessagePreview{Channel: "github_comment", Operation: "forward", Subject: "Ref", Body: "sensitive"},
			}, "Forward comment", nil, nil
		},
	}
	r := NewRegistry(nil)
	if err := r.Add(c); err != nil {
		t.Fatal(err)
	}
	limited := UserRule{
		Rule: Rule{
			Connector: "github",
			Action:    "github_comment",
			Match:     map[string]any{"repo": "example-org/example-repo", "number": float64(12)},
			Decision:  Allow,
		},
		At:        now,
		ExpiresAt: now.Add(time.Hour),
		MaxUses:   1,
	}
	if err := r.SetUserRules([]UserRule{limited}); err != nil {
		t.Fatal(err)
	}
	args := json.RawMessage(`{"repo":"example-org/example-repo","number":12}`)

	// 1. Sensitive preview clamps Allow to card, calls Describe once, and does NOT consume the turn limit.
	flaggedCalls := 0
	flaggedCtx := WithOutboundPreviewCheck(context.Background(), func(_ context.Context, p *proto.ApprovalMessagePreview) bool {
		flaggedCalls++
		return p != nil && p.Body == "sensitive"
	})
	prep, immediate := r.PrepareCall(flaggedCtx, "github_comment", args)
	if immediate != nil || prep == nil || c.describeCalls != 1 || c.doCalls != 0 || flaggedCalls != 1 || r.UserRuleUsedCount(limited.ID()) != 0 {
		t.Fatalf("flagged preview must clamp Allow once without consuming turn: prep=%v imm=%+v desc=%d do=%d checks=%d used=%d",
			prep != nil, immediate, c.describeCalls, c.doCalls, flaggedCalls, r.UserRuleUsedCount(limited.ID()))
	}
	prep.Discard()

	// 2. Preview attachment clamps Allow to card even when the host callback would return false.
	c.describeCalls, flaggedCalls = 0, 0
	c.describeHook = func(_ context.Context, name string, _ json.RawMessage, _ string) (Action, string, *AutoConfirmGrant, error) {
		return Action{
			Name:    name,
			Preview: &proto.ApprovalMessagePreview{Channel: "github_comment", Operation: "send", Body: "clean", Attachments: []string{"doc.pdf"}},
		}, "Send file", nil, nil
	}
	cleanCtx := WithOutboundPreviewCheck(context.Background(), func(_ context.Context, _ *proto.ApprovalMessagePreview) bool {
		flaggedCalls++
		return false
	})
	prep, immediate = r.PrepareCall(cleanCtx, "github_comment", args)
	if immediate != nil || prep == nil || c.describeCalls != 1 || c.doCalls != 0 || flaggedCalls != 0 || r.UserRuleUsedCount(limited.ID()) != 0 {
		t.Fatalf("preview attachment must clamp Allow without executing: prep=%v imm=%+v desc=%d do=%d checks=%d used=%d",
			prep != nil, immediate, c.describeCalls, c.doCalls, flaggedCalls, r.UserRuleUsedCount(limited.ID()))
	}
	prep.Discard()

	// 3. Clean preview without attachments lets Allow run immediately and consumes the turn limit.
	c.describeCalls, flaggedCalls = 0, 0
	c.describeHook = func(_ context.Context, name string, _ json.RawMessage, _ string) (Action, string, *AutoConfirmGrant, error) {
		return Action{
			Name:    name,
			Preview: &proto.ApprovalMessagePreview{Channel: "github_comment", Operation: "forward", Body: "ordinary update"},
		}, "Forward update", nil, nil
	}
	prep, immediate = r.PrepareCall(cleanCtx, "github_comment", args)
	if prep != nil || immediate == nil || immediate.IsError || c.describeCalls != 1 || c.doCalls != 1 || flaggedCalls != 1 || r.UserRuleUsedCount(limited.ID()) != 1 {
		t.Fatalf("clean preview must allow immediate execution: prep=%v imm=%+v desc=%d do=%d checks=%d used=%d",
			prep != nil, immediate, c.describeCalls, c.doCalls, flaggedCalls, r.UserRuleUsedCount(limited.ID()))
	}
}

func TestOutboundPreviewCheckClampsBatchAndAutoConfirm(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	pinAutoConfirmClock(t, now)
	pinBatchClock(t, now)

	t.Run("auto_confirm", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			preview    *proto.ApprovalMessagePreview
			blockText  bool
			wantCard   bool
			wantChecks int
		}{
			{"sensitive_preview_clamps", &proto.ApprovalMessagePreview{Body: "secret"}, true, true, 1},
			{"attachment_preview_clamps", &proto.ApprovalMessagePreview{Body: "clean", Attachments: []string{"a.pdf"}}, false, true, 0},
			{"clean_preview_passes", &proto.ApprovalMessagePreview{Body: "clean"}, false, false, 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c := &approvalFake{
					id:       "example",
					actions:  []string{"example_send"},
					ident:    ExtensionIdentity{Extension: "example-ext", Version: "1.0.0", Source: "installed"},
					hasIdent: true,
					describeHook: func(_ context.Context, name string, _ json.RawMessage, protoName string) (Action, string, *AutoConfirmGrant, error) {
						var grant *AutoConfirmGrant
						if protoName == ApprovalProtocolGuardedAutoConfirmV1 {
							grant = &AutoConfirmGrant{Token: "tok", ExpiresAt: now.Add(time.Minute)}
						}
						return Action{Name: name, Preview: tc.preview}, "Send", grant, nil
					},
				}
				r := NewRegistry(nil)
				r.SetAutoConfirmPolicies([]AutoConfirmPolicy{{
					Name: "small", Extension: "example-ext", Connector: "example", Actions: []string{"example_send"}, MaxTTLSeconds: 90,
				}})
				if err := r.Add(c); err != nil {
					t.Fatal(err)
				}
				checks := 0
				ctx := WithOutboundPreviewCheck(WithOwnerCaller(context.Background()), func(_ context.Context, _ *proto.ApprovalMessagePreview) bool {
					checks++
					return tc.blockText
				})
				prep, immediate := r.PrepareCall(ctx, "example_send", json.RawMessage(`{"message_id":"m1"}`))
				if (prep != nil) != tc.wantCard || (immediate == nil) != tc.wantCard || c.describeCalls != 1 || checks != tc.wantChecks {
					t.Fatalf("prep=%v imm=%+v desc=%d checks=%d (want card=%v checks=%d)", prep != nil, immediate, c.describeCalls, checks, tc.wantCard, tc.wantChecks)
				}
				if prep != nil {
					if c.doCalls != 0 {
						t.Fatalf("auto-confirm executed before approval: doCalls=%d", c.doCalls)
					}
					prep.Discard()
				} else if c.doCalls != 1 {
					t.Fatalf("clean auto-confirm did not execute: doCalls=%d", c.doCalls)
				}
			})
		}
	})

	t.Run("batch", func(t *testing.T) {
		var nextPreview *proto.ApprovalMessagePreview
		c := &previewGateFake{
			approvalFake: &approvalFake{
				id:       "example",
				actions:  []string{exNote},
				ident:    ExtensionIdentity{Extension: "example-ext", Version: "1.0.0", Source: "installed"},
				hasIdent: true,
				describeHook: func(_ context.Context, name string, _ json.RawMessage, _ string) (Action, string, *AutoConfirmGrant, error) {
					return Action{Name: name, Preview: nextPreview}, "Add note", nil, nil
				},
			},
			policies: []WritePolicy{{Action: exNote, Reversible: true, ResourceArg: "list"}},
		}
		r := NewRegistry(nil)
		if err := r.Add(c); err != nil {
			t.Fatal(err)
		}
		baseCtx := WithOwnerCaller(WithCallContext(context.Background(), CallContext{ConversationID: "conv-1"}))
		nextPreview = &proto.ApprovalMessagePreview{Body: "clean 1"}
		ctx := WithOutboundPreviewCheck(baseCtx, func(_ context.Context, p *proto.ApprovalMessagePreview) bool {
			return p != nil && p.Body == "secret"
		})
		prep, imm := r.PrepareCall(ctx, exNote, json.RawMessage(`{"list":"a"}`))
		if prep == nil || imm != nil || c.describeCalls != 1 {
			t.Fatalf("first batch write should open card once: prep=%v imm=%+v desc=%d", prep != nil, imm, c.describeCalls)
		}
		if res, err := prep.Apply(ctx, "ix_batch_1"); err != nil || res.IsError {
			t.Fatalf("first batch apply failed: res=%+v err=%v", res, err)
		}
		c.describeCalls = 0
		nextPreview = &proto.ApprovalMessagePreview{Body: "clean 2"}
		prep, imm = r.PrepareCall(ctx, exNote, json.RawMessage(`{"list":"a"}`))
		if prep != nil || imm == nil || imm.IsError || c.describeCalls != 1 || c.doCalls != 2 {
			t.Fatalf("clean second write should join batch: prep=%v imm=%+v desc=%d do=%d", prep != nil, imm, c.describeCalls, c.doCalls)
		}
		for _, bad := range []*proto.ApprovalMessagePreview{
			{Body: "secret"},
			{Body: "clean 3", Attachments: []string{"file.pdf"}},
		} {
			c.describeCalls = 0
			nextPreview = bad
			prep, imm = r.PrepareCall(ctx, exNote, json.RawMessage(`{"list":"a"}`))
			if prep == nil || imm != nil || c.describeCalls != 1 || c.doCalls != 2 {
				t.Fatalf("preview %+v must not join batch: prep=%v imm=%+v desc=%d do=%d", bad, prep != nil, imm, c.describeCalls, c.doCalls)
			}
			prep.Discard()
		}
	})
}

func TestOutboundPreviewGateDecisionSpaceProperty(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	prevUserNow := userRuleNow
	userRuleNow = func() time.Time { return now }
	t.Cleanup(func() { userRuleNow = prevUserNow })
	pinAutoConfirmClock(t, now)
	pinBatchClock(t, now)

	const (
		ruleNone = iota
		ruleAllow
		ruleLimitedAllow
		ruleConfirm
		ruleDeny
	)
	const (
		checkNone = iota
		checkClear
		checkFlagged
	)
	const (
		previewNil = iota
		previewTextOnly
		previewWithAttachment
	)
	const (
		acNone = iota
		acValidGrant
		acInvalidGrant
	)

	rapid.Check(t, func(rt *rapid.T) {
		useBatchAction := rapid.Bool().Draw(rt, "useBatchAction")
		ruleKind := rapid.IntRange(ruleNone, ruleDeny).Draw(rt, "ruleKind")
		if useBatchAction && ruleKind == ruleLimitedAllow {
			// Batchable write-policy actions cannot also be github_comment per-chat limited rules.
			ruleKind = ruleAllow
		}
		confirmsEach := rapid.Bool().Draw(rt, "confirmsEach")
		rawPrivacy := rapid.IntRange(checkNone, checkFlagged).Draw(rt, "rawPrivacy")
		previewCheck := rapid.IntRange(checkNone, checkFlagged).Draw(rt, "previewCheck")
		previewKind := rapid.IntRange(previewNil, previewWithAttachment).Draw(rt, "previewKind")
		liveBatch := useBatchAction && rapid.Bool().Draw(rt, "liveBatch")
		autoConfirm := rapid.IntRange(acNone, acInvalidGrant).Draw(rt, "autoConfirm")

		connID, action, args := "github", "github_comment", json.RawMessage(`{"repo":"example-org/example-repo","number":12}`)
		if useBatchAction {
			connID, action, args = "example", exNote, json.RawMessage(`{"list":"a"}`)
		}

		var targetPreview *proto.ApprovalMessagePreview
		switch previewKind {
		case previewTextOnly:
			targetPreview = &proto.ApprovalMessagePreview{Channel: action, Operation: "forward", Subject: "Ref", Body: "body-text"}
		case previewWithAttachment:
			targetPreview = &proto.ApprovalMessagePreview{Channel: action, Operation: "send", Body: "body-text", Attachments: []string{"report.pdf"}}
		}

		// When pre-seeding a live batch, use a clean first write before switching to the generated preview/grant.
		seeding := false
		baseFake := &approvalFake{
			id:       connID,
			actions:  []string{action},
			ident:    ExtensionIdentity{Extension: "example-ext", Version: "1.0.0", Source: "installed"},
			hasIdent: true,
			describeHook: func(_ context.Context, name string, _ json.RawMessage, protoName string) (Action, string, *AutoConfirmGrant, error) {
				if seeding {
					return Action{Name: name, Preview: &proto.ApprovalMessagePreview{Body: "seed"}}, "Seed batch", nil, nil
				}
				var grant *AutoConfirmGrant
				if autoConfirm == acValidGrant && protoName == ApprovalProtocolGuardedAutoConfirmV1 {
					grant = &AutoConfirmGrant{Token: "tok", ExpiresAt: now.Add(time.Minute)}
				} else if autoConfirm == acInvalidGrant && protoName == ApprovalProtocolGuardedAutoConfirmV1 {
					grant = &AutoConfirmGrant{Token: "tok", ExpiresAt: now.Add(-time.Second)}
				}
				return Action{Name: name, Preview: targetPreview}, "Execute " + name, grant, nil
			},
		}

		var conn Connector = baseFake
		if useBatchAction {
			conn = &previewGateFake{
				approvalFake: baseFake,
				policies:     []WritePolicy{{Action: exNote, Reversible: true, ResourceArg: "list"}},
			}
		}

		var handRules []Rule
		switch ruleKind {
		case ruleAllow:
			handRules = []Rule{{Connector: connID, Action: action, Decision: Allow}}
		case ruleConfirm:
			handRules = []Rule{{Connector: connID, Action: action, Decision: Confirm}}
		case ruleDeny:
			handRules = []Rule{{Connector: connID, Action: action, Decision: Deny}}
		}

		r := NewRegistry(nil)
		if err := r.Add(conn); err != nil {
			rt.Fatal(err)
		}

		ownerCtx := WithOwnerCaller(WithCallContext(context.Background(), CallContext{ConversationID: "conv-1"}))
		if liveBatch {
			seeding = true
			seedPrep, seedImm := r.PrepareCall(ownerCtx, action, args)
			if seedPrep == nil || seedImm != nil {
				rt.Fatalf("seed batch failed: prep=%v imm=%+v", seedPrep != nil, seedImm)
			}
			if res, err := seedPrep.Apply(ownerCtx, "ix_seed"); err != nil || res.IsError {
				rt.Fatalf("seed batch apply failed: res=%+v err=%v", res, err)
			}
			seeding = false
			baseFake.describeCalls = 0
			baseFake.doCalls = 0
		}

		r.mu.Lock()
		r.rules = handRules
		r.mu.Unlock()
		var limitedID string
		if ruleKind == ruleLimitedAllow {
			limited := UserRule{
				Rule: Rule{
					Connector: "github",
					Action:    "github_comment",
					Match:     map[string]any{"repo": "example-org/example-repo", "number": float64(12)},
					Decision:  Allow,
				},
				At:        now,
				ExpiresAt: now.Add(time.Hour),
				MaxUses:   1,
			}
			if err := r.SetUserRules([]UserRule{limited}); err != nil {
				rt.Fatal(err)
			}
			limitedID = limited.ID()
		}
		if autoConfirm != acNone {
			r.SetAutoConfirmPolicies([]AutoConfirmPolicy{{
				Name: "small", Extension: "example-ext", Connector: connID, Actions: []string{action}, MaxTTLSeconds: 90,
			}})
		}

		// Model host-side single-screening memoization by text:
		// - sameText=true exercises reuse when args text and preview text match (<= 1 underlying RPC);
		// - sameText=false exercises preview-only/expanded text that differs from raw args text.
		sameText := rapid.Bool().Draw(rt, "sameText")
		rawText, previewText := "raw-text", "preview-text"
		if sameText {
			previewText = rawText
		}
		screened := map[string]bool{}
		underlyingRPCs := 0
		screenOnce := func(text string, flag bool) bool {
			if prev, ok := screened[text]; ok {
				return prev
			}
			screened[text] = flag
			underlyingRPCs++
			return flag
		}

		ctx := ownerCtx
		if confirmsEach {
			ctx = ConfirmEach(ctx)
		}
		if rawPrivacy != checkNone {
			flag := rawPrivacy == checkFlagged
			ctx = WithOutboundPrivacy(ctx, func(context.Context) bool {
				return screenOnce(rawText, flag)
			})
		}
		previewCheckCalls := 0
		if previewCheck != checkNone {
			flag := previewCheck == checkFlagged
			ctx = WithOutboundPreviewCheck(ctx, func(_ context.Context, _ *proto.ApprovalMessagePreview) bool {
				previewCheckCalls++
				return screenOnce(previewText, flag)
			})
		}

		prep, imm := r.PrepareCall(ctx, action, args)
		if prep != nil {
			defer prep.Discard()
		}

		used := 0
		if limitedID != "" {
			used = r.UserRuleUsedCount(limitedID)
		}

		// Invariant 0: Deny always wins before Describe, screening, or execution.
		if ruleKind == ruleDeny {
			if prep != nil || imm == nil || !imm.IsError || imm.ErrorKind != proto.ToolErrorDeclined ||
				baseFake.doCalls != 0 || baseFake.describeCalls != 0 || used != 0 || underlyingRPCs != 0 {
				rt.Fatalf("deny violated: prep=%v imm=%+v do=%d desc=%d used=%d rpcs=%d",
					prep != nil, imm, baseFake.doCalls, baseFake.describeCalls, used, underlyingRPCs)
			}
			return
		}

		// Invariant 1: Memoized privacy screening never runs more than once per distinct text.
		if (sameText || rawPrivacy == checkNone || previewCheck == checkNone) && underlyingRPCs > 1 {
			rt.Fatalf("duplicate screening for identical text: underlyingRPCs=%d", underlyingRPCs)
		}

		hasAttachment := previewKind == previewWithAttachment
		rawFlagged := rawPrivacy == checkFlagged
		previewFlagged := previewCheck == checkFlagged
		if sameText && rawPrivacy == checkClear {
			// Identical memoized text reuses the earlier clear result from rawPrivacy.
			previewFlagged = false
		}

		// Compute independent expected decision from gate invariants.
		wantImmediate := false
		switch ruleKind {
		case ruleAllow, ruleLimitedAllow:
			blockedByPreview := previewCheck != checkNone && (hasAttachment || previewFlagged)
			wantImmediate = !confirmsEach && !rawFlagged && !blockedByPreview
		case ruleConfirm:
			wantImmediate = false
		case ruleNone:
			batchBlocked := confirmsEach || rawFlagged || (previewCheck != checkNone && (hasAttachment || previewFlagged))
			if liveBatch && !batchBlocked {
				wantImmediate = true
			} else if !confirmsEach && autoConfirm == acValidGrant && !hasAttachment && !rawFlagged && !previewFlagged {
				// AutoConfirm always sees act.Preview from DescribeWithApproval, so attachments always clamp it.
				wantImmediate = true
			}
		}

		// Invariant 2: Any active clamp boundary (confirmsEach, flagged privacy, preview attachment under previewCheck or AutoConfirm)
		// must return a confirmation card, never execute immediately, and never consume a turn-limited Allow rule.
		if !wantImmediate {
			if prep == nil || imm != nil || baseFake.doCalls != 0 || used != 0 {
				rt.Fatalf("expected card without execution: prep=%v imm=%+v do=%d used=%d (rule=%d each=%v raw=%d prev=%d att=%v batch=%v ac=%d)",
					prep != nil, imm, baseFake.doCalls, used, ruleKind, confirmsEach, rawPrivacy, previewCheck, hasAttachment, liveBatch, autoConfirm)
			}
			// Single-policy fallback must never call Describe more than once.
			if !(useBatchAction && !liveBatch && autoConfirm != acNone && previewCheck != checkNone && !confirmsEach && !rawFlagged && !hasAttachment && !previewFlagged) {
				if baseFake.describeCalls != 1 {
					rt.Fatalf("single-policy card fallback called Describe %d times (want 1)", baseFake.describeCalls)
				}
			}
			// Preview attachment short-circuits previewCheck callback when previewCheck is active on Allow/Batch/AutoConfirm.
			if hasAttachment && previewCheck != checkNone && !confirmsEach && !rawFlagged &&
				(ruleKind == ruleAllow || ruleKind == ruleLimitedAllow || (ruleKind == ruleNone && (liveBatch || autoConfirm == acValidGrant))) &&
				previewCheckCalls != 0 {
				rt.Fatalf("preview attachment did not short-circuit previewCheck: calls=%d", previewCheckCalls)
			}
			return
		}

		// Invariant 3: Unblocked Allow / liveBatch / AutoConfirm executes immediately without a card and consumes limited Allow once.
		if prep != nil || imm == nil || imm.IsError || baseFake.doCalls != 1 {
			rt.Fatalf("expected immediate execution: prep=%v imm=%+v do=%d (rule=%d each=%v raw=%d prev=%d att=%v batch=%v ac=%d)",
				prep != nil, imm, baseFake.doCalls, ruleKind, confirmsEach, rawPrivacy, previewCheck, hasAttachment, liveBatch, autoConfirm)
		}
		wantUsed := 0
		if ruleKind == ruleLimitedAllow {
			wantUsed = 1
		}
		if used != wantUsed {
			rt.Fatalf("limited Allow usage = %d, want %d", used, wantUsed)
		}
		if previewCheck != checkNone && baseFake.describeCalls == 0 {
			rt.Fatalf("immediate execution with previewCheck skipped Describe")
		}
	})
}
