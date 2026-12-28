package sandbox

import "maps"

// Choices holds explicit owner decisions keyed by installation storage key.
type Choices map[string]bool

func (c Choices) Resolve(key string, defaultOn bool) (def, chosen, enabled bool) {
	on, ok := c[key]
	if !ok {
		return defaultOn, false, defaultOn
	}
	return defaultOn, true, on
}

func (c *Choices) Seed(key string) bool {
	if _, ok := (*c)[key]; ok {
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
