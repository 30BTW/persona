package acceptance_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardburst"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Batch answers, fixed answers and rule suggestions all read NeverDefault, so the owner's setting that keeps priority and
// acceptance decisions waiting (assistant.direction_decisions_wait) must not add a reason here.
func TestNeverDefaultIsOnlyWhatCannotBeTakenBack(t *testing.T) {
	never := map[string]bool{cardburst.WhyIrreversible: true, cardburst.WhyVisible: true}
	for _, why := range append([]string{""}, cardburst.WhyOwners...) {
		if got := acceptance.NeverDefault(why); got != never[why] {
			t.Errorf("NeverDefault(%q) = %v", why, got)
		}
	}
}

// A decision without a deadline says it waits for the owner when the owner keeps ones like it waiting; one with a
// deadline says that on its deadline line.
func TestNeverTaken(t *testing.T) {
	at := time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)
	for _, c := range []struct {
		name               string
		ask                acceptance.Ask
		waits, sends, want bool
	}{
		{name: "taken at the ordinary time"},
		{name: "kept waiting", waits: true, want: true},
		{name: "kept waiting, with a deadline", ask: acceptance.Ask{Deadline: at}, waits: true},
		{name: "sends a message", sends: true, want: true},
		{name: "cannot be undone", ask: acceptance.Ask{WhyOwner: cardburst.WhyIrreversible}, want: true},
		{name: "already reminded", ask: acceptance.Ask{RaisedAt: at}, want: true},
		{name: "an outside decision without a default", ask: acceptance.Ask{OutsideID: "ext:1"}, want: true},
		{name: "an outside decision with a default", ask: acceptance.Ask{OutsideID: "ext:1", DefaultAllowed: true}},
	} {
		if got := c.ask.NeverTaken(c.waits, c.sends); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// Only a decision about priority or acceptance reads its handled deadline for its line; every other kind keeps the line
// it had before the setting.
func TestDeadlineTextOfAHandledDeadline(t *testing.T) {
	at := time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)
	a := acceptance.Ask{Deadline: at, DueAt: at.Add(time.Minute), Reversible: true}
	for _, direction := range []bool{true, false} {
		got := a.DeadlineText(i18n.En, time.UTC, at.Add(time.Hour), false, direction, false)
		if strings.Contains(got, "takes the recommendation") == direction {
			t.Errorf("about priority or acceptance %v: %q", direction, got)
		}
	}
}
