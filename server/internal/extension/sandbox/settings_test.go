package sandbox

import (
	"testing"

	"pgregory.net/rapid"
)

func TestSandboxChoices(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		defaultOn := rapid.Bool().Draw(rt, "default")
		on := rapid.Bool().Draw(rt, "choice")
		var settings Choices
		if !settings.Seed("existing") || settings.Seed("existing") || settings["existing"] {
			rt.Fatal("legacy sandbox choice was not seeded exactly once")
		}
		def, chosen, active := settings.Resolve("fresh", defaultOn)
		if def != defaultOn || chosen || active != def {
			rt.Fatal("unselected policy")
		}
		changed := settings.Change("fresh", &on)
		_, chosen, active = changed.Resolve("fresh", defaultOn)
		if !chosen || on != active {
			rt.Fatal("lost explicit choice")
		}
		if _, ok := settings["fresh"]; ok {
			rt.Fatal("changed the committed snapshot")
		}
	})
}
