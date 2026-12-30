package cardpolicy

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAskUserDecisionClassAndOwnerSource(t *testing.T) {
	classCases := []struct {
		why, action string
		want        proto.DecisionClass
	}{
		{"", "personal_unlock", proto.DecisionInPerson},
		{"", "login", proto.DecisionInPerson},
		{"", "second_factor", proto.DecisionInPerson},
		{"", "experience_check", proto.DecisionInPerson},
		{"", "spending", proto.DecisionMoney},
		{"priority", "", proto.DecisionDirection},
		{"acceptance", "", proto.DecisionDirection},
		{"only_owner_knows", "", proto.DecisionOwnerKnows},
		{"visible_to_others", "", proto.DecisionOutward},
		{"irreversible", "", proto.DecisionIrreversible},
		{"", "", ""},
	}
	for _, tc := range classCases {
		if got := AskUserDecisionClass(tc.why, tc.action); got != tc.want {
			t.Errorf("AskUserDecisionClass(%q, %q) = %q, want %q", tc.why, tc.action, got, tc.want)
		}
	}

	internalWithKey := proto.Interaction{
		ToolInput: json.RawMessage(`{"decision_scope":"internal","questions":[{"question":"Proceed without private key access?"}]}`),
	}
	if got := QuestionOwnerSource(internalWithKey); got != "" {
		t.Fatalf("internal question with key constraint = %q, want empty", got)
	}
	legacySecret := proto.Interaction{
		ToolInput: json.RawMessage(`{"questions":[{"question":"Unlock 1Password?"}]}`),
	}
	if got := QuestionOwnerSource(legacySecret); got != "secret_form" {
		t.Fatalf("legacy 1Password question = %q, want secret_form", got)
	}
}

func TestStandalonePermissionToolCoversChainSources(t *testing.T) {
	for _, tool := range []string{
		"agent_permission", "agent_question", "agent_plan", "device_control",
		"extension_approval", "park_watch_approval", "tool_permission", "ask_user", "confirm_outbound",
	} {
		if !StandalonePermissionTool(tool) {
			t.Errorf("StandalonePermissionTool(%q) = false, want true", tool)
		}
	}
	for _, tool := range []string{"", "outbound_write", "secret_form", "supervise"} {
		if StandalonePermissionTool(tool) {
			t.Errorf("StandalonePermissionTool(%q) = true, want false", tool)
		}
	}
}

func TestHubDispatchedClientMsgIDAndValidInternalAnswer(t *testing.T) {
	for _, id := range []string{proto.A2ADeliveryPrefix + "1", "wait_1", "task-start:1", "leader-note:1", "health-tell:1", "model-retry:1", "sentinel-recovery:t1:k1:1"} {
		if !IsHubDispatchedClientMsgID(id) {
			t.Errorf("IsHubDispatchedClientMsgID(%q) = false, want true", id)
		}
	}
	if IsHubDispatchedClientMsgID("ios-user-msg-1") {
		t.Fatal("user client_msg_id treated as hub-dispatched")
	}

	now := time.Now().UTC()
	yes := true
	ix := proto.Interaction{ToolName: "agent_send", ExpiresAt: now.Add(time.Minute)}
	if !ValidInternalAnswer(ix, proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant}, now) {
		t.Fatal("fresh assistant allow for agent_send rejected")
	}
	if ValidInternalAnswer(ix, proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant, Remembered: true}, now) {
		t.Fatal("remembered assistant allow accepted")
	}
}

func TestDecisionSourcesAndPushLevel(t *testing.T) {
	if DecisionCardSource("only_owner_knows") != "decision_owner_knows" || DecisionCardSource("") != "decision" {
		t.Fatal("DecisionCardSource mismatch")
	}
	if EscalatedCardSource("irreversible") != "ask_escalated_irreversible" || EscalatedCardSource("") != "ask_escalated" {
		t.Fatal("EscalatedCardSource mismatch")
	}
	if SettingsDecisionCardSource(proto.DecisionMoney) != "settings_money" || DecisionClassCardSource(proto.DecisionOutward) != "outbound_write" {
		t.Fatal("DecisionClass source mapping mismatch")
	}
	prioAsk := proto.Interaction{ToolName: "ask_user", ToolInput: json.RawMessage(`{"why_owner":"priority"}`)}
	if PushLevelForSource("decision_direction", 1, prioAsk) != assistantwire.LevelP1 {
		t.Fatal("priority ask_user must be P1")
	}
	if PushLevelForSource("owner_in_person", 6, proto.Interaction{}) != assistantwire.LevelP0 {
		t.Fatal("category-6 card must be P0")
	}
	if PushLevelForSource("device_control", 0, proto.Interaction{}) != assistantwire.LevelP1 {
		t.Fatal("category-0 card must be P1")
	}
}

