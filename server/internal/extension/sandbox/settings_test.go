package sandbox

import (
	"testing"

	"pgregory.net/rapid"
)

func TestRequiredSandbox(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		defaultOn := rapid.Bool().Draw(rt, "default")
		required := rapid.Bool().Draw(rt, "required")
		on := rapid.Bool().Draw(rt, "choice")
		var settings Choices
		if settings.Seed("existing", required) == required || settings.Seed("existing", required) || settings["existing"] {
			rt.Fatal("wrong legacy choice for the installed program")
		}
		def, chosen, active := settings.Resolve("fresh", defaultOn, required)
		if def != (required || defaultOn) || chosen || active != def {
			rt.Fatal("unselected policy")
		}
		changed := settings.Change("fresh", &on)
		_, chosen, active = changed.Resolve("fresh", defaultOn, required)
		if !chosen || on != active {
			rt.Fatal("lost explicit choice")
		}
		if _, ok := settings["fresh"]; ok {
			rt.Fatal("changed the committed snapshot")
		}
	})
}

func TestSandboxExplicitChoice(t *testing.T) {
	const id = "test-sandbox"
	RequireInstalled(id)
	t.Cleanup(func() { delete(required, id) })
	disabled := false
	choices := Choices{}.Change("stored", &disabled)
	def, chosen, on := choices.Resolve("stored", false, Required(id))
	if !def || !chosen || on || CheckUnwrapped(id, true) == nil {
		t.Fatal("an explicit opt-out must block the required sandbox")
	}
	if _, chosen, on = choices.Change("stored", nil).Resolve("stored", false, Required(id)); chosen || !on {
		t.Fatal("resetting the owner choice did not restore isolation")
	}
	if CheckUnwrapped("other", true) != nil || CheckUnwrapped(id, false) != nil {
		t.Fatal("unrelated installations changed")
	}
}
