package schedule

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeWaits answers for the owners of the cards and the questions.
type fakeWaits struct {
	cards       []string
	state       string // published for machine; "": none was
	at          time.Time
	machine     string // the only machine the state is published for; "": any
	managerOnly bool
	own         bool

	managerCards int
}

func (w fakeWaits) WaitFacts(machine, _ string) ([]string, string, time.Time, bool) {
	if w.state == "" || w.machine != "" && w.machine != machine {
		return slices.Clone(w.cards), "", time.Time{}, false
	}
	return slices.Clone(w.cards), w.state, w.at, true
}
func (w fakeWaits) ManagerCardsOf(string, string) (int, bool) { return w.managerCards, w.managerOnly }
func (w fakeWaits) OwnQuestionOut(string, string) bool        { return w.own }
func (w fakeWaits) wired() Option                             { return WithWaits(w, w, func() bool { return false }) }

func TestWaitKeyNamesOneWait(t *testing.T) {
	provisional := time.Date(2026, 12, 1, 8, 0, 1, 0, time.UTC)
	published := provisional.Add(time.Minute)
	restarted := published.Add(time.Hour)
	stateKey := func(state string, at time.Time) string { return "run|" + state + "@" + at.Format(time.RFC3339Nano) }
	for _, tc := range []struct {
		name       string
		waits      fakeWaits
		hub        bool // the hub keeps the fleet: a read already has a wire time
		machine    string
		state      string
		rowMachine string
		want       string
	}{
		{name: "cards in id order", waits: fakeWaits{cards: []string{"b", "a"}}, want: "run|a,b"},
		{name: "cards before the published state", waits: fakeWaits{cards: []string{"a"}, state: proto.StateNeedsYou, at: published}, want: "run|a"},
		{name: "before publication", want: ""},
		{name: "another state published", waits: fakeWaits{state: proto.StateWorking, at: published}, want: ""},
		{name: "published", waits: fakeWaits{state: proto.StateNeedsYou, at: published}, want: stateKey(proto.StateNeedsYou, published)},
		{name: "blocked, then blocked again after a restart", waits: fakeWaits{state: proto.StateNeedsYou, at: restarted}, want: stateKey(proto.StateNeedsYou, restarted)},
		{name: "published with no time", waits: fakeWaits{state: proto.StateNeedsYou}, want: stateKey(proto.StateNeedsYou, provisional)},
		{name: "the machine's canonical id", waits: fakeWaits{state: proto.StateNeedsYou, at: published, machine: "mac"}, machine: "old-mac", rowMachine: "mac", want: stateKey(proto.StateNeedsYou, published)},
		{name: "from the hub, none published here", hub: true, want: stateKey(proto.StateNeedsYou, provisional)},
		{name: "from the hub, by the id asked for", hub: true, waits: fakeWaits{state: proto.StateNeedsYou, at: published, machine: "old-mac"}, machine: "old-mac", rowMachine: "mac", want: stateKey(proto.StateNeedsYou, published)},
		{name: "every machine", machine: assistantwire.DeviceAll, want: stateKey(proto.StateNeedsYou, provisional)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			machine := tc.machine
			if machine == "" {
				machine = "mac"
			}
			row := proto.Session{MachineID: tc.rowMachine, SessionID: "run", State: proto.StateNeedsYou, StateSince: provisional}
			if got := WaitKey(tc.waits, !tc.hub, machine, "run", row); got != tc.want {
				t.Fatalf("key %q, want %q", got, tc.want)
			}
		})
	}
}

// One wait is pushed once; an answered card followed by another is told again, and a wait read before its state is
// published is not told yet.
func TestTellWaitingSkipOncePerWait(t *testing.T) {
	task := Task{ID: "rt", Title: "Check", Prompt: "check", Repeat: RepeatInterval, EveryMinutes: 30, Enabled: true, MachineID: "mac", RunMachineID: "mac", RunSessionID: "run"}
	sess := proto.Session{MachineID: "mac", SessionID: "run", Assistant: true, Status: proto.StatusDone, State: proto.StateNeedsYou, PendingInteractions: 1}
	c, h := newWaitingSkipHarness(t, task, sess, "", fakeWaits{})
	c.fleetLocal = func() bool { return true }
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	for i, step := range []struct {
		waits  fakeWaits
		pushes int
	}{
		{fakeWaits{}, 0},
		{fakeWaits{state: proto.StateNeedsYou, at: at}, 1},
		{fakeWaits{state: proto.StateNeedsYou, at: at}, 1},
		{fakeWaits{cards: []string{"one"}}, 2},
		{fakeWaits{cards: []string{"one"}, state: proto.StateNeedsYou, at: at}, 2},
		{fakeWaits{cards: []string{"two"}}, 3},
	} {
		c.cards = step.waits
		c.TellWaitingSkip(t.Context(), task, assistantwire.Device{ID: "mac", Name: "mac"})
		if got := h.pushCount(); got != step.pushes {
			t.Fatalf("step %d: %d pushes, want %d", i, got, step.pushes)
		}
	}
}