// An internal question rings only when its reviewer passed it up, as the decision the reviewer named; an owner question
// keeps its own source either way, and a sign-in link is not an internal question whatever its scope says.
func TestInternalQuestionSources(t *testing.T) {
	internal := proto.Interaction{Kind: proto.IxQuestion, ToolName: "ask_user", ToolInput: json.RawMessage(`{"decision_scope":"internal"}`)}
	owner := proto.Interaction{Kind: proto.IxQuestion, ToolName: "ask_user", ToolInput: json.RawMessage(`{"why_owner":"priority"}`)}
	link := internal
	link.Questions = []proto.Question{{Question: "Sign in at https://example.com/oauth/authorize?"}}
	stamped := internal
	stamped.DecisionClass = proto.DecisionIrreversible
	if !InternalQuestion(internal) || InternalQuestion(owner) || InternalQuestion(link) || InternalQuestion(stamped) || InternalQuestion(proto.Interaction{Kind: proto.IxQuestion}) {
		t.Fatal("InternalQuestion mismatch")
	}
	for _, c := range []struct {
		ix        proto.Interaction
		escalated bool
		why, want string
	}{
		{internal, false, "", "ask_user"}, {internal, true, "", "ask_escalated"}, {internal, true, "only_owner_knows", "ask_escalated_owner_knows"},
		{owner, true, "irreversible", "decision_direction"}, {stamped, true, "", "owner_irreversible"},
		{link, false, "", "owner_in_person"}, {link, true, "", "owner_in_person"},
	} {
		if got := InputCardSourceWithWhy(c.ix, false, c.escalated, c.why); got != c.want {
			t.Errorf("escalated=%v why=%q %s: source %q, want %q", c.escalated, c.why, c.ix.ToolInput, got, c.want)
		}
	}
}

// TestDirectUserInteraction is the main conversation's card rule: agent plans, ordinary permissions and terminal
// dialogs belong to the supervisor; an owner proposal, a detachable command-gate permission, or a six-class owner
// permission is the owner's own.
func TestDirectUserInteraction(t *testing.T) {
	for _, tc := range []struct {
		name string
		ix   proto.Interaction
		want bool
	}{
		{name: "question", ix: proto.Interaction{Kind: proto.IxQuestion}, want: true},
		{name: "elicitation", ix: proto.Interaction{Kind: proto.IxElicitation}, want: true},
		{name: "owner proposal", ix: proto.Interaction{Kind: proto.IxPermission, OwnerProposal: true}, want: true},
		{name: "detachable command permission", ix: proto.Interaction{Kind: proto.IxPermission, Detachable: true}, want: true},
		{name: "in-person decision class permission", ix: proto.Interaction{Kind: proto.IxPermission, DecisionClass: proto.DecisionInPerson}, want: true},
		{name: "outward write permission", ix: proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true}, want: true},
		{name: "secret permission", ix: proto.Interaction{Kind: proto.IxPermission, Secret: true}, want: true},
		{name: "fields permission", ix: proto.Interaction{Kind: proto.IxPermission, Fields: []proto.Field{{Key: "k", Label: "L"}}}, want: true},
		{name: "delegating in-person permission", ix: proto.Interaction{Kind: proto.IxPermission, DecisionClass: proto.DecisionInPerson, Delegating: true}},
		{name: "delegating detachable permission", ix: proto.Interaction{Kind: proto.IxPermission, Detachable: true, Delegating: true}},
		{name: "agent permission", ix: proto.Interaction{Kind: proto.IxPermission}},
		{name: "plan", ix: proto.Interaction{Kind: proto.IxPlan}},
		{name: "terminal dialog", ix: proto.Interaction{Kind: proto.IxScreen}},
		{name: "delegating question", ix: proto.Interaction{Kind: proto.IxQuestion, Delegating: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DirectUserInteraction(tc.ix); got != tc.want {
				t.Fatalf("DirectUserInteraction=%v, want %v", got, tc.want)
			}
		})
	}
}

