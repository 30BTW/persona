package connector

import (
	"encoding/json"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestConfirmAlwaysClampsGlobAndAliasAllowRules(t *testing.T) {
	manifest := Manifest{ConfirmAlways: []string{"example_comment"}}
	cases := []struct {
		name string
		rule Rule
		want string
	}{
		{
			name: "exact connector and exact action overrides confirm_always",
			rule: Rule{Connector: "example", Action: "example_comment", Decision: Allow},
			want: Allow,
		},
		{
			name: "character class glob in action stays clamped",
			rule: Rule{Connector: "example", Action: "example_[a-z]omment", Decision: Allow},
			want: Confirm,
		},
		{
			name: "single-letter bracket class in action stays clamped",
			rule: Rule{Connector: "example", Action: "example_[c]omment", Decision: Allow},
			want: Confirm,
		},
		{
			name: "escaped literal in action stays clamped",
			rule: Rule{Connector: "example", Action: `example_\comment`, Decision: Allow},
			want: Confirm,
		},
		{
			name: "star wildcard in connector stays clamped",
			rule: Rule{Connector: "*", Action: "example_comment", Decision: Allow},
			want: Confirm,
		},
		{
			name: "question wildcard in connector stays clamped",
			rule: Rule{Connector: "exampl?", Action: "example_comment", Decision: Allow},
			want: Confirm,
		},
		{
			name: "character class wildcard in connector stays clamped",
			rule: Rule{Connector: "exampl[a-z]", Action: "example_comment", Decision: Allow},
			want: Confirm,
		},
		{
			name: "escaped literal in connector stays clamped",
			rule: Rule{Connector: `exampl\e`, Action: "example_comment", Decision: Allow},
			want: Confirm,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Decide([]Rule{tc.rule}, manifest, "example", "example_comment", nil); got != tc.want {
				t.Fatalf("Decide(%+v) = %q, want %q", tc.rule, got, tc.want)
			}
		})
	}
}

func TestConfirmAlwaysClampsClubMultiActionAliasRules(t *testing.T) {
	const (
		acc = "acc_1"
		sk  = "agent:cue:acc_1:sess_1"
	)
	manifest := Manifest{ConfirmAlways: []string{clubAgentInterrupt, clubAgentSend}}
	sendArgs := json.RawMessage(`{"session_key":"agent:cue:acc_1:sess_1","text":"hi"}`)
	interruptArgs := json.RawMessage(`{"session_key":"agent:cue:acc_1:sess_1"}`)

	cases := []struct {
		name   string
		rule   Rule
		action string
		args   json.RawMessage
		want   string
	}{
		{
			name:   "club_account alias rule stays clamped on club_agent_send",
			rule:   Rule{Connector: clubConnector, Action: "club_account", Match: map[string]any{"account_id": acc}, Decision: Allow},
			action: clubAgentSend,
			args:   sendArgs,
			want:   Confirm,
		},
		{
			name:   "account prefix alias rule stays clamped on club_agent_interrupt",
			rule:   Rule{Connector: clubConnector, Action: "account:" + acc, Decision: Allow},
			action: clubAgentInterrupt,
			args:   interruptArgs,
			want:   Confirm,
		},
		{
			name:   "club_session alias rule stays clamped on club_agent_interrupt",
			rule:   Rule{Connector: clubConnector, Action: "club_session", Match: map[string]any{"session_key": sk}, Decision: Allow},
			action: clubAgentInterrupt,
			args:   interruptArgs,
			want:   Confirm,
		},
		{
			name:   "session prefix alias rule stays clamped on club_agent_send",
			rule:   Rule{Connector: clubConnector, Action: "session:" + sk, Decision: Allow},
			action: clubAgentSend,
			args:   sendArgs,
			want:   Confirm,
		},
		{
			name:   "club_agent_start account rule stays clamped on club_agent_interrupt",
			rule:   Rule{Connector: clubConnector, Action: clubAgentStart, Match: map[string]any{"account_id": acc}, Decision: Allow},
			action: clubAgentInterrupt,
			args:   interruptArgs,
			want:   Confirm,
		},
		{
			name:   "club_agent_send session rule stays clamped on club_agent_interrupt",
			rule:   Rule{Connector: clubConnector, Action: clubAgentSend, Match: map[string]any{"session_key": sk}, Decision: Allow},
			action: clubAgentInterrupt,
			args:   interruptArgs,
			want:   Confirm,
		},
		{
			name:   "club_agent_send session rule explicitly naming club_agent_send overrides confirm_always",
			rule:   Rule{Connector: clubConnector, Action: clubAgentSend, Match: map[string]any{"session_key": sk}, Decision: Allow},
			action: clubAgentSend,
			args:   sendArgs,
			want:   Allow,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Decide([]Rule{tc.rule}, manifest, clubConnector, tc.action, tc.args); got != tc.want {
				t.Fatalf("Decide(%+v, %s) = %q, want %q", tc.rule, tc.action, got, tc.want)
			}
		})
	}
}

func TestConfirmAlwaysExplicitAllowProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		conn := rapid.StringMatching(`[a-z]{3,8}`).Draw(t, "conn")
		suffix := rapid.StringMatching(`[a-z]{3,8}`).Draw(t, "suffix")
		action := conn + "_" + suffix

		mutateToGlob := func(literal string, kind int) string {
			switch kind {
			case 0:
				return literal
			case 1:
				return "*"
			case 2:
				return literal[:len(literal)-1] + "?"
			case 3:
				last := literal[len(literal)-1]
				return literal[:len(literal)-1] + "[" + string(last) + "]"
			case 4:
				return literal[:len(literal)-1] + "[a-z]"
			default:
				return literal[:len(literal)-1] + `\` + literal[len(literal)-1:]
			}
		}

		connKind := rapid.IntRange(0, 5).Draw(t, "connKind")
		actionKind := rapid.IntRange(0, 5).Draw(t, "actionKind")

		rule := Rule{
			Connector: mutateToGlob(conn, connKind),
			Action:    mutateToGlob(action, actionKind),
			Decision:  Allow,
		}
		manifest := Manifest{ConfirmAlways: []string{action}}

		got := Decide([]Rule{rule}, manifest, conn, action, nil)
		isExact := rule.Connector == conn && !strings.ContainsAny(rule.Connector, `*?[\]`) &&
			rule.Action == action && !strings.ContainsAny(rule.Action, `*?[\]`)

		want := Confirm
		if isExact {
			want = Allow
		}
		if got != want {
			t.Fatalf("Decide(rule=%+v, conn=%q, action=%q) = %q, want %q", rule, conn, action, got, want)
		}
	})
}
