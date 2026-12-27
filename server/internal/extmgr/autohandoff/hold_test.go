package autohandoff_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/extmgr/autohandoff"
	"pgregory.net/rapid"
)

func drawFacts(rt *rapid.T) autohandoff.Facts {
	return autohandoff.Facts{
		OptedIn:        rapid.Bool().Draw(rt, "optedIn"),
		Saved:          rapid.Bool().Draw(rt, "saved"),
		Enabled:        rapid.Bool().Draw(rt, "enabled"),
		Finalized:      rapid.Bool().Draw(rt, "finalized"),
		BootstrapOK:    rapid.Bool().Draw(rt, "bootstrapOK"),
		NoPendingGrant: rapid.Bool().Draw(rt, "noPendingGrant"),
		NotSuperseded:  rapid.Bool().Draw(rt, "notSuperseded"),
		ModuleOn:       rapid.Bool().Draw(rt, "moduleOn"),
		NotReadOnly:    rapid.Bool().Draw(rt, "notReadOnly"),
	}
}

func ready() autohandoff.Facts {
	return autohandoff.Facts{
		OptedIn: true, Saved: true, Enabled: true, Finalized: true, BootstrapOK: true,
		NoPendingGrant: true, NotSuperseded: true, ModuleOn: true, NotReadOnly: true,
	}
}

// Every fact but Saved is necessary, and together they are enough: whether the owner ever changed the built-in does
// not decide the move.
func TestHoldIsTheConjunctionOfEveryOtherFact(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		f := drawFacts(rt)
		want := f.OptedIn && f.Enabled && f.Finalized && f.BootstrapOK && f.NoPendingGrant && f.NotSuperseded && f.ModuleOn && f.NotReadOnly
		if got := autohandoff.Hold(f); (got == "") != want {
			rt.Fatalf("hold = %q, want free %v for %+v", got, want, f)
		}
	})
}

// Each missing fact alone holds a built-in, saved or not, with the reason its owner reads.
func TestHoldNamesTheMissingFact(t *testing.T) {
	missing := map[string]struct {
		drop func(*autohandoff.Facts)
		want string
	}{
		"opt out":             {func(f *autohandoff.Facts) { f.OptedIn = false }, autohandoff.Manual},
		"disabled":            {func(f *autohandoff.Facts) { f.Enabled = false }, autohandoff.Disabled},
		"uninstalled shell":   {func(f *autohandoff.Facts) { f.Finalized = false }, autohandoff.NotSaved},
		"bootstrap failure":   {func(f *autohandoff.Facts) { f.BootstrapOK = false }, autohandoff.Blocked},
		"pending grant":       {func(f *autohandoff.Facts) { f.NoPendingGrant = false }, autohandoff.NeedsPermission},
		"superseded package":  {func(f *autohandoff.Facts) { f.NotSuperseded = false }, autohandoff.Blocked},
		"module switched off": {func(f *autohandoff.Facts) { f.ModuleOn = false }, autohandoff.ModuleOff},
		"read only":           {func(f *autohandoff.Facts) { f.NotReadOnly = false }, autohandoff.Blocked},
	}
	for name, tc := range missing {
		for _, saved := range []bool{true, false} {
			f := ready()
			f.Saved = saved
			tc.drop(&f)
			if got := autohandoff.Hold(f); got != tc.want {
				t.Errorf("%s, saved %v: hold = %q, want %q", name, saved, got, tc.want)
			}
		}
	}
}

// A built-in without a row goes ahead only when the store was read, has no row of it and keeps nothing an uninstall
// left. Whatever holds it is one of the reasons clients already know.
func TestHoldUnsaved(t *testing.T) {
	known := []string{"", autohandoff.Blocked, autohandoff.NotSaved}
	rapid.Check(t, func(rt *rapid.T) {
		conflict, retained := rapid.Bool().Draw(rt, "conflict"), rapid.Bool().Draw(rt, "retained")
		got := autohandoff.HoldUnsaved(conflict, retained)
		if (got == "") != (!conflict && !retained) || !slices.Contains(known, got) || conflict && got != autohandoff.Blocked {
			rt.Fatalf("hold = %q for conflict %v, retained %v", got, conflict, retained)
		}
	})
}

// A leftover row that is off is never taken over, whatever else is true; one that is on follows HoldUnsaved.
func TestHoldOrphan(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		on, conflict, retained := rapid.Bool().Draw(rt, "on"), rapid.Bool().Draw(rt, "conflict"), rapid.Bool().Draw(rt, "retained")
		got := autohandoff.HoldOrphan(on, conflict, retained)
		if (got == "") != (on && !conflict && !retained) || !on && got != autohandoff.Disabled {
			rt.Fatalf("hold = %q for on %v, conflict %v, retained %v", got, on, conflict, retained)
		}
	})
}
