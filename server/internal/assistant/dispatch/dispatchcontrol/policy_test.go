package dispatchcontrol_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	dc "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol"
)

var policyNow = time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)

func policyOf(t *testing.T, raw string) dc.Policy {
	t.Helper()
	var p dc.Policy
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPolicyCheck(t *testing.T) {
	const patrol, side = `"rules":[{"conversation_class":"scheduled","deny":["task_plan"]}]`, `"rules":[{"conversation_class":"other","deny":["send_to_main"]}]`
	for _, tc := range []struct {
		name, policy string
		owner, ok    bool
	}{
		{"owner policy without expiry", `{` + patrol + `}`, true, true},
		{"extension policy must expire", `{` + patrol + `}`, false, false},
		{"expiry within the hour", `{"expires_at":"2026-07-01T12:30:00Z",` + side + `}`, false, true},
		{"extension expiry over the hour", `{"expires_at":"2026-07-01T14:00:00Z",` + side + `}`, false, false},
		{"owner expiry over the hour is allowed", `{"expires_at":"2026-07-01T14:00:00Z",` + side + `}`, true, true},
		{"expiry past", `{"expires_at":"2026-07-01T11:59:00Z",` + side + `}`, false, false},
		{"unknown class", `{"rules":[{"conversation_class":"side","deny":["task_plan"]}]}`, true, false},
		{"unknown action", `{"rules":[{"conversation_class":"main","deny":["delete_everything"]}]}`, true, false},
		{"empty deny", `{"rules":[{"conversation_class":"main"}]}`, true, false},
		{"duplicate class", `{"rules":[{"conversation_class":"main","deny":["task_plan"]},{"conversation_class":"main","deny":["agent_start"]}]}`, true, false},
		{"no rules", `{}`, true, false},
		{"longest message", `{"rules":[{"conversation_class":"main","deny":["task_plan"],"message":"` + strings.Repeat("字", 300) + `"}]}`, true, true},
		{"over-long message", `{"rules":[{"conversation_class":"main","deny":["task_plan"],"message":"` + strings.Repeat("字", 301) + `"}]}`, true, false},
	} {
		if err := policyOf(t, tc.policy).Check(tc.owner, policyNow); (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestPolicyLimitsOnlyTheClassesItNames(t *testing.T) {
	p := policyOf(t, `{"rules":[{"conversation_class":"scheduled","deny":["task_plan"],"message":"write it down"}]}`)
	if l := p.Limits(dc.ClassScheduled); !l.Any() || !l.Denies(dc.ActionTaskPlan) || l.Denies(dc.ActionAgentStart) || l.Note() != "write it down" {
		t.Fatalf("scheduled: %+v", l)
	}
	if l := p.Limits(dc.ClassMain); l.Any() || l.Denies(dc.ActionTaskPlan) || l.Note() != "" {
		t.Fatalf("main: %+v", l)
	}
}

func TestStoredPolicy(t *testing.T) {
	var s dc.PolicySettings
	const until = `{"dispatch_policy":{"rules":[{"conversation_class":"main","deny":["task_plan"]}],"expires_at":"2026-07-01T12:00:00Z"}}`
	if err := json.Unmarshal([]byte(until), &s); err != nil {
		t.Fatal(err)
	}
	if out, err := json.Marshal(s); err != nil || string(out) != until {
		t.Fatalf("round trip: %s %v", out, err)
	}
	if s.InForce(policyNow.Add(-time.Second)).Empty() || !s.InForce(policyNow).Empty() {
		t.Fatal("the policy holds until its expiry, not at it")
	}
	s.Apply(dc.PolicySettings{}) // a request that does not name the policy
	if s.InForce(time.Time{}).Empty() {
		t.Fatal("a request without the policy cleared it")
	}
	var clearing dc.PolicySettings
	if err := json.Unmarshal([]byte(`{"dispatch_policy":{"rules":[]}}`), &clearing); err != nil || clearing.Check(policyNow) != nil {
		t.Fatal("empty rules were refused", err)
	}
	s.Apply(clearing)
	if out, _ := json.Marshal(s); string(out) != `{}` {
		t.Fatalf("empty rules did not clear the policy: %s", out)
	}
	if out, _ := json.Marshal(s.InForce(policyNow)); string(out) != `{"rules":[]}` {
		t.Fatalf("no policy reads as %s", out)
	}
}
