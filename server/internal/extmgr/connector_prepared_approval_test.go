package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type toggleStatusConnector struct {
	mu      sync.Mutex
	status  connector.Status
	preview *proto.ApprovalMessagePreview
	doErr   error
	applied atomic.Int32
}

func (*toggleStatusConnector) ID() string   { return "sample" }
func (*toggleStatusConnector) Name() string { return "Sample" }
func (*toggleStatusConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus, connector.CapActions}}
}
func (c *toggleStatusConnector) Status(context.Context) connector.Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}
func (c *toggleStatusConnector) setStatus(st connector.Status) {
	c.mu.Lock()
	c.status = st
	c.mu.Unlock()
}
func (*toggleStatusConnector) Actions() []proto.Tool { return []proto.Tool{{Name: "sample_post"}} }
func (c *toggleStatusConnector) Describe(context.Context, string, json.RawMessage) (connector.Action, string, error) {
	return connector.Action{Name: "sample_post", Visible: "channel members", Preview: c.preview}, "Post sample update", nil
}
func (c *toggleStatusConnector) Do(context.Context, string, json.RawMessage) (string, error) {
	c.applied.Add(1)
	return "Posted.", c.doErr
}

func mustAddConnector(t *testing.T, h *Manager, c connector.Connector) {
	t.Helper()
	if err := h.addConnector(c); err != nil {
		t.Fatal(err)
	}
}

func capturePreparedDetach(h *Manager) (*int, *proto.Interaction, *approval.Operation) {
	calls, ix, op := 0, proto.Interaction{}, approval.Operation{}
	h.opts.AskPrepared = func(_ context.Context, got proto.Interaction, gotOp approval.Operation) (approval.Outcome, error) {
		calls, ix, op = calls+1, got, gotOp
		return approval.Outcome{Clarifying: true, Text: approval.WaitingText}, nil
	}
	return &calls, &ix, &op
}

func TestConnectorWritesUseWaitPreparedAndApplyOnce(t *testing.T) {
	for _, tc := range []struct {
		name, tool, args, wantResult string
		wantSentLedger               bool
	}{
		{"mail_send", mailwire.ToolSend, `{"account_id":"acc1","to":[{"email":"someone@example.com"}],"subject":"Weekly notes","text":"See details"}`, "Mail sent to someone@example.com.", true},
		{"mail_move", mailwire.ToolMove, mailMoveArgs, `{"mailbox":"Archive","uid":8,"uid_validity":3}`, false},
		{"connector_write", "sample_post", `{"channel":"general","text":"hello team"}`, "Posted.", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, ledger := newTestManager(t), newSentLedgerStore()
			mailSend, sample := &sendingMail{replyMail: *newReplyMail(t), id: "msg-1@example.com"}, &toggleStatusConnector{status: connector.Status{State: connector.StateOK}}
			mailMove := &mockMailMove{Mail: mailSend}
			h.store, h.mail, h.connectors = ledger, mailSend, h.newConnectors(nil)
			if tc.tool == mailwire.ToolMove {
				h.mail = mailMove
			}
			h.registerConnectors()
			mustAddConnector(t, h, sample)
			h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
				return proto.Resolution{}, errors.New("blocking Ask called")
			}
			preparedCalled, capturedIX, capturedOp := capturePreparedDetach(h)
			callCtx, cancelCall := context.WithCancel(context.Background())
			res := h.callConnector(callCtx, asker{machine: "box", session: "conv1"}, tc.tool, json.RawMessage(tc.args))
			cancelCall() // original turn ended cleanly after 75s detach
			if *preparedCalled != 1 || res.IsError || len(res.Content) == 0 || res.Content[0].Text != approval.WaitingText || capturedIX.ToolName != tc.tool || capturedIX.MachineID != "box" || capturedIX.SessionID != "conv1" || len(mailSend.sent) != 0 || mailMove.applied.Load() != 0 || sample.applied.Load() != 0 {
				t.Fatalf("calls=%d res=%+v ix=%+v pre-approval=(%d,%d,%d)", *preparedCalled, res, *capturedIX, len(mailSend.sent), mailMove.applied.Load(), sample.applied.Load())
			}
			if text, err := capturedOp.Apply(context.Background(), proto.Resolution{Allow: &testAllowTrue}); err != nil || text != tc.wantResult {
				t.Fatalf("late Apply = (%q, %v), want (%q, nil)", text, err, tc.wantResult)
			}
			if _, err := capturedOp.Apply(context.Background(), proto.Resolution{Allow: &testAllowTrue}); !errors.Is(err, approval.ErrNotApplied) {
				t.Fatalf("duplicate Apply err = %v, want ErrNotApplied", err)
			}
			if got := map[string]int{mailwire.ToolSend: len(mailSend.sent), mailwire.ToolMove: int(mailMove.applied.Load()), "sample_post": int(sample.applied.Load())}[tc.tool]; got != 1 {
				t.Fatalf("%s executions = %d, want 1", tc.tool, got)
			}
			rows := ledger.all()
			if (!tc.wantSentLedger && len(rows) != 0) || (tc.wantSentLedger && len(rows) != 1) {
				t.Fatalf("sent_as_user rows for %s = %d (wantSent=%v)", tc.tool, len(rows), tc.wantSentLedger)
			}
			if tc.wantSentLedger {
				if origin, through := objectOf(t, rows[0].Origin), objectOf(t, rows[0].LetThrough); origin["machine_id"] != "box" || origin["session_id"] != "conv1" || through["kind"] != "card" || through["interaction_id"] != capturedIX.ID {
					t.Fatalf("sent origin=%v through=%v", origin, through)
				}
			}
		})
	}
}

