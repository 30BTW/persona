package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestCallerRolesDecisionMatrix(t *testing.T) {
	args := json.RawMessage(`{}`)
	tests := []struct {
		name         string
		requiredRole string
		conversation string
		owner        bool
		grants       []string
		want         string
	}{
		{name: "main", requiredRole: "main", conversation: "main-1", owner: true, grants: []string{"main"}, want: Allow},
		{name: "any leader", requiredRole: "leader", conversation: "lead-1", owner: true,
			grants: []string{"leader", "leader:lead-1", "leader:alpha"}, want: Allow},
		{name: "leader by conversation id", requiredRole: "leader:lead-1", conversation: "lead-1", owner: true,
			grants: []string{"leader", "leader:lead-1", "leader:alpha"}, want: Allow},
		{name: "leader by project slug", requiredRole: "leader:alpha", conversation: "lead-1", owner: true,
			grants: []string{"leader", "leader:lead-1", "leader:alpha"}, want: Allow},
		{name: "other leader", requiredRole: "leader:alpha", conversation: "lead-2", owner: true,
			grants: []string{"leader", "leader:lead-2", "leader:beta"}, want: Confirm},
		{name: "background task", requiredRole: "main", conversation: "background-1", owner: true, want: Confirm},
		{name: "scheduled task", requiredRole: "main", conversation: "scheduled-1", owner: true, want: Confirm},
		{name: "coding agent", requiredRole: "leader:alpha", conversation: "lead-1", owner: false,
			grants: []string{"leader", "leader:lead-1", "leader:alpha"}, want: Confirm},
		{name: "ordinary space", requiredRole: "leader", conversation: "space-1", owner: true, want: Confirm},
		{name: "feishu topic", requiredRole: "main", conversation: "topic-1", owner: true, want: Confirm},
		{name: "empty role set", requiredRole: "leader", conversation: "lead-1", owner: true, grants: []string{}, want: Confirm},
		{name: "missing conversation identity", requiredRole: "main", conversation: "", owner: true, grants: []string{"main"}, want: Confirm},
		{name: "missing owner attestation", requiredRole: "main", conversation: "main-1", owner: false, grants: []string{"main"}, want: Confirm},
		{name: "unknown grant does not match", requiredRole: "leader:alpha", conversation: "lead-1", owner: true,
			grants: []string{"leader:unknown", "main"}, want: Confirm},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rules := []Rule{{Connector: "example", Action: exNote, Decision: Allow, CallerRoles: []string{tc.requiredRole}}}
			got, rule, _ := decide(rules, Manifest{}, "example", exNote, args, false, gateCall{
				conversation: tc.conversation, owner: tc.owner, roles: tc.grants,
			})
			if got != tc.want {
				t.Fatalf("decision = %q, want %q", got, tc.want)
			}
			if got == Allow && (rule == nil || rule.matchedRole != tc.requiredRole) {
				t.Fatalf("matched role = %+v, want %q", rule, tc.requiredRole)
			}
		})
	}
}

func TestCallerRolesAbsentKeepsExistingRules(t *testing.T) {
	rules := []Rule{{Connector: "example", Action: exNote, Decision: Allow}}
	got, rule, _ := decide(rules, Manifest{}, "example", exNote, json.RawMessage(`{}`), false, gateCall{})
	if got != Allow || rule == nil || rule.matchedRole != "" {
		t.Fatalf("existing unconditional rule: decision=%q rule=%+v", got, rule)
	}
}

