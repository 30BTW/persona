package dispatchcontrol

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// Actions a rule can deny.
const (
	ActionTaskPlan          = "task_plan"
	ActionAgentStart        = "agent_start"
	ActionStartConversation = "start_conversation"
	ActionSendToMain        = "send_to_main"
	ActionSendToLeader      = "send_to_leader"
)

const (
	policyMaxRules        = 10
	policyMaxMessageRunes = 300
	policyMaxExpiry       = time.Hour
)

// Classes lists the conversation classes.
func Classes() []string {
	return []string{ClassMain, ClassLeader, ClassBackgroundSupervisor, ClassScheduled, ClassOther}
}

func policyActions() []string {
	return []string{ActionTaskPlan, ActionAgentStart, ActionStartConversation, ActionSendToMain, ActionSendToLeader}
}

// Policy says which conversation classes may not hand out work. Its expiry is optional for the owner's own setting; one
// an extension writes must expire within an hour, so a stopped or uninstalled extension leaves nothing enforced. An
// expired policy is no policy.
type Policy struct{ v policyRow }

type policyRow struct {
	Rules     []policyRule `json:"rules"`
	ExpiresAt *time.Time   `json:"expires_at,omitempty"`
}

type policyRule struct {
	ConversationClass string   `json:"conversation_class"`
	Deny              []string `json:"deny"`
	Message           string   `json:"message,omitempty"`
}

func (p Policy) MarshalJSON() ([]byte, error)     { return json.Marshal(p.v) }
func (p *Policy) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &p.v) }

// NoPolicy is what a reader is told when none is in force: an empty rule list.
func NoPolicy() Policy { return Policy{v: policyRow{Rules: []policyRule{}}} }

// Empty reports whether p has no rule. Writing an empty policy clears the stored one.
func (p Policy) Empty() bool { return len(p.v.Rules) == 0 }

// Check refuses a malformed policy. allowNoExpiry is true for the owner's own write.
func (p Policy) Check(allowNoExpiry bool, now time.Time) error {
	return ValidateRules(len(p.v.Rules), func(i int) (string, []string, string) {
		r := p.v.Rules[i]
		return r.ConversationClass, r.Deny, r.Message
	}, p.v.ExpiresAt, allowNoExpiry, now, Classes(), policyActions(), policyMaxRules, policyMaxMessageRunes, policyMaxExpiry)
}

// Limit is what the policy says about one conversation class. The zero Limit limits nothing.
type Limit struct{ rule *policyRule }

// Limits returns the limit of class.
func (p Policy) Limits(class string) Limit {
	for i := range p.v.Rules {
		if p.v.Rules[i].ConversationClass == class {
			return Limit{rule: &p.v.Rules[i]}
		}
	}
	return Limit{}
}

// Any reports whether the class is limited at all.
func (l Limit) Any() bool { return l.rule != nil }

// Denies reports whether the class may not take action.
func (l Limit) Denies(action string) bool {
	return l.rule != nil && slices.Contains(l.rule.Deny, action)
}

// Note is shown to the model after the refusal, for example where findings should be written instead.
func (l Limit) Note() string {
	if l.rule == nil {
		return ""
	}
	return l.rule.Message
}

// PolicySettings is the stored policy: a segment of the flat assistant profile.
type PolicySettings struct{ v storedPolicy }

// storedPolicy is the persisted shape. It stays unnamed (an alias), so a decode error names only the member.
type storedPolicy = struct {
	DispatchPolicy *Policy `json:"dispatch_policy,omitempty"`
}

var _ settingshape.Segment = (*PolicySettings)(nil)

func (s PolicySettings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *PolicySettings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*PolicySettings) SegmentKeys() []string             { return settingshape.Keys[storedPolicy]() }

// InForce is the policy in force at now, NoPolicy when there is none.
func (s PolicySettings) InForce(now time.Time) Policy {
	p := s.v.DispatchPolicy
	if p == nil || p.Empty() || p.v.ExpiresAt != nil && !p.v.ExpiresAt.After(now) {
		return NoPolicy()
	}
	return *p
}

// Check refuses a settings request with a malformed policy. An empty one asks to clear it.
func (s PolicySettings) Check(now time.Time) error {
	if s.v.DispatchPolicy == nil || s.v.DispatchPolicy.Empty() {
		return nil
	}
	return s.v.DispatchPolicy.Check(true, now)
}

// Save stores p; an empty one clears the stored policy.
func (s *PolicySettings) Save(p Policy) {
	s.v.DispatchPolicy = nil
	if !p.Empty() {
		s.v.DispatchPolicy = &p
	}
}

// Apply saves the policy a settings request carries.
func (s *PolicySettings) Apply(patch PolicySettings) {
	if patch.v.DispatchPolicy != nil {
		s.Save(*patch.v.DispatchPolicy)
	}
}