func TestConnectorPreparedApplyRechecksGateStatusAndPrivacy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Manager, *toggleStatusConnector)
	}{
		{"connector disabled before late approval blocks execution", func(h *Manager, _ *toggleStatusConnector) { h.connectors.SetEnabled("sample", false) }},
		{"connector unavailable before late approval blocks execution", func(_ *Manager, s *toggleStatusConnector) {
			s.setStatus(connector.Status{State: connector.StateNotSignedIn, Error: "signed out"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, sample := newTestManager(t), &toggleStatusConnector{status: connector.Status{State: connector.StateOK}}
			h.connectors = h.newConnectors(nil)
			mustAddConnector(t, h, sample)
			_, _, capturedOp := capturePreparedDetach(h)
			if res := h.callConnector(context.Background(), asker{machine: "box", session: "conv1"}, "sample_post", json.RawMessage(`{"text":"hello"}`)); res.IsError || res.Content[0].Text != approval.WaitingText {
				t.Fatalf("unexpected detached result: %+v", res)
			}
			tc.mutate(h, sample)
			if _, err := capturedOp.Apply(context.Background(), proto.Resolution{Allow: &testAllowTrue}); !errors.Is(err, approval.ErrNotApplied) || sample.applied.Load() != 0 {
				t.Fatalf("Apply err=%v applied=%d, want ErrNotApplied and 0", err, sample.applied.Load())
			}
		})
	}
	t.Run("privacy-flagged card refuses remembered approval", func(t *testing.T) {
		h, gh := chatRuleManager(t, []connector.Rule{{Connector: "github", Action: "github_comment", Decision: connector.Allow}}, &memRuleStore{})
		h.opts.Assistant = func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
			if method != assistantwire.MethodOutboundPrivacy {
				t.Fatalf("unexpected assistant call %q", method)
			}
			return json.Marshal(assistantwire.OutboundPrivacyResult{Clear: false})
		}
		_, capturedIX, capturedOp := capturePreparedDetach(h)
		if res := h.callConnector(context.Background(), asker{machine: "box", session: "conv1"}, "github_comment", json.RawMessage(`{"repo":"example-org/example-repo","number":12,"body":"personal info"}`)); res.IsError || res.Content[0].Text != approval.WaitingText || !capturedIX.Private || !capturedIX.OutwardWrite || capturedIX.DecisionClass != proto.DecisionOutward {
			t.Fatalf("unexpected privacy result=%+v flags=%+v", res, *capturedIX)
		}
		if _, err := capturedOp.Apply(context.Background(), proto.Resolution{Allow: &testAllowTrue, Remembered: true}); !errors.Is(err, approval.ErrNotApplied) || gh.done() != 0 {
			t.Fatalf("remembered approval on privacy card err=%v done=%d", err, gh.done())
		}
	})
}