func TestCallerRolesFirstMatchingRuleWins(t *testing.T) {
	allowLeader := Rule{Connector: "example", Action: exNote, Decision: Allow, CallerRoles: []string{"leader:alpha"}}
	confirmLeader := Rule{Connector: "example", Action: exNote, Decision: Confirm, CallerRoles: []string{"leader:alpha"}}
	denyLeader := Rule{Connector: "example", Action: exNote, Decision: Deny, CallerRoles: []string{"leader:alpha"}}
	allowOther := Rule{Connector: "example", Action: exNote, Decision: Allow, CallerRoles: []string{"leader:other"}}
	confirmAll := Rule{Connector: "example", Action: exNote, Decision: Confirm}
	call := gateCall{conversation: "lead-1", owner: true, roles: []string{"leader", "leader:lead-1", "leader:alpha"}}
	tests := []struct {
		name  string
		rules []Rule
		want  string
	}{
		{name: "confirm before allow", rules: []Rule{confirmLeader, allowLeader}, want: Confirm},
		{name: "allow before deny", rules: []Rule{allowLeader, denyLeader}, want: Allow},
		{name: "mismatched allow is skipped", rules: []Rule{allowOther, denyLeader}, want: Deny},
		{name: "unconditional confirm first", rules: []Rule{confirmAll, allowLeader}, want: Confirm},
		{name: "role allow first", rules: []Rule{allowLeader, confirmAll}, want: Allow},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, _, _ := decide(tc.rules, Manifest{}, "example", exNote, json.RawMessage(`{}`), false, call)
			if got != tc.want {
				t.Fatalf("decision = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCallerRoleValidation(t *testing.T) {
	for _, role := range []string{"main", "leader", "leader:lead-1", "leader:alpha", "leader:" + strings.Repeat("a", 128)} {
		r := Rule{Connector: "*", Action: "*", Decision: Allow, CallerRoles: []string{role}}
		if err := ValidateRules([]Rule{r}); err != nil {
			t.Errorf("valid role %q rejected: %v", role, err)
		}
	}
	for _, role := range []string{"", "MAIN", "leader:", "leader:a/b", "leader:a b", "leader:a\rb", "leader:a\x00", "leader:a\u00a0b", "leader:a\x7f", "supervisor", "leader:" + strings.Repeat("a", 129)} {
		r := Rule{Connector: "*", Action: "*", Decision: Allow, CallerRoles: []string{role}}
		if err := ValidateRules([]Rule{r}); err == nil {
			t.Errorf("invalid role %q accepted", role)
		}
	}
}

func TestCallerRolesAreNotProjectedToExternalGates(t *testing.T) {
	roleRule := Rule{Connector: Lark, Action: "*", Decision: Allow, CallerRoles: []string{"main"}}
	plainRule := Rule{Connector: Lark, Action: "*", Decision: Confirm}
	if err := ValidateRules([]Rule{roleRule}); err == nil {
		t.Fatal("lark allow cannot use caller_roles")
	}
	if got := LarkRules([]Rule{roleRule, plainRule}, nil); len(got) != 1 || got[0].Action != Confirm {
		t.Fatalf("lark rules = %+v, want only the unconditional confirm", got)
	}
	extensionRoleRule := Rule{Connector: "example", Action: "*", Decision: Allow, CallerRoles: []string{"leader"}}
	extensionPlainRule := Rule{Connector: "example", Action: "*", Decision: Deny}
	if got := GateRules([]Rule{extensionRoleRule, extensionPlainRule}, "example"); len(got) != 1 || got[0].Action != Deny {
		t.Fatalf("plugin gate rules = %+v, want only the unconditional deny", got)
	}
	for _, decision := range []string{Deny, Confirm} {
		roleRule.Decision, plainRule.Decision = decision, Allow
		if err := ValidateRules([]Rule{roleRule}); err == nil || !strings.Contains(err.Error(), "caller_roles") {
			t.Fatalf("lark role rule accepted or unclear error: %v", err)
		}
		if got := LarkRules([]Rule{roleRule, plainRule}, nil); len(got) != 2 || got[0].Action != decision || got[1].Action != Allow {
			t.Fatalf("lark lost %s before allow: %+v", decision, got)
		}
		extensionRoleRule.Decision, extensionPlainRule.Decision = decision, Allow
		if got := GateRules([]Rule{extensionRoleRule, extensionPlainRule}, "example"); len(got) != 2 || got[0].Action != decision || got[1].Action != Allow {
			t.Fatalf("command gate lost %s before allow: %+v", decision, got)
		}
	}
}

func TestCallerRoleAllowEmitsRedactedAudit(t *testing.T) {
	c := newPolicyFake()
	r := NewRegistry([]Rule{{Connector: c.ID(), Action: exNote, Decision: Allow, CallerRoles: []string{"leader:alpha"}}})
	if err := r.Add(c); err != nil {
		t.Fatal(err)
	}
	var audits []CallerRoleAudit
	r.SetSent(func(context.Context, Sent) {}, func(_ context.Context, a CallerRoleAudit) bool { audits = append(audits, a); return true })
	asks := 0
	ask := func(context.Context, string, json.RawMessage) bool { asks++; return false }
	args := json.RawMessage(`{"text":"safe note","token":"sentinel-token-value","password":"sentinel-password-value"}`)
	ctx := WithCallContext(WithOwnerCaller(context.Background()), CallContext{
		ConversationID: "lead-1", OriginDeviceID: "dev_test", Track: "main",
		CallerRoles: []string{"leader", "leader:lead-1", "leader:alpha"},
	})
	res := r.Call(ctx, exNote, args, ask)
	if res.IsError {
		t.Fatalf("role allow returned an error: %+v", res)
	}
	if asks != 0 || c.runs() != 1 {
		t.Fatalf("asks=%d runs=%d, want no card and one write", asks, c.runs())
	}
	if len(audits) != 1 {
		t.Fatalf("audits=%d, want one", len(audits))
	}
	a := audits[0]
	str := func(key string) string { v, _ := a[key].(string); return v }
	if str("conversation_id") != "lead-1" || str("origin_device_id") != "dev_test" || str("source") != "assistant" || str("track") != "main" || str("matched_role") != "leader:alpha" {
		t.Fatalf("caller attribution = %+v", a)
	}
	if str("rule_id") == "" || str("rule_hash") == "" || str("connector") != "example" || str("action") != exNote || str("extension") != "example-ext" {
		t.Fatalf("rule/write attribution = %+v", a)
	}
	if str("payload_hash") == "" || !strings.Contains(str("write_summary"), str("payload_hash")) || a["argument_fields"] != 3 {
		t.Fatalf("redacted summary = %+v", a)
	}
	raw, err := json.Marshal(a.Detail())
	if err != nil {
		t.Fatal(err)
	}
	for _, sentinel := range []string{"sentinel-token-value", "sentinel-password-value", "safe note"} {
		if bytes.Contains(raw, []byte(sentinel)) {
			t.Fatalf("audit detail contains raw argument %q: %s", sentinel, raw)
		}
	}

	mismatch := WithCallContext(WithOwnerCaller(context.Background()), CallContext{
		ConversationID: "lead-2", CallerRoles: []string{"leader", "leader:lead-2", "leader:beta"},
	})
	res = r.Call(mismatch, exNote, args, ask)
	if !res.IsError || asks != 1 || c.runs() != 1 || len(audits) != 1 {
		t.Fatalf("mismatched role: res=%+v asks=%d runs=%d audits=%d", res, asks, c.runs(), len(audits))
	}
}

func TestCallerRolesRequireBoundedAuditBeforeBypass(t *testing.T) {
	c := newPolicyFake()
	r := NewRegistry([]Rule{{Connector: c.ID(), Action: exNote, Decision: Allow, CallerRoles: []string{"main"}}})
	if err := r.Add(c); err != nil {
		t.Fatal(err)
	}
	ctx := WithCallContext(WithOwnerCaller(t.Context()), CallContext{ConversationID: "owner", CallerRoles: []string{"main"}})
	for _, sink := range []CallerRoleAuditSink{nil, func(auditCtx context.Context, _ CallerRoleAudit) bool {
		deadline, ok := auditCtx.Deadline()
		if !ok || time.Until(deadline) > 5*time.Second || auditCtx.Err() != nil {
			t.Fatal("audit needs a live, bounded context")
		}
		return false
	}} {
		r.SetSent(nil, sink)
		asked := false
		result := r.Call(ctx, exNote, json.RawMessage(`{}`), func(context.Context, string, json.RawMessage) bool {
			asked = true
			return false
		})
		if !asked || !result.IsError || c.runs() != 0 {
			t.Fatal("an unavailable audit store must leave the write awaiting confirmation")
		}
	}
}

func TestCallerRolesKeepStricterChecks(t *testing.T) {
	c := newPolicyFake()
	r := NewRegistry([]Rule{{Connector: c.ID(), Action: exNote, Decision: Allow, CallerRoles: []string{"main"}}})
	if err := r.Add(c); err != nil {
		t.Fatal(err)
	}
	r.SetSent(nil, func(context.Context, CallerRoleAudit) bool {
		t.Fatal("no role audit for a write requiring approval")
		return false
	})
	ctx := WithCallContext(WithOwnerCaller(t.Context()), CallContext{ConversationID: "owner", CallerRoles: []string{"main"}})
	for _, restricted := range []context.Context{ConfirmEach(ctx), WithOutboundPrivacy(ctx, func(context.Context) bool { return true })} {
		if !r.Call(restricted, exNote, json.RawMessage(`{}`), nil).IsError || c.runs() != 0 {
			t.Fatal("role bypassed a mandatory confirmation")
		}
	}
}
