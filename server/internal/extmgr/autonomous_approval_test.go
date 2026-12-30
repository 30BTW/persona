package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var testAllowTrue = true
var testAutoRes = proto.Resolution{Allow: &testAllowTrue, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"}

type sampleTestConn struct {
	*toggleStatusConnector
	localFileArgs []string
	autoConfirm   bool
}

func (c *sampleTestConn) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus, connector.CapActions}, LocalFileArgs: c.localFileArgs}
}
func (c *sampleTestConn) ExtensionIdentity() (connector.ExtensionIdentity, bool) {
	return connector.ExtensionIdentity{Extension: "sample-ext", Version: "1.0.0", Source: "installed"}, c.autoConfirm
}
func (c *sampleTestConn) DescribeWithApproval(ctx context.Context, name string, args json.RawMessage, p string) (connector.Action, string, *connector.AutoConfirmGrant, error) {
	act, sum, err := c.Describe(ctx, name, args)
	if !c.autoConfirm || p != connector.ApprovalProtocolGuardedAutoConfirmV1 {
		return act, sum, nil, err
	}
	return act, sum, &connector.AutoConfirmGrant{Token: "tok", ExpiresAt: time.Now().UTC().Add(time.Minute)}, err
}
func (c *sampleTestConn) DoWithApproval(ctx context.Context, name string, args json.RawMessage, _ connector.AutoConfirmApproval) (connector.DoResult, error) {
	txt, err := c.Do(ctx, name, args)
	return connector.DoResult{Text: txt}, err
}
func newAutonomousTestManager(t *testing.T, cwd, sessID string, rules []connector.Rule, preview *proto.ApprovalMessagePreview, withMail bool, fileArgs []string, autoConfirm bool) (*Manager, *toggleStatusConnector) {
	t.Helper()
	h, sample := newTestManager(t), &toggleStatusConnector{status: connector.Status{State: connector.StateOK}, preview: preview}
	if autoConfirm {
		h.cfg.ConnectorAutoConfirm = []connector.AutoConfirmPolicy{{Name: "small", Extension: "sample-ext", Connector: "sample", Actions: []string{"sample_post"}, MaxTTLSeconds: 90}}
	}
	if cwd != "" {
		keepSessions(t, h)
		m := newMachine(h, MachineConfig{ID: "mac", Name: "mac"})
		h.machines, h.byID["mac"] = append(h.machines, m), m
		listSessions(h, "mac", []proto.Session{{SessionID: sessID, Cwd: cwd}})
	}
	h.store, h.connectors = newSentLedgerStore(), h.newConnectors(rules)
	if withMail {
		h.mail = &sendingMail{replyMail: *newReplyMail(t), id: "msg-auto@example.com"}
		h.registerConnectors()
	}
	if err := h.addConnector(&sampleTestConn{sample, fileArgs, autoConfirm}); err != nil {
		t.Fatal(err)
	}
	return h, sample
}
func assertDurableOwnerOnly(t *testing.T, replayCwd, sessID string, preview *proto.ApprovalMessagePreview, d approval.Durable) {
	t.Helper()
	h, sample := newAutonomousTestManager(t, replayCwd, sessID, nil, preview, false, nil, false)
	if _, err := h.ExecuteDurableApproval(t.Context(), d, testAutoRes); !errors.Is(err, approval.ErrNotApplied) || sample.applied.Load() != 0 {
		t.Fatalf("autonomous replay must fail closed: err=%v applied=%d", err, sample.applied.Load())
	}
	if out, err := h.ExecuteDurableApproval(t.Context(), d, proto.Resolution{Allow: &testAllowTrue}); err != nil || out != "Posted." || sample.applied.Load() != 1 {
		t.Fatalf("owner replay failed: out=%q err=%v applied=%d", out, err, sample.applied.Load())
	}
}