func TestRuleUserWorkCard(t *testing.T) {
	workIx := func(header string) proto.Interaction {
		return proto.Interaction{
			ID: "work_1", Kind: proto.IxQuestion, ToolName: assistantwire.WorkCardTool,
			Questions: []proto.Question{{Header: header, Question: "blocked"}},
		}
	}
	ruleWork := proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, By: "rule"}
	closeoutWork := proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, By: "rule", Closeout: &proto.Closeout{Status: proto.CloseoutBlocked}}
	modelWork := proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, By: "model"}

	for _, tc := range []struct {
		name    string
		ix      proto.Interaction
		hasWork bool
		work    proto.WorkState
		want    bool
	}{
		{name: "work entry rule wait user", ix: workIx(""), hasWork: true, work: ruleWork, want: true},
		{name: "work entry model fallback unavailable", ix: workIx(i18n.T(i18n.En, "assistant-agents_work.header_model")), hasWork: true, work: ruleWork, want: true},
		{name: "work entry model error zh", ix: workIx(i18n.T(i18n.ZhHans, "assistant-agents_work.header_model")), hasWork: true, work: ruleWork, want: true},
		{name: "work entry closeout excluded", ix: workIx(""), hasWork: true, work: closeoutWork, want: false},
		{name: "work entry closeout with model header still excluded", ix: workIx(i18n.T(i18n.En, "assistant-agents_work.header_model")), hasWork: true, work: closeoutWork, want: false},
		{name: "work entry link excluded", ix: workIx(i18n.T(i18n.En, "assistant-agents_work.header_auth")), hasWork: true, work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, By: "rule", Link: &proto.WorkLink{URL: "https://example.com/auth/login"}}, want: false},
		{name: "work entry non-wait-user excluded", ix: workIx(i18n.T(i18n.En, "assistant-agents_work.header_wakes")), hasWork: true, work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "rule"}, want: false},
		{name: "work entry model excluded", ix: workIx(i18n.T(i18n.En, "assistant-agents_work.header_wakes")), hasWork: true, work: modelWork, want: false},
		{name: "no work header_wakes en", ix: workIx(i18n.T(i18n.En, "assistant-agents_work.header_wakes")), want: true},
		{name: "no work header_limit zh", ix: workIx(i18n.T(i18n.ZhHans, "assistant-agents_work.header_limit")), want: true},
		{name: "no work header_model ja", ix: workIx(i18n.T(i18n.Ja, "assistant-agents_work.header_model")), want: true},
		{name: "no work header_auth excluded", ix: workIx(i18n.T(i18n.En, "assistant-agents_work.header_auth")), want: false},
		{name: "no work empty header excluded", ix: workIx(""), want: false},
		{name: "private work card excluded", ix: proto.Interaction{ID: "w", Private: true, Kind: proto.IxQuestion, ToolName: assistantwire.WorkCardTool, Questions: []proto.Question{{Header: i18n.T(i18n.En, "assistant-agents_work.header_limit")}}}, hasWork: true, work: ruleWork, want: false},
		{name: "ordinary question excluded", ix: proto.Interaction{ID: "q", Kind: proto.IxQuestion, ToolName: "AskUserQuestion", Questions: []proto.Question{{Header: i18n.T(i18n.En, "assistant-agents_work.header_limit")}}}, hasWork: true, work: ruleWork, want: false},
		{name: "permission excluded", ix: proto.Interaction{ID: "p", Kind: proto.IxPermission, ToolName: "Bash"}, hasWork: true, work: ruleWork, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RuleUserWorkCard(tc.ix, tc.hasWork, tc.work); got != tc.want {
				t.Fatalf("RuleUserWorkCard = %v, want %v", got, tc.want)
			}
		})
	}

	aliasIx := workIx("")
	aliasIx.MachineID, aliasIx.SessionID = "mac-alias", "s1"
	if !RuleUserWorkCardFor(aliasIx, "mac", func(m, sid string) (string, proto.WorkState, bool) {
		if m == "mac" && sid == "s1" {
			return aliasIx.ID, ruleWork, true
		}
		return "", proto.WorkState{}, false
	}) {
		t.Fatal("RuleUserWorkCardFor did not resolve canonical machine entry")
	}
	// Mismatched interactionID must not use the newer session entry; it falls back to localized headers.
	staleWakes := workIx(i18n.T(i18n.En, "assistant-agents_work.header_wakes"))
	staleWakes.MachineID, staleWakes.SessionID = "mac", "s1"
	if !RuleUserWorkCardFor(staleWakes, "mac", func(string, string) (string, proto.WorkState, bool) {
		return "other_card", closeoutWork, true
	}) {
		t.Fatal("RuleUserWorkCardFor should fall back to localized rule header when work entry ID does not match")
	}
	stalePlain := workIx("")
	stalePlain.MachineID, stalePlain.SessionID = "mac", "s1"
	if RuleUserWorkCardFor(stalePlain, "mac", func(string, string) (string, proto.WorkState, bool) {
		return "other_card", ruleWork, true
	}) {
		t.Fatal("RuleUserWorkCardFor must not treat a mismatched work entry as authoritative")
	}
	if AsksForInput(workIx(""), func(string) bool { return true }) {
		t.Fatal("statement work card with canned options should not ask for input")
	}
	if !AsksForInput(proto.Interaction{ToolName: assistantwire.WorkCardTool, Questions: []proto.Question{{Question: "Proceed?"}}}, func(string) bool { return true }) {
		t.Fatal("work card with question mark should ask for input")
	}
}
