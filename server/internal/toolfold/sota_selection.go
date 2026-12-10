package toolfold

import "slices"

// These reasons are shared by MCP admission and the settings projection.
const (
	SOTAReasonDefault  = "default"
	SOTAReasonRequired = "required"
	SOTAReasonPinned   = "pinned"
	SOTAReasonFolded   = "folded"
	SOTAReasonBudget   = "budget"
	SOTAReasonLocked   = "locked"
	SOTAReasonPromoted = "promoted"
)

var sotaRequired = []string{
	"ask_user", "notify_user", "task_list", "task_get", "agent_read", "supervision_finish",
}

// SOTACandidate is one permitted, portable definition and its loading policy.
type SOTACandidate struct {
	name      string
	bytes     int
	requested string
	locked    bool
}

func NewSOTACandidate(name string, weight int, requested string, locked bool) SOTACandidate {
	return SOTACandidate{name: name, bytes: weight, requested: requested, locked: locked}
}

// SOTAPlan describes one advertised surface. Eager includes the entries whose
// direct loading is selected without explicit discovery. Promoted names retain
// their fold-call fallback even when their original schemas are advertised.
type SOTAPlan struct {
	eager    map[string]bool
	reasons  map[string]string
	promoted []string
	capacity int
	used     int
	pinnable int
	meta     bool
}

func (p SOTAPlan) Eager(name string) bool    { return p.eager[name] }
func (p SOTAPlan) Reason(name string) string { return p.reasons[name] }
func (p SOTAPlan) PromotedNames() []string   { return slices.Clone(p.promoted) }
func (p SOTAPlan) BudgetBytes() int          { return p.capacity }
func (p SOTAPlan) UsedBytes() int            { return p.used }
func (p SOTAPlan) PinnableBytes() int        { return p.pinnable }
func (p SOTAPlan) HasMeta() bool             { return p.meta }

func newSOTAPlan(capacity, metaBytes int, candidates map[string]SOTACandidate) SOTAPlan {
	p := SOTAPlan{capacity: capacity, eager: make(map[string]bool), reasons: make(map[string]string, len(candidates))}
	if metaBytes <= capacity {
		p.meta, p.used = true, metaBytes
	}
	for name, c := range candidates {
		switch {
		case c.locked:
			p.reasons[name] = SOTAReasonLocked
		case c.requested == "folded" && !slices.Contains(sotaRequired, name):
			p.reasons[name] = SOTAReasonFolded
		default:
			p.reasons[name] = SOTAReasonDefault
		}
	}
	return p
}

func (p *SOTAPlan) admit(c SOTACandidate) bool {
	if !p.meta || c.bytes > p.capacity-p.used {
		return false
	}
	p.used += c.bytes
	return true
}

func (p *SOTAPlan) addEager(c SOTACandidate, reason string) {
	if c.name == "" || c.locked || p.eager[c.name] {
		return
	}
	if !p.admit(c) {
		p.reasons[c.name] = SOTAReasonBudget
		return
	}
	p.eager[c.name] = true
	p.reasons[c.name] = reason
}

// SOTADiscoveryBudget returns the full declared cap used for explicit discovery.
func SOTADiscoveryBudget(clientBytes int) int {
	if clientBytes > 0 {
		return clientBytes
	}
	return MainSOTABudget
}

// SelectMainSurface owns startup and expansion admission. Required entries take
// precedence over pins, then replaceable defaults use the remaining startup
// space. Discovery retains accepted required entries and pins and can displace
// the remaining startup defaults. No selection exceeds the negotiated budget.
func SelectMainSurface(candidates []SOTACandidate, clientBytes, metaBytes int, promotion []string) SOTAPlan {
	byName := make(map[string]SOTACandidate, len(candidates))
	var pinned []string
	for _, candidate := range candidates {
		if candidate.name == "" || candidate.bytes <= 0 || byName[candidate.name].name != "" {
			continue
		}
		byName[candidate.name] = candidate
		if candidate.requested == "pinned" && !candidate.locked {
			pinned = append(pinned, candidate.name)
		}
	}
	slices.Sort(pinned)
	startup := newSOTAPlan(SOTABudget(clientBytes), max(0, metaBytes), byName)
	for _, name := range sotaRequired {
		startup.addEager(byName[name], SOTAReasonRequired)
	}
	for _, name := range pinned {
		startup.addEager(byName[name], SOTAReasonPinned)
	}
	if startup.meta {
		startup.pinnable = startup.capacity - startup.used
	}
	for _, name := range sotaCore {
		if candidate := byName[name]; candidate.requested == "" || candidate.requested == "default" {
			startup.addEager(candidate, SOTAReasonDefault)
		}
	}
	if len(promotion) == 0 || !startup.meta {
		return startup
	}
	return expandMainSurface(startup, byName, pinned, SOTADiscoveryBudget(clientBytes), max(0, metaBytes), promotion)
}

func expandMainSurface(startup SOTAPlan, candidates map[string]SOTACandidate, pinned []string, capacity, metaBytes int, promotion []string) SOTAPlan {
	plan := newSOTAPlan(capacity, metaBytes, candidates)
	for _, name := range append(slices.Clone(sotaRequired), pinned...) {
		if startup.Eager(name) {
			plan.addEager(candidates[name], startup.Reason(name))
		}
	}
	seen := make(map[string]bool, len(promotion))
	for _, name := range promotion {
		candidate, exists := candidates[name]
		if !exists || plan.Eager(name) || seen[name] || !plan.admit(candidate) {
			continue
		}
		seen[name] = true
		plan.promoted = append(plan.promoted, name)
		plan.reasons[name] = SOTAReasonPromoted
	}
	if len(plan.promoted) == 0 {
		return startup
	}
	for _, name := range sotaCore {
		if startup.Eager(name) && !seen[name] {
			plan.addEager(candidates[name], startup.Reason(name))
		}
	}
	return plan
}