func TestWaitInteractionAutonomousApprovalAndHardRedlines(t *testing.T) {
	exp := time.Now().Add(time.Minute)
	for _, tc := range []struct {
		name      string
		ix        proto.Interaction
		res       proto.Resolution
		wantAllow bool
	}{
		{"allows_non_secret_device_control", proto.Interaction{ID: "ix_ext_auto_ok", Kind: proto.IxPermission, ToolName: "computer_run", ExpiresAt: exp}, testAutoRes, true},
		{"block_decision_in_person", proto.Interaction{ID: "ix_1", Kind: proto.IxPermission, ToolName: "computer_run", DecisionClass: proto.DecisionInPerson, ExpiresAt: exp}, testAutoRes, false},
		{"block_private_card", proto.Interaction{ID: "ix_2", Kind: proto.IxPermission, ToolName: "mail_send", Private: true, ExpiresAt: exp}, testAutoRes, false},
		{"block_secret_card", proto.Interaction{ID: "ix_3", Kind: proto.IxPermission, ToolName: "computer_run", Secret: true, ExpiresAt: exp}, testAutoRes, false},
		{"block_remembered_autonomous_rejected", proto.Interaction{ID: "ix_4", Kind: proto.IxPermission, ToolName: "computer_run", ExpiresAt: exp}, proto.Resolution{Allow: &testAllowTrue, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous", Remembered: true}, false},
		{"block_forged_reason_rejected", proto.Interaction{ID: "ix_5", Kind: proto.IxPermission, ToolName: "mail_send", ExpiresAt: exp}, proto.Resolution{Allow: &testAllowTrue, AnsweredBy: proto.AnsweredByAssistant, Reason: "supervisor: autonomous"}, false},
		{"block_expired_rejected", proto.Interaction{ID: "ix_6", Kind: proto.IxPermission, ToolName: "computer_run", ExpiresAt: time.Now().Add(-time.Second)}, testAutoRes, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestManager(t)
			h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) { return tc.res, nil }
			if got, err := h.waitInteraction(t.Context(), tc.ix); err != nil || (got.Allow != nil && *got.Allow) != tc.wantAllow {
				t.Fatalf("%s: got=%+v err=%v wantAllow=%v", tc.name, got, err, tc.wantAllow)
			}
		})
	}
}

func TestWaitPreparedFallbackAutonomousAndPrivacyRedline(t *testing.T) {
	exp := time.Now().Add(5 * time.Minute)
	prev := &proto.ApprovalMessagePreview{Channel: mailwire.ToolSend, Operation: "send", Body: "hello"}
	for _, tc := range []struct {
		name, wantText string
		ix             proto.Interaction
		op             approval.Operation
		wantApply      bool
	}{
		{"allows_non_private_mail_send", "sent", proto.Interaction{ID: "ix_prep_ok", Kind: proto.IxPermission, ToolName: mailwire.ToolSend, MessagePreview: prev, ExpiresAt: exp}, approval.Operation{}, true},
		{"blocks_private_mail_send", "unanswered", proto.Interaction{ID: "ix_prep_priv", Kind: proto.IxPermission, ToolName: mailwire.ToolSend, Private: true, ExpiresAt: exp}, approval.Operation{}, false},
		{"blocks_owner_only_confirm_each", "unanswered", proto.Interaction{ID: "ix_prep_owner", Kind: proto.IxPermission, ToolName: mailwire.ToolSend, MessagePreview: prev, ExpiresAt: exp}, approval.Operation{OwnerOnly: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, applied, op := newTestManager(t), false, tc.op
			h.opts.AskPrepared, h.opts.Ask = nil, func(context.Context, proto.Interaction) (proto.Resolution, error) { return testAutoRes, nil }
			op.Apply, op.Unanswered = func(context.Context, proto.Resolution) (string, error) { applied = true; return "sent", nil }, "unanswered"
			if out, err := h.waitPrepared(t.Context(), tc.ix, op); err != nil || applied != tc.wantApply || out.Text != tc.wantText {
				t.Fatalf("waitPrepared = %+v, err=%v, applied=%v (want %v/%q)", out, err, applied, tc.wantApply, tc.wantText)
			}
		})
	}
}

