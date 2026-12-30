package sandbox

import (
	"maps"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Optional modules declare this at composition time, before any program
// starts. Only installed programs are subject to this requirement.
var required = map[string]bool{}

func RequireInstalled(id string) { required[id] = true }
func Required(id string) bool    { return required[id] }

// CheckUnwrapped rejects an opt-out only for an installed program that
// requires isolation. The built-in program has a separate launch policy.
func CheckUnwrapped(id string, installed bool) error {
	if installed && Required(id) {
		return i18n.Err("extension-status.sandbox_required")
	}
	return nil
}

// Choices holds explicit owner decisions keyed by installation storage key.
type Choices map[string]bool

func (c Choices) Resolve(key string, defaultOn, required bool) (def, chosen, enabled bool) {
	on, ok := c[key]
	def = required || defaultOn
	if !ok {
		return def, false, def
	}
	return def, true, on
}

func (c *Choices) Seed(key string, required bool) bool {
	if _, ok := (*c)[key]; ok || required {
		return false
	}
	if *c == nil {
		*c = Choices{}
	}
	(*c)[key] = false
	return true
}

func (c Choices) Change(key string, on *bool) Choices {
	next := maps.Clone(c)
	if on == nil {
		delete(next, key)
		return next
	}
	if next == nil {
		next = Choices{}
	}
	next[key] = *on
	return next
}