func TestConnectorPreparedClubFollowUpGrantedOnLateApproval(t *testing.T) {
	h, _ := chatRuleManager(t, nil, &memRuleStore{})
	mustAddConnector(t, h, &chatClub{})
	_, capturedIX, capturedOp := capturePreparedDetach(h)
	res := h.callConnector(t.Context(), asker{machine: "box", session: "conv1"}, "club_agent_send", json.RawMessage(`{"session_key":"agent:cue:acc_1:sess_1","text":"first turn"}`))
	if res.IsError || res.Content[0].Text != approval.WaitingText || capturedIX.AlwaysLabel == "" || capturedIX.AlwaysHonored == nil || !*capturedIX.AlwaysHonored {
		t.Fatalf("detached club_agent_send = %+v, ix = %+v", res, *capturedIX)
	}
	if text, err := capturedOp.Apply(t.Context(), proto.Resolution{Allow: &testAllowTrue, Always: true}); err != nil || text != "done" {
		t.Fatalf("late club_agent_send Apply = %q, %v", text, err)
	}
	if rules, err := h.chatRules(t.Context()); err != nil || len(rules) != 1 || rules[0].ID() != "club:session:agent:cue:acc_1:sess_1" {
		t.Fatalf("club follow-up rule not granted on late Always approval: %+v, %v", rules, err)
	}
}

type rulebookPolicyConnector struct{ *toggleStatusConnector }

func (*rulebookPolicyConnector) ID() string   { return "samplebook" }
func (*rulebookPolicyConnector) Name() string { return "Sample Book" }
func (*rulebookPolicyConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus, connector.CapActions}, WritePolicies: []connector.WritePolicy{{Action: "samplebook_rule_import", Reversible: true, ResourceArg: "rulebook", Ledger: connectorwire.LedgerRulebook}}}
}
func (*rulebookPolicyConnector) ExtensionIdentity() (connector.ExtensionIdentity, bool) {
	return connector.ExtensionIdentity{Extension: "sample-rulebook-ext", Version: "1.0.0", Source: "installed"}, true
}
func (*rulebookPolicyConnector) Actions() []proto.Tool {
	return []proto.Tool{{Name: "samplebook_rule_import"}}
}

func newRulebookPolicyManager(t *testing.T, preview *proto.ApprovalMessagePreview, rules []connector.Rule) (*Manager, *rulebookPolicyConnector) {
	t.Helper()
	h, conn := newTestManager(t), &rulebookPolicyConnector{&toggleStatusConnector{status: connector.Status{State: connector.StateOK}, preview: preview}}
	h.store, h.connectors = newSentLedgerStore(), h.newConnectors(rules)
	mustAddConnector(t, h, conn)
	kbExtensionSpec(t, h, "sample-rulebook-ext", extension.Permissions{Hub: []string{extension.ScopeAssistantEntriesWrite}})
	h.opts.Assistant = func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == assistantwire.MethodRulebookWriterCheck {
			return json.Marshal(assistantwire.RulebookWriterCheckResult{Allowed: strings.Contains(string(raw), `"main-1"`)})
		}
		return json.Marshal(assistantwire.OutboundPrivacyResult{Clear: true})
	}
	return h, conn
}