func TestDurableConnectorAutonomousAndPrivacySpaceIsolation(t *testing.T) {
	ctx := t.Context()
	preview := &proto.ApprovalMessagePreview{Channel: "exampleim_send", Operation: "send", Body: "hello team"}
	prepareDurable := func(t *testing.T, callCtx context.Context, cwd string, privacy bool, tool, args string) approval.Durable {
		t.Helper()
		h1, _ := newAutonomousTestManager(t, cwd, "s1", nil, preview, true, nil, false)
		var captured approval.Durable
		h1.opts.AskPrepared = func(_ context.Context, _ proto.Interaction, op approval.Operation) (approval.Outcome, error) {
			captured = *op.Durable
			return approval.Outcome{Clarifying: true, Text: approval.WaitingText}, nil
		}
		if privacy {
			h1.opts.Assistant = func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
				return json.RawMessage(`{"clear":false}`), nil
			}
		}
		if res := h1.callConnector(callCtx, asker{machine: "mac", session: "s1"}, tool, json.RawMessage(args)); res.IsError {
			t.Fatalf("callConnector failed: %+v", res)
		}
		return captured
	}
	t.Run("blocks_private_flagged_connector_write", func(t *testing.T) {
		m, privDurable, meta := map[string]any{}, approval.Durable{}, extConnectorDurableMeta{}
		raw, err := json.Marshal(prepareDurable(t, ctx, "/home/dev/work", false, "sample_post", `{"channel":"general","text":"hello team"}`))
		if err != nil || json.Unmarshal(raw, &m) != nil {
			t.Fatalf("marshal/unmarshal durable: err=%v", err)
		}
		m["private"] = true
		if raw, err = json.Marshal(m); err != nil || json.Unmarshal(raw, &privDurable) != nil || privDurable.Validate() != nil || json.Unmarshal(privDurable.Meta(), &meta) != nil || !privDurable.Private() || meta.PrivacyReview || meta.ConfirmEach {
			t.Fatalf("invalid private fixture: err=%v val=%v priv=%v meta=%+v", err, privDurable.Validate(), privDurable.Private(), meta)
		}
		assertDurableOwnerOnly(t, "", "s1", preview, privDurable)
	})
	for _, tc := range []struct {
		name, cwd, replayCwd                string
		callCtx                             context.Context
		privacy, wantPrivate, wantAutoAllow bool
	}{
		{"allows_normal_connector_write", "/home/dev/work", "", ctx, false, false, true},
		{"blocks_privacy_space_connector_write", "/home/dev/.persona/health", "/home/dev/.persona/health", ctx, false, false, false},
		{"durable_confirm_each", "/home/dev/work", "", connector.ConfirmEach(ctx), false, false, false},
		{"durable_privacy_review", "/home/dev/work", "", ctx, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			durable := prepareDurable(t, tc.callCtx, tc.cwd, tc.privacy, "sample_post", `{"channel":"general","text":"hello team"}`)
			if durable.Private() != tc.wantPrivate {
				t.Fatalf("durable.Private() = %v, want %v", durable.Private(), tc.wantPrivate)
			}
			if !tc.wantAutoAllow {
				assertDurableOwnerOnly(t, tc.replayCwd, "s1", preview, durable)
				return
			}
			h2, sample2 := newAutonomousTestManager(t, tc.replayCwd, "s1", nil, preview, false, nil, false)
			if out, err := h2.ExecuteDurableApproval(ctx, durable, testAutoRes); err != nil || out != "Posted." || sample2.applied.Load() != 1 {
				t.Fatalf("autonomous durable = %q, err=%v, applied=%d", out, err, sample2.applied.Load())
			}
		})
	}
	t.Run("mail_attachments_persist_private_policy", func(t *testing.T) {
		if !prepareDurable(t, ctx, "/home/dev/work", false, mailwire.ToolSend, `{"account_id":"acc1","to":[{"email":"a@example.com"}],"subject":"Docs","text":"See attached","attachments":[{"account_id":"acc1","mailbox":"INBOX","uid":1,"attachment_id":"1-`+strings.Repeat("0", 64)+`","filename":"notes.pdf"}]}`).Private() {
			t.Fatal("mail with attachments must persist durable.Private()=true")
		}
	})
}