func TestConnectorLedgerFallbackCardRequiresOwnerConfirmationInAutonomousMode(t *testing.T) {
	fullPreview := &proto.ApprovalMessagePreview{Channel: "samplebook_rule_import", Operation: "import", TargetID: "shared-rules", Body: "Import 3 rules"}
	caller := autonomy.EvaluateCallerTrust(autonomy.NewCallerContext("autonomous", "box", "priv-1").WithOwnerConversation(true))
	args := json.RawMessage(`{"rulebook":"shared-rules","items":[{"slug":"r1","text":"rule one"}]}`)
	for _, tc := range []struct {
		name      string
		preview   *proto.ApprovalMessagePreview
		rules     []connector.Rule
		auditFail bool
	}{
		{"without_preview", nil, nil, false},
		{"with_preview", fullPreview, nil, false},
		{"caller_role_audit_fallback_with_preview", fullPreview, []connector.Rule{{Connector: "samplebook", Action: "samplebook_rule_import", Decision: connector.Allow, CallerRoles: []string{"lead"}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, conn := newRulebookPolicyManager(t, tc.preview, tc.rules)
			asked, ix, op := capturePreparedDetach(h)
			ctx := connector.WithOwnerCaller(context.Background())
			if tc.auditFail {
				h.connectors.SetSent(nil, func(context.Context, connector.CallerRoleAudit) bool { return false })
				ctx = connector.WithCallContext(ctx, connector.CallContext{ConversationID: "priv-1", CallerRoles: []string{"lead"}})
			}
			if res := h.callConnector(ctx, asker{machine: "box", session: "priv-1"}, "samplebook_rule_import", args); res.IsError || res.Content[0].Text != approval.WaitingText || *asked != 1 || conn.applied.Load() != 0 || !op.OwnerOnly {
				t.Fatalf("priv-1 res=%+v asked=%d applied=%d ownerOnly=%v", res, *asked, conn.applied.Load(), op.OwnerOnly)
			}
			if gate := autonomy.EvaluatePreparedCard(caller, *ix, func() bool { return false }, nil, *op); gate.Allowed() || op.Durable == nil {
				t.Fatalf("gate=%+v durable=%v, want denied with durable", gate, op.Durable)
			}
			if _, err := h.ExecuteDurableApproval(t.Context(), *op.Durable, testAutoRes); !errors.Is(err, approval.ErrNotApplied) || conn.applied.Load() != 0 {
				t.Fatalf("durable autonomous replay: err=%v applied=%d", err, conn.applied.Load())
			}
			if tc.name == "with_preview" { // Legacy durable missing owner_only still fails closed via live manifest; owner Allow still runs.
				var meta extConnectorDurableMeta
				_ = json.Unmarshal(op.Durable.Meta(), &meta)
				meta.OwnerOnly = false
				legacy, _ := op.Durable.WithMeta(meta)
				if _, err := h.ExecuteDurableApproval(t.Context(), legacy, testAutoRes); !errors.Is(err, approval.ErrNotApplied) || conn.applied.Load() != 0 {
					t.Fatalf("legacy ledger durable: err=%v applied=%d", err, conn.applied.Load())
				}
				if out, err := h.ExecuteDurableApproval(t.Context(), legacy, proto.Resolution{Allow: &testAllowTrue}); err != nil || out != "Posted." || conn.applied.Load() != 1 {
					t.Fatalf("legacy ledger owner approval = (%q, %v) applied=%d", out, err, conn.applied.Load())
				}
			}
			if want := conn.applied.Load() + 1; !tc.auditFail && (h.callConnector(ctx, asker{machine: "box", session: "main-1"}, "samplebook_rule_import", args).IsError || *asked != 1 || conn.applied.Load() != want) {
				t.Fatalf("main-1 asked=%d applied=%d want=%d", *asked, conn.applied.Load(), want)
			}
		})
	}
}

func TestConnectorWaitPreparedErrorsDoNotReportUnansweredCard(t *testing.T) {
	args := json.RawMessage(`{"rulebook":"shared-rules","items":[{"slug":"r1","text":"rule one"}]}`)
	for _, tc := range []struct {
		name, wantKind, wantSub string
		forbid                  []string
		out                     approval.Outcome
		err, doErr, legacyErr   error
		offline, cancel         bool
		wantApplied             int32
	}{
		{name: "err_not_applied", wantSub: "owner confirmation is required", forbid: []string{"Nobody answered"}, err: errors.Join(approval.ErrNotApplied, errors.New("owner confirmation is required"))},
		{name: "assistant_offline", wantKind: proto.ToolErrorUnavailable, wantSub: "No confirmation card was shown.", forbid: []string{"Nobody answered"}, offline: true},
		{name: "approved_claim_not_applied", wantSub: "The approved change was not started", forbid: []string{"Nobody answered", "No confirmation card"}, out: approval.Outcome{Text: "The approved change was not started: durable approval is no longer claimable (cancelled).", NotApplied: true, CardRegistered: true}},
		{name: "do_timeout_uncertain", wantSub: "execution outcome is uncertain", forbid: []string{"did not run", "No confirmation card", "Nobody answered"}, doErr: context.DeadlineExceeded, wantApplied: 1},
		{name: "legacy_ask_error_unknown_reg", wantSub: "legacy ask failed", forbid: []string{"No confirmation card", "Nobody answered"}, legacyErr: errors.New("legacy ask failed")},
		{name: "refused_without_card_burst", wantSub: "Card burst limit reached", forbid: []string{"Nobody answered"}, out: approval.Outcome{Text: "Card burst limit reached", RefusedWithoutCard: true}},
		{name: "caller_canceled_after_reg", wantKind: proto.ToolErrorUnanswered, wantSub: "withdrawn", out: approval.Outcome{CardRegistered: true}, err: context.Canceled, cancel: true},
		{name: "legitimate_declined", wantKind: proto.ToolErrorDeclined, wantSub: "The user declined", out: approval.Outcome{Text: "The user declined samplebook_rule_import.", CardRegistered: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, conn := newRulebookPolicyManager(t, nil, nil)
			conn.doErr, h.opts.AskPrepared, h.opts.Ask = tc.doErr, nil, nil
			ctx, cancel := context.WithCancel(connector.WithOwnerCaller(t.Context()))
			defer cancel()
			if tc.legacyErr != nil {
				h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
					return proto.Resolution{}, tc.legacyErr
				}
			} else if !tc.offline {
				h.opts.AskPrepared = func(wctx context.Context, _ proto.Interaction, op approval.Operation) (approval.Outcome, error) {
					if tc.cancel {
						cancel()
					}
					if tc.doErr != nil {
						go op.Discard(context.Background(), "failed")
						_, aerr := op.Apply(wctx, proto.Resolution{Allow: &testAllowTrue})
						return approval.Outcome{Text: "The owner allowed the change, but its execution outcome is uncertain: " + aerr.Error(), CardRegistered: true}, aerr
					}
					return tc.out, tc.err
				}
			}
			res := h.callConnector(ctx, asker{machine: "box", session: "priv-1"}, "samplebook_rule_import", args)
			text := res.Content[0].Text
			if !res.IsError || conn.applied.Load() != tc.wantApplied || res.ErrorKind != tc.wantKind || (tc.wantSub != "" && !strings.Contains(text, tc.wantSub)) || slices.ContainsFunc(tc.forbid, func(f string) bool { return strings.Contains(text, f) }) {
				t.Fatalf("%s: got %+v (applied=%d want=%d)", tc.name, res, conn.applied.Load(), tc.wantApplied)
			}
		})
	}
}