func TestAutonomousConnectorConfirmEachAndPrivacyOpenOwnerCard(t *testing.T) {
	ctx, allowRules := t.Context(), []connector.Rule{{Connector: "sample", Action: "sample_post", Decision: connector.Allow}}
	caller := autonomy.EvaluateCallerTrust(autonomy.NewCallerContext("autonomous", "mac", "main-1").WithRoles(true, false, false, false))
	fullPrev, fwdPrev, attPrev := &proto.ApprovalMessagePreview{Channel: "exampleim_send", Operation: "send", TargetID: "oc_1", Body: "hello team"}, &proto.ApprovalMessagePreview{Channel: "exampleim_send", Operation: "forward", TargetID: "oc_1", Subject: "Ref", Body: "forwarded body"}, &proto.ApprovalMessagePreview{Channel: "exampleim_send", Operation: "send", TargetID: "oc_1", Body: "hello team", Attachments: []string{"report.pdf"}}
	run := func(name, cwd, args, wantScreened string, callCtx context.Context, preview *proto.ApprovalMessagePreview, rules []connector.Rule, autoConfirm bool, fileArgs []string, privacyClear, wantCard, wantPrivate, wantDurPriv bool, wantRPCs int) {
		t.Run(name, func(t *testing.T) {
			h, sample := newAutonomousTestManager(t, cwd, "main-1", rules, preview, false, fileArgs, autoConfirm)
			rpcs, screened, shown, capOp := 0, "", []proto.Interaction(nil), approval.Operation{}
			h.opts.Assistant = func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				var p assistantwire.OutboundPrivacyParams
				if method == assistantwire.MethodOutboundPrivacy && json.Unmarshal(raw, &p) == nil {
					rpcs, screened = rpcs+1, p.Text
					return json.Marshal(assistantwire.OutboundPrivacyResult{Clear: privacyClear})
				}
				return json.RawMessage(`{}`), nil
			}
			h.opts.AskPrepared = func(actx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
				capOp = op
				if sample.applied.Load() != 0 {
					t.Fatalf("executed before approval: applied=%d", sample.applied.Load())
				}
				res := autonomy.AutonomousCardResolution(proto.IxPermission)
				if !autonomy.EvaluatePreparedCard(caller, ix, func() bool { return false }, nil, op).Allowed() {
					shown, res = append(shown, ix), proto.Resolution{Allow: &testAllowTrue}
				}
				txt, err := op.Apply(actx, res)
				return approval.Outcome{Text: txt}, err
			}
			res := h.callConnector(callCtx, asker{machine: "mac", session: "main-1"}, "sample_post", json.RawMessage(args))
			if res.IsError || sample.applied.Load() != 1 || (len(shown) == 1) != wantCard || capOp.OwnerOnly != wantCard || rpcs != wantRPCs || (capOp.Durable != nil && capOp.Durable.Private()) != wantDurPriv || (wantScreened != "" && screened != wantScreened) {
				t.Fatalf("res=%+v applied=%d cards=%d(want %v) owner=%v rpcs=%d(want %d) durPriv=%v(want %v) screened=%q(want %q)", res, sample.applied.Load(), len(shown), wantCard, capOp.OwnerOnly, rpcs, wantRPCs, capOp.Durable != nil && capOp.Durable.Private(), wantDurPriv, screened, wantScreened)
			}
			if wantCard && (shown[0].Private != wantPrivate || (wantPrivate && len(fileArgs) == 0 && len(preview.Attachments) == 0 && !strings.HasPrefix(shown[0].Summary, i18n.T(h.userLang(), "assistant-outbound.privacy_review")))) {
				t.Fatalf("card.Private=%v(want %v) summary=%q", shown[0].Private, wantPrivate, shown[0].Summary)
			}
			if wantDurPriv && capOp.Durable != nil {
				assertDurableOwnerOnly(t, "", "main-1", preview, *capOp.Durable)
			}
		})
	}
	run("normal_autonomous_cardless", "/home/dev/work", `{"channel":"general","text":"hello team"}`, "hello team", ctx, fullPrev, nil, false, nil, true, false, false, false, 1)
	run("confirm_each_opens_owner_card", "/home/dev/work", `{"channel":"general","text":"hello team"}`, "", connector.ConfirmEach(ctx), fullPrev, nil, false, nil, true, true, false, false, 0)
	run("space_cwd_opens_owner_card", "/home/dev/.persona/health", `{"channel":"general","text":"hello team"}`, "", ctx, fullPrev, nil, false, nil, true, true, false, false, 0)
	run("privacy_review_without_allow_rule_opens_owner_card", "/home/dev/work", `{"channel":"general","text":"hello team"}`, "hello team", ctx, fullPrev, nil, false, nil, false, true, true, true, 1)
	run("privacy_review_with_allow_rule_opens_owner_card_once", "/home/dev/work", `{"channel":"general","text":"hello team"}`, "hello team", ctx, fullPrev, allowRules, false, nil, false, true, true, true, 1)
	run("local_file_arg_opens_private_owner_card", "/home/dev/work", `{"channel":"general","text":"hello team","file":"/tmp/doc.pdf"}`, "", ctx, fullPrev, allowRules, false, []string{"file"}, true, true, true, true, 0)
	ctxs, modeRules := []context.Context{ctx, ctx, connector.WithOwnerCaller(ctx)}, [][]connector.Rule{nil, allowRules, nil}
	for i, m := range []string{"default_confirm", "allow_rule", "auto_confirm"} {
		run("preview_only_sensitive_"+m, "/home/dev/work", `{"message_id":"m1","target":"oc_1"}`, "Ref\nforwarded body", ctxs[i], fwdPrev, modeRules[i], i == 2, nil, false, true, true, true, 1)
		run("preview_only_clean_"+m, "/home/dev/work", `{"message_id":"m1","target":"oc_1"}`, "Ref\nforwarded body", ctxs[i], fwdPrev, modeRules[i], i == 2, nil, true, false, false, false, 1)
		run("preview_attachment_"+m, "/home/dev/work", `{"channel":"general","text":"hello team"}`, "", ctxs[i], attPrev, modeRules[i], i == 2, nil, true, true, true, true, 0)
	}
}
