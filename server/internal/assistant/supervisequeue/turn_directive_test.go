package supervisequeue

import (
	"encoding/json"
	"fmt"
	"maps"
	"testing"
	"time"

	"pgregory.net/rapid"
)

var (
	directiveDay = time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	agentA       = NewTurnAgent("box", "sess-a")
	agentB       = NewTurnAgent("box", "sess-b")
	wholeTask    = TurnAgent{}                   // a verdict, or anything of a task with one agent
	nobody       = ScopedTurnAgent(2, "box", "") // a signal without a session in a task with two agents
)

func directiveAt(seconds int) time.Time {
	return directiveDay.Add(time.Duration(seconds) * time.Second)
}

func TestScopedTurnAgent(t *testing.T) {
	for _, tc := range []struct {
		name    string
		agents  int
		session string
		want    TurnAgent
	}{
		{"the only agent stands for the whole task", 1, "sess-a", wholeTask},
		{"a task without a listed agent is the whole task", 0, "sess-a", wholeTask},
		{"and so does its signal without a session", 1, "", wholeTask},
		{"one of two is itself", 2, "sess-a", agentA},
		{"a signal without a session is nobody's", 2, "", TurnAgent{nobody: true}},
	} {
		if got := ScopedTurnAgent(tc.agents, "box", tc.session); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
	if NewTurnAgent("box", "").Known() || nobody.Known() || nobody == wholeTask || !agentA.Known() {
		t.Fatal("an agent is known by its session")
	}
}

// A directive to one agent moves that agent's cutoff and nobody else's; a signal nobody could place has the whole
// task's cutoff alone.
func TestTurnDirectiveCutoffIsByAgent(t *testing.T) {
	var whole map[string]time.Time
	var byAgent map[string]TurnDirectives
	if NoteTurnDirective(&whole, &byAgent, "", agentA, directiveAt(1)) || NoteTurnDirective(&whole, &byAgent, "todo", agentA, time.Time{}) {
		t.Fatal("a directive without a task or a time was recorded")
	}
	if !NoteTurnDirective(&whole, &byAgent, "todo", agentA, directiveAt(10)) {
		t.Fatal("the first directive to A was not recorded")
	}
	if NoteTurnDirective(&whole, &byAgent, "todo", agentA, directiveAt(10)) || NoteTurnDirective(&whole, &byAgent, "todo", agentA, directiveAt(5)) {
		t.Fatal("a directive no later than the kept one was recorded")
	}
	if whole != nil {
		t.Fatalf("a directive to one of the task's agents moved the whole task's cutoff: %v", whole)
	}
	cut := func(agent TurnAgent) time.Time { return TurnDirectiveCutoff(whole["todo"], byAgent["todo"], agent) }
	if got := cut(agentA); !got.Equal(directiveAt(10)) {
		t.Fatalf("A's cutoff = %v", got)
	}
	if got := cut(agentB); !got.IsZero() {
		t.Fatalf("a directive to A gave B a cutoff: %v", got)
	}
	if got := cut(nobody); !got.IsZero() {
		t.Fatalf("a directive to A gave a signal nobody could place a cutoff: %v", got)
	}
	if NoteTurnDirective(&whole, &byAgent, "todo", nobody, directiveAt(7)) {
		t.Fatal("a directive to nobody was kept")
	}
	if !NoteTurnDirective(&whole, &byAgent, "todo", wholeTask, directiveAt(7)) { // a verdict
		t.Fatal("the verdict was not recorded")
	}
	if got := cut(agentA); !got.Equal(directiveAt(10)) {
		t.Fatalf("an earlier verdict moved A's cutoff back: %v", got)
	}
	for _, agent := range []TurnAgent{agentB, nobody} {
		if got := cut(agent); !got.Equal(directiveAt(7)) {
			t.Fatalf("the verdict's cutoff for %+v = %v", agent, got)
		}
	}
	if got := cut(NewTurnAgent("other-box", "sess-a")); !got.Equal(directiveAt(7)) {
		t.Fatalf("the same session id on another computer got A's cutoff: %v", got)
	}
}

// What the ledger stored is pinned: the list of agents under agent_directives, and the handled mark's agent.
func TestTurnDirectivesStoredShape(t *testing.T) {
	d, _ := TurnDirectives{}.Noted(agentA, directiveAt(10))
	d, _ = d.Noted(agentB, directiveAt(20))
	before := d
	d, _ = d.Noted(agentA, directiveAt(30))
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	const want = `[{"machine":"box","session":"sess-a","at":"2026-12-29T10:00:30Z"},{"machine":"box","session":"sess-b","at":"2026-12-29T10:00:20Z"}]`
	if string(raw) != want {
		t.Fatalf("stored\n got %s\nwant %s", raw, want)
	}
	if got := before.At(agentA); !got.Equal(directiveAt(10)) {
		t.Fatalf("a later directive changed a copy taken before it: %v", got)
	}
	var back TurnDirectives
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !back.At(agentA).Equal(directiveAt(30)) || !back.At(agentB).Equal(directiveAt(20)) {
		t.Fatalf("read back %+v", back)
	}
	if raw, _ := json.Marshal(TurnDirectives{}); string(raw) != "[]" {
		t.Fatalf("none stored as %s", raw)
	}
	// An entry that names nobody is not a cutoff for everybody.
	if err := json.Unmarshal([]byte(`[{"machine":"box","session":"","at":"2026-12-29T10:00:30Z"},{"machine":"box","session":"sess-b"}]`), &back); err != nil {
		t.Fatal(err)
	}
	if !back.At(agentB).IsZero() || !back.At(nobody).IsZero() {
		t.Fatalf("entries without a session or a time were read as cutoffs: %+v", back)
	}

	mark := map[string]TurnHandledMark{}
	stop := NewTurnScoped("todo", "work-1", false, true, directiveAt(1), directiveAt(2)).Of(agentA)
	RecordTurnHandled(&mark, []TurnScoped{stop}, scopedSelf, directiveAt(3))
	raw, _ = json.Marshal(mark["todo"])
	const wantMark = `{"idle_key":"work-1","idle_at":"2026-12-29T10:00:01Z","handled_at":"2026-12-29T10:00:03Z","machine":"box","session":"sess-a"}`
	if string(raw) != wantMark {
		t.Fatalf("stored mark\n got %s\nwant %s", raw, wantMark)
	}
	var read TurnHandledMark
	if err := json.Unmarshal(raw, &read); err != nil || read != mark["todo"] {
		t.Fatalf("mark read back %+v (%v), want %+v", read, err, mark["todo"])
	}
}

// A handled mark is about one agent's turn: it makes that agent's late sibling one, and never another agent's nor a
// signal nobody could place. A mark kept before marks named their agent is read as it was, so the upgrade tells
// nothing twice; nobody's signal leaves no mark at all.
func TestTurnHandledMarkIsByAgent(t *testing.T) {
	stopOf := func(agent TurnAgent) TurnScoped {
		return NewTurnScoped("todo", "work-1", false, true, directiveAt(1), directiveAt(2)).Of(agent)
	}
	reportOf := func(agent TurnAgent, key string, at int) TurnScoped {
		return NewTurnScoped("todo", key, true, false, directiveAt(at), directiveAt(at)).Of(agent)
	}
	marks := map[string]TurnHandledMark{}
	RecordTurnHandled(&marks, []TurnScoped{stopOf(agentA)}, scopedSelf, directiveAt(5))
	for _, tc := range []struct {
		name  string
		agent TurnAgent
		want  bool
	}{
		{"the same agent's older report", agentA, true},
		{"another agent's older report", agentB, false},
		{"a report nobody could place", nobody, false},
		{"a report of the task once it has one agent", wholeTask, false},
	} {
		if got := marks["todo"].Suppresses(reportOf(tc.agent, "rep", 3)); got != tc.want {
			t.Errorf("%s: suppressed = %v, want %v", tc.name, got, tc.want)
		}
	}
	var legacy TurnHandledMark
	if err := json.Unmarshal([]byte(`{"idle_key":"work-1","idle_at":"2026-12-29T10:00:01Z","handled_at":"2026-12-29T10:00:05Z"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []TurnAgent{agentA, agentB, wholeTask} {
		if !legacy.Suppresses(reportOf(agent, "rep", 3)) {
			t.Errorf("a mark stored before marks named their agent no longer covers %+v: told twice by the upgrade", agent)
		}
	}
	if legacy.Suppresses(reportOf(nobody, "rep", 3)) {
		t.Error("a report nobody could place was taken for a late sibling")
	}
	// B's signal handled next: the mark is B's from then on, and what it kept of A's turn is gone with it.
	RecordTurnHandled(&marks, []TurnScoped{reportOf(agentB, "rep-b", 6)}, scopedSelf, directiveAt(7))
	if marks["todo"].Suppresses(stopOf(agentA)) {
		t.Error("B's handled report made A's stop a late sibling")
	}
	if marks["todo"].Suppresses(reportOf(agentA, "rep", 3)) {
		t.Error("A's stop, handled before B's report, still made A's report a late sibling under B's mark")
	}
	before := marks["todo"]
	if _, _, changed := RecordTurnHandled(&marks, []TurnScoped{stopOf(nobody)}, scopedSelf, directiveAt(9)); changed || marks["todo"] != before {
		t.Errorf("nobody's stop left a mark: %+v", marks["todo"])
	}
}

// What a directive retired was handled when the directive was given. Its bookkeeping gets here later, and a report
// the agent's next turn made in between is no late sibling of the stop: it is told (#48903).
func TestWhatADirectiveRetiredWasHandledAtItsCutoff(t *testing.T) {
	var byAgent TurnDirectives
	byAgent, _ = byAgent.Noted(agentA, directiveAt(10))
	stop := NewTurnScoped("todo", "work-1", false, true, directiveAt(1), directiveAt(2)).Of(agentA).Under(time.Time{}, byAgent)
	old := NewTurnScoped("todo", "rep-old", true, false, directiveAt(3), directiveAt(3)).Of(agentA).Under(time.Time{}, byAgent)
	marks := map[string]TurnHandledMark{}
	RecordTurnHandled(&marks, []TurnScoped{stop, old}, scopedSelf, directiveAt(20)) // the bookkeeping, ten seconds late
	between := NewTurnScoped("todo", "rep-new", true, false, directiveAt(15), directiveAt(15)).Of(agentA).Under(time.Time{}, byAgent)
	if between.Suppressed(marks["todo"]) {
		t.Errorf("a report made after the directive and before its bookkeeping was taken for a late sibling: %+v", marks["todo"])
	}
	late := NewTurnScoped("todo", "rep-late", true, false, directiveAt(4), directiveAt(4)).Of(agentA).Under(time.Time{}, byAgent)
	if !late.Suppressed(marks["todo"]) {
		t.Error("a report of the turn the directive dealt with was not suppressed")
	}
	// Without a directive the mark is made when its signals are told, as before.
	plain := map[string]TurnHandledMark{}
	RecordTurnHandled(&plain, []TurnScoped{stop.Under(time.Time{}, TurnDirectives{})}, scopedSelf, directiveAt(20))
	if !plain["todo"].Suppresses(between.Under(time.Time{}, TurnDirectives{})) {
		t.Error("a stop that was told no longer makes the older report of its turn a late sibling")
	}
}

// The rest of a queued message is gathered again only when something was struck from it.
func TestStruckRest(t *testing.T) {
	even := func(n int) bool { return n%2 == 0 }
	if got := StruckRest([]int{1, 2, 3, 4}, even); len(got) != 2 || got[0] != 1 || got[1] != 3 {
		t.Errorf("rest = %v, want what was not struck", got)
	}
	if got := StruckRest([]int{1, 3}, even); got != nil {
		t.Errorf("nothing was struck and the rest is %v: the message stays", got)
	}
	if got := StruckRest([]int{2, 4}, even); len(got) != 0 {
		t.Errorf("all was struck and the rest is %v", got)
	}
}

func TestTurnRetractionRetires(t *testing.T) {
	never := func() bool { t.Helper(); t.Fatal("kept was asked"); return false }
	stop := func(agent TurnAgent, at int) TurnScoped {
		return NewTurnScoped("todo", "work", false, true, directiveAt(at), directiveAt(at)).Of(agent)
	}
	report := func(agent TurnAgent, at int) TurnScoped {
		return NewTurnScoped("todo", "rep", true, false, directiveAt(at), directiveAt(at)).Of(agent)
	}
	other := NewTurnScoped("todo", "promise:1", false, false, directiveAt(1), directiveAt(1)).Of(agentA)
	toA, verdict := DirectiveRetraction(agentA, directiveAt(10)), DirectiveRetraction(wholeTask, directiveAt(10))
	if !toA.Directive() || StartRetraction(agentA).Directive() {
		t.Fatal("Directive")
	}
	for _, tc := range []struct {
		name           string
		r              TurnRetraction
		g              TurnScoped
		stop, followUp bool
		want           bool
	}{
		{"a directive retires its agent's earlier report", toA, report(agentA, 5), false, false, true},
		{"and its report of the same instant", toA, report(agentA, 10), false, false, true},
		{"not its later report", toA, report(agentA, 11), false, false, false},
		{"not another agent's earlier report", toA, report(agentB, 5), false, false, false},
		{"not a report nobody could place", toA, report(nobody, 5), false, false, false},
		{"a directive retires its agent's earlier stop", toA, stop(agentA, 5), true, false, true},
		{"not another agent's stop", toA, stop(agentB, 5), true, false, false},
		{"not a stop nobody could place", toA, stop(nobody, 5), true, false, false},
		{"not its agent's later stop", toA, stop(agentA, 11), true, false, false},
		{"not a follow-up stop", toA, stop(agentA, 5), true, true, false},
		{"not a signal that is neither", toA, other, false, false, false},
		{"a verdict retires every agent's earlier report", verdict, report(agentB, 5), false, false, true},
		{"and a stop nobody could place", verdict, stop(nobody, 5), true, false, true},
		{"not a later one", verdict, report(agentB, 11), false, false, false},
		{"a verdict without a time retires no report", DirectiveRetraction(wholeTask, time.Time{}), report(agentA, 5), false, false, false},
		{"a start retires its agent's stop", StartRetraction(agentA), stop(agentA, 5), true, false, true},
		{"and a stop nobody could place: the task works again", StartRetraction(agentA), stop(nobody, 5), true, false, true},
		{"and the stop of a task with one agent", StartRetraction(wholeTask), stop(wholeTask, 5), true, false, true},
		{"and any stop when nobody says who started", StartRetraction(wholeTask), stop(agentB, 5), true, false, true},
		{"and a follow-up stop", StartRetraction(agentA), stop(nobody, 5), true, true, true},
		{"not a stop known to be another agent's", StartRetraction(agentA), stop(agentB, 5), true, false, false},
		{"a start nobody could name retires every agent's stop", StartRetraction(nobody), stop(agentB, 5), true, false, true},
		{"a start leaves another agent's report", StartRetraction(agentA), report(agentB, 5), false, false, false},
		{"and a report nobody could place", StartRetraction(agentA), report(nobody, 5), false, false, false},
		{"and a signal that is neither", StartRetraction(agentA), other, false, false, false},
	} {
		if got := tc.r.Retires(tc.g, tc.stop, tc.followUp, never); got != tc.want {
			t.Errorf("%s: retires = %v, want %v", tc.name, got, tc.want)
		}
	}
	for _, kept := range []bool{true, false} {
		if got := StartRetraction(agentA).Retires(report(agentA, 5), false, false, func() bool { return kept }); got == kept {
			t.Errorf("a start retires its agent's report unless it is kept: kept %v, retires %v", kept, got)
		}
		if got := StartRetraction(nobody).Retires(report(agentA, 5), false, false, func() bool { return kept }); got == kept {
			t.Errorf("a start nobody could name retires any agent's report unless it is kept: kept %v, retires %v", kept, got)
		}
		if got := StartRetraction(wholeTask).Retires(report(agentB, 5), false, false, func() bool { return kept }); got == kept {
			t.Errorf("a start of the whole task retires any agent's report unless it is kept: kept %v, retires %v", kept, got)
		}
	}
}

func TestTurnEnded(t *testing.T) {
	for _, tc := range []struct {
		name      string
		turnAgent TurnAgent
		begun     bool
		at        int
		agent     TurnAgent
		want      bool
	}{
		{"the agent's own turn ended since", agentA, true, 6, agentA, true},
		{"at the same instant", agentA, true, 5, agentA, true},
		{"it ended before", agentA, true, 4, agentA, false},
		{"the ledger's turn is not past its start", agentA, false, 6, agentA, false},
		{"another agent's turn says nothing", agentB, true, 6, agentA, false},
		{"any turn counts for a report nobody could place", agentB, true, 6, nobody, true},
	} {
		if got := TurnEnded(tc.turnAgent, tc.begun, directiveAt(tc.at), tc.agent, directiveAt(5)); got != tc.want {
			t.Errorf("%s: ended = %v, want %v", tc.name, got, tc.want)
		}
	}
	if TurnEnded(agentA, true, directiveAt(6), agentA, time.Time{}) {
		t.Error("a turn ended since no time")
	}
}

// directiveEvent is one thing the property test below does to a task with two agents.
type directiveEvent struct {
	kind  string // "directive", "verdict", "restart"
	agent int    // 0: A, 1: B
	at    int
}

func (e directiveEvent) String() string { return fmt.Sprintf("%s(%d)@%d", e.kind, e.agent, e.at) }

// Whatever directives, verdicts and restarts a task with two agents sees, in whatever order, a signal is covered by
// the supervisor's directives exactly when a verdict, or a directive to its own agent, came at or after the turn it
// speaks of. The expected answer is computed from the list of events alone, never from what the ledger keeps.
func TestADirectiveCoversOnlyItsAgentsSignals(t *testing.T) {
	agents := []TurnAgent{agentA, agentB}
	rapid.Check(t, func(rt *rapid.T) {
		events := rapid.SliceOfN(rapid.Custom(func(rt *rapid.T) directiveEvent {
			return directiveEvent{
				kind:  rapid.SampledFrom([]string{"directive", "directive", "verdict", "restart"}).Draw(rt, "kind"),
				agent: rapid.IntRange(0, 1).Draw(rt, "agent"),
				at:    rapid.IntRange(1, 40).Draw(rt, "at"),
			}
		}), 0, 12).Draw(rt, "events")
		var whole map[string]time.Time
		var byAgent map[string]TurnDirectives
		for _, e := range events {
			switch e.kind {
			case "directive":
				NoteTurnDirective(&whole, &byAgent, "todo", agents[e.agent], directiveAt(e.at))
			case "verdict":
				NoteTurnDirective(&whole, &byAgent, "todo", wholeTask, directiveAt(e.at))
			case "restart": // what the ledger stored is all the next manager has
				raw, err := json.Marshal(struct {
					Whole   map[string]time.Time      `json:"directives,omitempty"`
					ByAgent map[string]TurnDirectives `json:"agent_directives,omitempty"`
				}{whole, byAgent})
				if err != nil {
					rt.Fatal(err)
				}
				whole, byAgent = nil, nil
				var doc struct {
					Whole   map[string]time.Time      `json:"directives,omitempty"`
					ByAgent map[string]TurnDirectives `json:"agent_directives,omitempty"`
				}
				if err := json.Unmarshal(raw, &doc); err != nil {
					rt.Fatal(err)
				}
				whole, byAgent = doc.Whole, doc.ByAgent
			}
		}
		turnAt := rapid.IntRange(0, 41).Draw(rt, "turnAt")
		who := rapid.IntRange(0, 2).Draw(rt, "who") // 2: a signal nobody could place
		report := rapid.Bool().Draw(rt, "report")
		signalAgent := nobody
		if who < 2 {
			signalAgent = agents[who]
		}
		want := false
		for _, e := range events {
			if e.at >= turnAt && (e.kind == "verdict" || e.kind == "directive" && who == e.agent) {
				want = true
			}
		}
		g := NewTurnScoped("todo", "key", report, !report, directiveAt(turnAt), directiveAt(turnAt)).Of(signalAgent)
		if got := g.Under(whole["todo"], byAgent["todo"]).Suppressed(TurnHandledMark{}); got != want {
			rt.Fatalf("after %v a signal of agent %d about the turn at %d: covered = %v, want %v", events, who, turnAt, got, want)
		}
		// The directive that arrives now retires what waits by the same rule.
		last := directiveEvent{kind: rapid.SampledFrom([]string{"directive", "verdict"}).Draw(rt, "lastKind"), agent: rapid.IntRange(0, 1).Draw(rt, "lastAgent"), at: rapid.IntRange(1, 40).Draw(rt, "lastAt")}
		r := DirectiveRetraction(wholeTask, directiveAt(last.at))
		if last.kind == "directive" {
			r = DirectiveRetraction(agents[last.agent], directiveAt(last.at))
		}
		wantRetired := turnAt <= last.at && (last.kind == "verdict" || who == last.agent)
		if got := r.Retires(g, !report, false, func() bool { rt.Fatal("kept was asked of a directive"); return false }); got != wantRetired {
			rt.Fatalf("%v retires a waiting signal of agent %d about the turn at %d: %v, want %v", last, who, turnAt, got, wantRetired)
		}
	})
}

// What was last accepted of a task's turn is kept by agent: an agent's signal is the late sibling of what was
// accepted of that agent, and of what is kept for the whole task (a marker from before, or of a task with one
// agent), never of what was accepted of another agent. Nobody's signal has no key and is nobody's sibling.
func TestTurnSiblingsAreByAgent(t *testing.T) {
	day := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	report := func(agent TurnAgent, at time.Time) TurnScoped {
		return NewTurnScoped("todo_1", "r", true, false, at, at).Of(agent)
	}
	stop := func(agent TurnAgent, at time.Time) TurnScoped {
		return NewTurnScoped("todo_1", "s", false, true, at, at).Of(agent)
	}
	type marker struct {
		kind string
		at   time.Time
	}
	keyA, keyB, keyTask := TurnSiblingKey("todo_1", agentA), TurnSiblingKey("todo_1", agentB), TurnSiblingKey("todo_1", wholeTask)
	if keyTask != `["turn-report-idle","todo_1"]` {
		t.Fatalf("the whole task's key is %s, want the one every stored marker has", keyTask)
	}
	if keyA == keyB || keyA == keyTask || keyB == keyTask || TurnSiblingKey("todo_1", nobody) != "" {
		t.Fatalf("keys: A %s, B %s, task %s, nobody %q", keyA, keyB, keyTask, TurnSiblingKey("todo_1", nobody))
	}
	if got := NewTurnScoped("todo_1", "k", false, false, day, day).Of(agentA).SiblingKey(); got != "" {
		t.Fatalf("a signal that is no report and no stop has the key %s", got)
	}
	for _, c := range []struct {
		name    string
		history map[string]marker
		g       TurnScoped
		kind    string
		want    bool
	}{
		{"A's earlier report after A's stop", map[string]marker{keyA: {"idle", day}}, report(agentA, day.Add(-time.Second)), "report", true},
		{"A's later report after A's stop", map[string]marker{keyA: {"idle", day}}, report(agentA, day.Add(time.Second)), "report", false},
		{"A's stop again after A's stop", map[string]marker{keyA: {"idle", day}}, stop(agentA, day), "idle", false},
		{"B's earlier report after A's stop", map[string]marker{keyA: {"idle", day}}, report(agentB, day.Add(-time.Second)), "report", false},
		{"B's earlier stop after A's report", map[string]marker{keyA: {"report", day}}, stop(agentB, day.Add(-time.Second)), "idle", false},
		{"B's earlier report after both of A's", map[string]marker{keyA: {"both", day}}, report(agentB, day.Add(-time.Second)), "report", false},
		{"A's earlier report after a stop kept for the whole task", map[string]marker{keyTask: {"idle", day}}, report(agentA, day.Add(-time.Second)), "report", true},
		{"the only agent's earlier report after its stop", map[string]marker{keyTask: {"idle", day}}, report(wholeTask, day.Add(-time.Second)), "report", true},
		{"the only agent's report: an agent's marker is not read", map[string]marker{keyA: {"idle", day}}, report(wholeTask, day.Add(-time.Second)), "report", false},
		{"nobody's earlier stop after A's report", map[string]marker{keyA: {"report", day}, keyTask: {"report", day}}, stop(nobody, day.Add(-time.Second)), "idle", false},
		{"nothing kept", nil, report(agentA, day), "report", false},
	} {
		said := func(key string) (string, time.Time) { return c.history[key].kind, c.history[key].at }
		if got := c.g.SiblingSaidIn(c.kind, said); got != c.want {
			t.Errorf("%s: late sibling %v, want %v", c.name, got, c.want)
		}
	}
}

func TestForgetTurnSiblings(t *testing.T) {
	history := map[string]int{
		TurnSiblingKey("todo_1", wholeTask): 1, TurnSiblingKey("todo_1", agentA): 2, TurnSiblingKey("todo_1", agentB): 3,
		TurnSiblingKey("todo_2", wholeTask): 4, TurnSiblingKey("todo_2", agentA): 5,
		`["todo_1","box","","sess-a","","report","blocked"]`: 6, `["turn-report-idle","todo_1","extra"]`: 7, "not a list": 8,
	}
	ForgetTurnSiblings(history, "todo_1")
	want := map[string]int{TurnSiblingKey("todo_2", wholeTask): 4, TurnSiblingKey("todo_2", agentA): 5,
		`["todo_1","box","","sess-a","","report","blocked"]`: 6, `["turn-report-idle","todo_1","extra"]`: 7, "not a list": 8}
	if !maps.Equal(history, want) {
		t.Fatalf("left %v, want %v", history, want)
	}
}

func TestForgetTurnSiblingByAgentAndTurn(t *testing.T) {
	type marker struct {
		kind string
		at   time.Time
	}
	read := func(m marker) (string, time.Time) { return m.kind, m.at }
	keyA := TurnSiblingKey("todo_1", agentA)
	keyB := TurnSiblingKey("todo_1", agentB)
	keyWhole := TurnSiblingKey("todo_1", wholeTask)
	keyOtherTask := TurnSiblingKey("todo_2", agentB)
	slotA := `["todo_1","box","","sess-a","","idle",""]`
	slotB := `["todo_1","box","","sess-b","","report","blocked"]`

	t1, t2 := directiveAt(10), directiveAt(20)
	// Multi-agent withdrawal: Agent A delivered, Agent B undelivered and withdrawn.
	// Only Agent B's sibling marker is released; Agent A's delivered marker, non-matching whole-task marker, other tasks and slots stay.
	history := map[string]marker{
		keyA:         {"idle", t1},
		keyB:         {"report", t1},
		keyWhole:     {"idle", t1},
		keyOtherTask: {"report", t1},
		slotA:        {"idle", t1},
		slotB:        {"report", t1},
	}
	withdrawnB := NewTurnScoped("todo_1", "rep-b", true, false, t1, t1).Of(agentB)
	if !ForgetTurnSibling(history, withdrawnB, read) {
		t.Fatal("Agent B's matching sibling marker was not released")
	}
	if _, exists := history[keyB]; exists {
		t.Fatal("Agent B's sibling marker remained after withdrawal")
	}
	if got, ok := history[keyA]; !ok || got != (marker{"idle", t1}) {
		t.Fatalf("Agent A's delivered sibling marker changed: %+v (%v)", got, ok)
	}
	if got, ok := history[keyWhole]; !ok || got != (marker{"idle", t1}) {
		t.Fatalf("non-matching whole-task sibling marker changed on known-agent withdrawal: %+v (%v)", got, ok)
	}
	if got, ok := history[keyOtherTask]; !ok || got != (marker{"report", t1}) {
		t.Fatalf("other task's sibling marker changed: %+v (%v)", got, ok)
	}
	if _, okA := history[slotA]; !okA {
		t.Fatal("Agent A's fingerprint slot was removed")
	}
	if _, okB := history[slotB]; !okB {
		t.Fatal("Agent B's fingerprint slot was removed by sibling helper")
	}
	// Agent A's late sibling report is still suppressed; Agent B's sibling is no longer suppressed.
	said := func(key string) (string, time.Time) { return history[key].kind, history[key].at }
	if !NewTurnScoped("todo_1", "late-a", true, false, t1.Add(-time.Second), t1.Add(-time.Second)).Of(agentA).SiblingSaidIn("report", said) {
		t.Error("Agent A's late sibling report was no longer suppressed after Agent B's withdrawal")
	}
	if NewTurnScoped("todo_1", "stop-b", false, true, t1, t1).Of(agentB).SiblingSaidIn("idle", said) {
		t.Error("Agent B's stop was still suppressed by a released marker")
	}

	// Single-agent / whole-task withdrawal clears the whole-task key cleanly so no stale blocker remains.
	single := map[string]marker{
		keyWhole:     {"report", t1},
		keyOtherTask: {"report", t1},
	}
	if !ForgetTurnSibling(single, NewTurnScoped("todo_1", "rep-1", true, false, t1, t1).Of(wholeTask), read) {
		t.Fatal("single-agent withdrawal did not release whole-task marker")
	}
	if _, exists := single[keyWhole]; exists {
		t.Fatal("single-agent whole-task marker remained after withdrawal")
	}
	if _, exists := single[keyOtherTask]; !exists {
		t.Fatal("single-agent withdrawal cleared another task's marker")
	}

	// Unattributed signal in a multi-agent task (nobody) touches no agent's marker and no whole-task marker.
	multiNoSource := map[string]marker{keyA: {"idle", t1}, keyB: {"report", t1}, keyWhole: {"idle", t1}}
	if ForgetTurnSibling(multiNoSource, NewTurnScoped("todo_1", "s", false, true, t1, t1).Of(nobody), read) || len(multiNoSource) != 3 {
		t.Fatalf("unattributed multi-agent withdrawal altered markers: %+v", multiNoSource)
	}

	// Non-turn-scoped signal touches nothing.
	nonScoped := map[string]marker{keyA: {"idle", t1}, keyWhole: {"idle", t1}}
	if ForgetTurnSibling(nonScoped, NewTurnScoped("todo_1", "k", false, false, t1, t1).Of(agentA), read) || len(nonScoped) != 2 {
		t.Fatalf("non-turn-scoped withdrawal altered markers: %+v", nonScoped)
	}

	// Same-agent multi-turn precision: newer turn (including newer independent both) preserved when older turn is
	// withdrawn; earlier turn (including earlier both) preserved when newer turn is withdrawn; opposite kind preserved;
	// matching turn/kind and exact-timestamp both markers released.
	for _, tc := range []struct {
		name       string
		stored     marker
		withdrawn  TurnScoped
		wantDelete bool
	}{
		{
			name:       "older turn withdrawn keeps newer delivered report",
			stored:     marker{"report", t2},
			withdrawn:  NewTurnScoped("todo_1", "r1", true, false, t1, t1).Of(agentB),
			wantDelete: false,
		},
		{
			name:       "older turn withdrawn keeps newer delivered stop",
			stored:     marker{"idle", t2},
			withdrawn:  NewTurnScoped("todo_1", "s1", false, true, t1, t1).Of(agentB),
			wantDelete: false,
		},
		{
			name:       "older turn withdrawn keeps newer delivered both",
			stored:     marker{"both", t2},
			withdrawn:  NewTurnScoped("todo_1", "r1", true, false, t1, t1).Of(agentB),
			wantDelete: false,
		},
		{
			name:       "older stop withdrawn keeps newer delivered both",
			stored:     marker{"both", t2},
			withdrawn:  NewTurnScoped("todo_1", "s1", false, true, t1, t1).Of(agentB),
			wantDelete: false,
		},
		{
			name:       "newer turn withdrawn keeps earlier delivered turn",
			stored:     marker{"report", t1},
			withdrawn:  NewTurnScoped("todo_1", "r2", true, false, t2, t2).Of(agentB),
			wantDelete: false,
		},
		{
			name:       "newer turn withdrawn keeps earlier delivered both",
			stored:     marker{"both", t1},
			withdrawn:  NewTurnScoped("todo_1", "r2", true, false, t2, t2).Of(agentB),
			wantDelete: false,
		},
		{
			name:       "newer stop withdrawn keeps earlier delivered both",
			stored:     marker{"both", t1},
			withdrawn:  NewTurnScoped("todo_1", "s2", false, true, t1, t2).Of(agentB),
			wantDelete: false,
		},
		{
			name:       "same turn report withdrawn keeps delivered stop",
			stored:     marker{"idle", t1},
			withdrawn:  NewTurnScoped("todo_1", "r1", true, false, t1, t1).Of(agentB),
			wantDelete: false,
		},
		{
			name:       "same turn stop withdrawn keeps delivered report",
			stored:     marker{"report", t1},
			withdrawn:  NewTurnScoped("todo_1", "s1", false, true, t1, t1).Of(agentB),
			wantDelete: false,
		},
		{
			name:       "same turn matching stop with later signal time releases marker",
			stored:     marker{"idle", t2},
			withdrawn:  NewTurnScoped("todo_1", "s1", false, true, t1, t2).Of(agentB),
			wantDelete: true,
		},
		{
			name:       "same turn matching batch both marker released by matching timestamp",
			stored:     marker{"both", t2},
			withdrawn:  NewTurnScoped("todo_1", "s1", false, true, t1, t2).Of(agentB),
			wantDelete: true,
		},
		{
			name:       "equal instant in non-UTC timezone still matches and releases",
			stored:     marker{"report", t1},
			withdrawn:  NewTurnScoped("todo_1", "r1", true, false, t1.In(time.FixedZone("UTC+8", 8*3600)), t1).Of(agentB),
			wantDelete: true,
		},
		{
			name:       "matching batch both marker in non-UTC timezone still releases",
			stored:     marker{"both", t1.In(time.FixedZone("UTC+8", 8*3600))},
			withdrawn:  NewTurnScoped("todo_1", "r1", true, false, t1, t1).Of(agentB),
			wantDelete: true,
		},
		{
			name:       "zero-time withdrawn signal clears matching kind to avoid stale blocker",
			stored:     marker{"report", t2},
			withdrawn:  NewTurnScoped("todo_1", "r0", true, false, time.Time{}, time.Time{}).Of(agentB),
			wantDelete: true,
		},
		{
			name:       "zero-time withdrawn signal still preserves opposite kind",
			stored:     marker{"idle", t2},
			withdrawn:  NewTurnScoped("todo_1", "r0", true, false, time.Time{}, time.Time{}).Of(agentB),
			wantDelete: false,
		},
		{
			name:       "legacy marker with empty kind and zero time releases cleanly",
			stored:     marker{"", time.Time{}},
			withdrawn:  NewTurnScoped("todo_1", "r1", true, false, t1, t1).Of(agentB),
			wantDelete: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := map[string]marker{keyA: {"idle", t1}, keyB: tc.stored}
			got := ForgetTurnSibling(h, tc.withdrawn, read)
			if got != tc.wantDelete {
				t.Fatalf("ForgetTurnSibling = %v, want %v", got, tc.wantDelete)
			}
			_, exists := h[keyB]
			if exists == tc.wantDelete {
				t.Fatalf("keyB exists = %v, want %v", exists, !tc.wantDelete)
			}
			if h[keyA] != (marker{"idle", t1}) {
				t.Fatalf("Agent A's marker was disturbed: %+v", h[keyA])
			}
		})
	}

	// Nil map and nil reader are safe no-ops.
	if ForgetTurnSibling[marker](nil, withdrawnB, read) {
		t.Fatal("nil history returned true")
	}
	if ForgetTurnSibling(map[string]marker{keyB: {"report", t1}}, withdrawnB, nil) {
		t.Fatal("nil reader returned true")
	}
}

// Withdrawing a known agent's notice also releases any matching legacy whole-task fallback marker that SiblingSaidIn
// continues to read, while keeping other agents' independent markers and non-matching whole-task turns intact.
func TestForgetTurnSiblingWholeTaskFallback(t *testing.T) {
	type marker struct {
		kind string
		at   time.Time
	}
	read := func(m marker) (string, time.Time) { return m.kind, m.at }
	otherMachineA := NewTurnAgent("other-box", "sess-a")
	keyA := TurnSiblingKey("todo_1", agentA)
	keyB := TurnSiblingKey("todo_1", agentB)
	keyOtherBox := TurnSiblingKey("todo_1", otherMachineA)
	keyWhole := TurnSiblingKey("todo_1", wholeTask)
	keyOtherTask := TurnSiblingKey("todo_2", wholeTask)
	t0, t1, t2 := directiveAt(5), directiveAt(10), directiveAt(20)

	// Legacy whole-task marker only (e.g., task grew from one agent to two before withdrawal): releasing Agent B's
	// withdrawn report clears the matching whole-task fallback while preserving Agent A and another machine's markers.
	legacyOnly := map[string]marker{
		keyWhole:     {"report", t1},
		keyA:         {"idle", t1},
		keyOtherBox:  {"report", t1},
		keyOtherTask: {"report", t1},
	}
	withdrawnB := NewTurnScoped("todo_1", "rep-b", true, false, t1, t1).Of(agentB)
	if !ForgetTurnSibling(legacyOnly, withdrawnB, read) {
		t.Fatal("matching legacy whole-task fallback marker was not released")
	}
	if _, exists := legacyOnly[keyWhole]; exists {
		t.Fatal("legacy whole-task fallback marker remained after withdrawal")
	}
	if got := legacyOnly[keyA]; got != (marker{"idle", t1}) {
		t.Fatalf("Agent A's marker was disturbed: %+v", got)
	}
	if got := legacyOnly[keyOtherBox]; got != (marker{"report", t1}) {
		t.Fatalf("other machine's marker was disturbed: %+v", got)
	}
	if got := legacyOnly[keyOtherTask]; got != (marker{"report", t1}) {
		t.Fatalf("other task's whole-task marker was disturbed: %+v", got)
	}
	said := func(key string) (string, time.Time) { return legacyOnly[key].kind, legacyOnly[key].at }
	if NewTurnScoped("todo_1", "stop-b", false, true, t1, t1).Of(agentB).SiblingSaidIn("idle", said) {
		t.Error("Agent B's stop remained suppressed after whole-task fallback release")
	}
	if !NewTurnScoped("todo_1", "late-a", true, false, t0, t0).Of(agentA).SiblingSaidIn("report", said) {
		t.Error("Agent A's late sibling report lost suppression after Agent B's fallback release")
	}

	// Both per-agent and legacy whole-task markers match: both are released without short-circuiting, while Agent A stays.
	bothPresent := map[string]marker{
		keyB:     {"report", t1},
		keyWhole: {"report", t1},
		keyA:     {"report", t1},
	}
	if !ForgetTurnSibling(bothPresent, withdrawnB, read) {
		t.Fatal("expected matching agent and whole-task markers to be released")
	}
	if _, exists := bothPresent[keyB]; exists {
		t.Fatal("Agent B's marker remained after withdrawal")
	}
	if _, exists := bothPresent[keyWhole]; exists {
		t.Fatal("matching whole-task fallback remained when per-agent key also matched")
	}
	if got := bothPresent[keyA]; got != (marker{"report", t1}) {
		t.Fatalf("Agent A's matching-kind marker was disturbed: %+v", got)
	}

	// Non-matching whole-task fallback entries (other turn or opposite kind) stay untouched.
	for _, tc := range []struct {
		name       string
		stored     marker
		wantDelete bool
	}{
		{"newer single-kind report on whole-task key stays", marker{"report", t2}, false},
		{"earlier single-kind report on whole-task key stays", marker{"report", t0}, false},
		{"earlier both marker on whole-task key stays", marker{"both", t0}, false},
		{"opposite single-kind marker on whole-task key stays", marker{"idle", t1}, false},
		{"newer independent both marker on whole-task key stays on single older withdrawal", marker{"both", t2}, false},
		{"matching both marker on whole-task key releases", marker{"both", t1}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := map[string]marker{keyWhole: tc.stored, keyA: {"idle", t1}}
			got := ForgetTurnSibling(h, withdrawnB, read)
			if got != tc.wantDelete {
				t.Fatalf("ForgetTurnSibling = %v, want %v", got, tc.wantDelete)
			}
			_, exists := h[keyWhole]
			if exists == tc.wantDelete {
				t.Fatalf("keyWhole exists = %v, want %v", exists, !tc.wantDelete)
			}
			if h[keyA] != (marker{"idle", t1}) {
				t.Fatalf("Agent A's marker was disturbed: %+v", h[keyA])
			}
		})
	}
}

// When BatchMark folds an earlier and later signal of opposite kinds into a "both" marker at the later timestamp,
// ForgetTurnSiblingBatch releases that aggregate marker using the withdrawn batch's maximum mark time (on both the
// agent's own key and any matching whole-task fallback), while strictly preserving any later independent batch's
// "both" marker and other agents' markers.
func TestForgetTurnSiblingBatchFoldedBoth(t *testing.T) {
	type marker struct {
		kind string
		at   time.Time
	}
	read := func(m marker) (string, time.Time) { return m.kind, m.at }
	keyA := TurnSiblingKey("todo_1", agentA)
	keyB := TurnSiblingKey("todo_1", agentB)
	keyWhole := TurnSiblingKey("todo_1", wholeTask)
	t1, t2, t3, now := directiveAt(10), directiveAt(25), directiveAt(40), directiveAt(50)

	// Earlier report + later stop folded into ("both", t2), then withdrawn together in either order:
	// the folded marker is released on both per-agent and legacy whole-task keys while Agent A stays intact.
	earlyReport := NewTurnScoped("todo_1", "rep-1", true, false, t1, t1).Of(agentB)
	lateStop := NewTurnScoped("todo_1", "stop-2", false, true, t1, t2).Of(agentB)
	k1, a1 := earlyReport.BatchMark("report", now, "", time.Time{}, false)
	k2, a2 := lateStop.BatchMark("idle", now, k1, a1, true)
	if k2 != "both" || !a2.Equal(t2) {
		t.Fatalf("BatchMark = (%q, %v), want (both, %v)", k2, a2, t2)
	}
	for _, tc := range []struct {
		name  string
		batch []TurnScoped
		key   string
	}{
		{"earlier report first on agent key", []TurnScoped{earlyReport, lateStop}, keyB},
		{"later stop first on agent key", []TurnScoped{lateStop, earlyReport}, keyB},
		{"earlier report first on legacy whole-task fallback", []TurnScoped{earlyReport, lateStop}, keyWhole},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := map[string]marker{keyA: {"both", t2}, tc.key: {k2, a2}}
			said := func(key string) (string, time.Time) { return h[key].kind, h[key].at }
			if !earlyReport.SiblingSaidIn("report", said) {
				t.Fatal("precondition: folded both marker should suppress earlier report before withdrawal")
			}
			if !ForgetTurnSiblingBatch(h, tc.batch, scopedSelf, read) {
				t.Fatal("withdrawing batch-folded both did not release marker")
			}
			if _, exists := h[tc.key]; exists {
				t.Fatalf("folded both marker on %q remained after batch withdrawal", tc.key)
			}
			if earlyReport.SiblingSaidIn("report", said) {
				t.Fatal("regathered earlier report remained suppressed after batch withdrawal")
			}
			if h[keyA] != (marker{"both", t2}) {
				t.Fatalf("Agent A's marker was disturbed: %+v", h[keyA])
			}
		})
	}

	// Earlier stop + later report folded into ("both", t2), then withdrawn together.
	earlyStop := NewTurnScoped("todo_1", "stop-1", false, true, t1, t1).Of(agentB)
	lateReport := NewTurnScoped("todo_1", "rep-2", true, false, t2, t2).Of(agentB)
	k1, a1 = earlyStop.BatchMark("idle", now, "", time.Time{}, false)
	k2, a2 = lateReport.BatchMark("report", now, k1, a1, true)
	if k2 != "both" || !a2.Equal(t2) {
		t.Fatalf("BatchMark = (%q, %v), want (both, %v)", k2, a2, t2)
	}
	h2 := map[string]marker{keyA: {"report", t2}, keyB: {k2, a2}}
	said2 := func(key string) (string, time.Time) { return h2[key].kind, h2[key].at }
	if !earlyStop.SiblingSaidIn("idle", said2) {
		t.Fatal("precondition: folded both marker should suppress earlier stop before withdrawal")
	}
	if !ForgetTurnSiblingBatch(h2, []TurnScoped{earlyStop, lateReport}, scopedSelf, read) {
		t.Fatal("withdrawing earlier stop + later report from batch-folded both did not release marker")
	}
	if _, exists := h2[keyB]; exists {
		t.Fatal("folded both marker remained after withdrawing batch")
	}
	if earlyStop.SiblingSaidIn("idle", said2) {
		t.Fatal("regathered earlier stop remained suppressed after withdrawal")
	}
	if h2[keyA] != (marker{"report", t2}) {
		t.Fatalf("Agent A's marker was disturbed: %+v", h2[keyA])
	}

	// Withdrawing an older turn or older batch strictly preserves a later independent delivered ("both", t3) marker
	// on both the agent key and the whole-task fallback key, and never leaks another agent's folded timestamp across keys.
	laterIndependent := map[string]marker{
		keyB:     {"both", t3},
		keyWhole: {"both", t3},
		keyA:     {"both", t2},
	}
	if ForgetTurnSiblingBatch(laterIndependent, []TurnScoped{earlyReport, lateStop}, scopedSelf, read) {
		t.Fatalf("withdrawing T1..T2 batch released later independent T3 both markers: %+v", laterIndependent)
	}
	if laterIndependent[keyB] != (marker{"both", t3}) || laterIndependent[keyWhole] != (marker{"both", t3}) || laterIndependent[keyA] != (marker{"both", t2}) {
		t.Fatalf("later independent markers were altered: %+v", laterIndependent)
	}

	// Single-signal withdrawal via ForgetTurnSiblingBatch also preserves a later independent ("both", t2) marker.
	singleOlder := map[string]marker{keyB: {"both", t2}, keyWhole: {"both", t2}}
	if ForgetTurnSiblingBatch(singleOlder, []TurnScoped{earlyReport}, scopedSelf, read) {
		t.Fatalf("single older withdrawal released later independent both markers: %+v", singleOlder)
	}
	if singleOlder[keyB] != (marker{"both", t2}) || singleOlder[keyWhole] != (marker{"both", t2}) {
		t.Fatalf("later independent markers were altered on single older withdrawal: %+v", singleOlder)
	}

	// Cross-agent isolation in a shared withdrawal batch: Agent B's later timestamp t2 must not leak into Agent A's key.
	agentAEarly := NewTurnScoped("todo_1", "rep-a1", true, false, t1, t1).Of(agentA)
	crossAgent := map[string]marker{
		keyA: {"both", t2}, // Agent A's later delivered independent batch at t2
		keyB: {"idle", t2}, // Agent B's withdrawn stop at t2
	}
	if !ForgetTurnSiblingBatch(crossAgent, []TurnScoped{agentAEarly, lateStop}, scopedSelf, read) {
		t.Fatal("Agent B's matching marker was not released")
	}
	if _, exists := crossAgent[keyB]; exists {
		t.Fatal("Agent B's matching marker remained")
	}
	if crossAgent[keyA] != (marker{"both", t2}) {
		t.Fatalf("Agent B's timestamp leaked into Agent A's later delivered both marker: %+v", crossAgent)
	}

	// Nil/empty inputs are safe no-ops.
	if ForgetTurnSiblingBatch[marker, TurnScoped](nil, []TurnScoped{earlyReport}, scopedSelf, read) {
		t.Fatal("nil history returned true")
	}
	if ForgetTurnSiblingBatch(map[string]marker{keyB: {"report", t1}}, nil, scopedSelf, read) {
		t.Fatal("empty list returned true")
	}
	if ForgetTurnSiblingBatch(map[string]marker{keyB: {"report", t1}}, []TurnScoped{earlyReport}, nil, read) {
		t.Fatal("nil scoped returned true")
	}
	if ForgetTurnSiblingBatch(map[string]marker{keyB: {"report", t1}}, []TurnScoped{earlyReport}, scopedSelf, nil) {
		t.Fatal("nil reader returned true")
	}
}

// Whatever combination of tasks, agents, turns, delivered markers and non-sibling entries sits in deduplication
// history, forgetting withdrawn signals affects only matching sibling keys (and matching whole-task fallback keys for
// known agents), never another task's, another agent's, an earlier turn's, a newer independent turn's (including a
// newer independent "both" marker), or a non-sibling slot's entry; and markers written by BatchMark—both single-signal
// and inBatch-folded across per-agent or legacy whole-task keys—are cleanly released when that batch is withdrawn.
func TestForgetTurnSiblingPreservesOtherAgentsAndTurns(t *testing.T) {
	type marker struct {
		kind string
		at   time.Time
	}
	read := func(m marker) (string, time.Time) { return m.kind, m.at }
	todos := []string{"todo_1", "todo_2"}
	agents := []TurnAgent{wholeTask, agentA, agentB, NewTurnAgent("other-box", "sess-a"), nobody}
	storedKinds := []string{"", "report", "idle", "both"}
	slotKey := `["todo_1","box","","sess-a","","report","blocked"]`

	rapid.Check(t, func(rt *rapid.T) {
		history := map[string]marker{
			slotKey: {"report", directiveAt(5)},
		}
		for _, todo := range todos {
			for _, ag := range agents {
				key := TurnSiblingKey(todo, ag)
				if key == "" || !rapid.Bool().Draw(rt, "present") {
					continue
				}
				k := rapid.SampledFrom(storedKinds).Draw(rt, "storedKind")
				sec := rapid.IntRange(0, 20).Draw(rt, "storedAt")
				at := time.Time{}
				if sec > 0 {
					at = directiveAt(sec)
				}
				history[key] = marker{kind: k, at: at}
			}
		}

		todo := rapid.SampledFrom(todos).Draw(rt, "withdrawTodo")
		ag := rapid.SampledFrom(agents).Draw(rt, "withdrawAgent")
		sigType := rapid.IntRange(0, 2).Draw(rt, "sigType") // 0: report, 1: idle, 2: non-scoped
		turnSec := rapid.IntRange(0, 20).Draw(rt, "turnAt")
		atSec := rapid.IntRange(0, 20).Draw(rt, "at")
		var turnAt, at time.Time
		if turnSec > 0 {
			turnAt = directiveAt(turnSec)
		}
		if atSec > 0 {
			at = directiveAt(atSec)
		}
		g := NewTurnScoped(todo, "k", sigType == 0, sigType == 1, turnAt, at).Of(ag)

		// Independent oracle for whether a signal matches a stored marker given an optional batch-folded timestamp.
		matches := func(seen marker, isReport bool, sigTurnAt, sigAt, batchAt time.Time) bool {
			wantKind := "idle"
			if isReport {
				wantKind = "report"
			}
			if seen.kind != "" && seen.kind != "both" && seen.kind != wantKind {
				return false
			}
			expectedAt := sigTurnAt
			if !isReport && sigAt.After(expectedAt) {
				expectedAt = sigAt
			}
			if expectedAt.IsZero() || seen.at.IsZero() {
				return true
			}
			if seen.kind == "both" {
				return seen.at.Equal(expectedAt) || (!batchAt.IsZero() && seen.at.Equal(batchAt))
			}
			return seen.at.Equal(expectedAt)
		}

		// 1. Single-signal ForgetTurnSibling oracle (strictly preserves later independent "both" markers).
		before := maps.Clone(history)
		deleted := ForgetTurnSibling(history, g, read)

		targetKeys := []string{}
		if sigType != 2 && !ag.nobody {
			targetKey := TurnSiblingKey(todo, ag)
			targetKeys = append(targetKeys, targetKey)
			if ag.Known() {
				if wholeKey := TurnSiblingKey(todo, wholeTask); wholeKey != "" && wholeKey != targetKey {
					targetKeys = append(targetKeys, wholeKey)
				}
			}
		}
		want := maps.Clone(before)
		wantDeleted := false
		for _, k := range targetKeys {
			if seen, ok := before[k]; ok && matches(seen, sigType == 0, turnAt, at, time.Time{}) {
				delete(want, k)
				wantDeleted = true
			}
		}
		if deleted != wantDeleted {
			rt.Fatalf("deleted = %v, want %v (g=%+v, targets=%v, before=%+v)", deleted, wantDeleted, g, targetKeys, before)
		}
		if !maps.Equal(history, want) {
			rt.Fatalf("history mismatch:\n got %+v\nwant %+v", history, want)
		}

		// 2. Arbitrary multi-signal ForgetTurnSiblingBatch oracle across mixed tasks, agents, kinds and timestamps.
		batchLen := rapid.IntRange(0, 4).Draw(rt, "batchLen")
		batch := make([]TurnScoped, batchLen)
		batchTypes := make([]int, batchLen)
		batchTurnAt := make([]time.Time, batchLen)
		batchAt := make([]time.Time, batchLen)
		batchAgents := make([]TurnAgent, batchLen)
		batchTodos := make([]string, batchLen)
		for i := range batch {
			bt := rapid.SampledFrom(todos).Draw(rt, "bTodo")
			ba := rapid.SampledFrom(agents).Draw(rt, "bAgent")
			bs := rapid.IntRange(0, 2).Draw(rt, "bSigType")
			bts := rapid.IntRange(0, 20).Draw(rt, "bTurnAt")
			bas := rapid.IntRange(0, 20).Draw(rt, "bAt")
			var tTurn, tAt time.Time
			if bts > 0 {
				tTurn = directiveAt(bts)
			}
			if bas > 0 {
				tAt = directiveAt(bas)
			}
			batchTodos[i], batchAgents[i], batchTypes[i], batchTurnAt[i], batchAt[i] = bt, ba, bs, tTurn, tAt
			batch[i] = NewTurnScoped(bt, fmt.Sprintf("b-%d", i), bs == 0, bs == 1, tTurn, tAt).Of(ba)
		}
		oracleFolded := map[string]time.Time{}
		for i := range batch {
			if batchTypes[i] == 2 || batchAgents[i].nobody {
				continue
			}
			expectedAt := batchTurnAt[i]
			if batchTypes[i] == 1 && batchAt[i].After(expectedAt) {
				expectedAt = batchAt[i]
			}
			if expectedAt.IsZero() {
				continue
			}
			k := TurnSiblingKey(batchTodos[i], batchAgents[i])
			if cur, ok := oracleFolded[k]; !ok || expectedAt.After(cur) {
				oracleFolded[k] = expectedAt
			}
			if batchAgents[i].Known() {
				if wk := TurnSiblingKey(batchTodos[i], wholeTask); wk != "" && wk != k {
					if cur, ok := oracleFolded[wk]; !ok || expectedAt.After(cur) {
						oracleFolded[wk] = expectedAt
					}
				}
			}
		}
		wantBatch := maps.Clone(before)
		wantBatchDeleted := false
		for i := range batch {
			if batchTypes[i] == 2 || batchAgents[i].nobody {
				continue
			}
			ks := []string{TurnSiblingKey(batchTodos[i], batchAgents[i])}
			if batchAgents[i].Known() {
				if wk := TurnSiblingKey(batchTodos[i], wholeTask); wk != "" && wk != ks[0] {
					ks = append(ks, wk)
				}
			}
			for _, k := range ks {
				if seen, ok := wantBatch[k]; ok && matches(seen, batchTypes[i] == 0, batchTurnAt[i], batchAt[i], oracleFolded[k]) {
					delete(wantBatch, k)
					wantBatchDeleted = true
				}
			}
		}
		gotBatch := maps.Clone(before)
		gotBatchDeleted := ForgetTurnSiblingBatch(gotBatch, batch, scopedSelf, read)
		if gotBatchDeleted != wantBatchDeleted {
			rt.Fatalf("batch deleted = %v, want %v (batch=%+v, before=%+v)", gotBatchDeleted, wantBatchDeleted, batch, before)
		}
		if !maps.Equal(gotBatch, wantBatch) {
			rt.Fatalf("batch history mismatch:\n got %+v\nwant %+v", gotBatch, wantBatch)
		}

		// 3. Roundtrip invariants for turn-scoped signals with a valid sibling key.
		if sigType != 2 && !ag.nobody {
			now := directiveAt(30)
			sigKind := "idle"
			if sigType == 0 {
				sigKind = "report"
			}
			targetKey := TurnSiblingKey(todo, ag)
			wholeKey := TurnSiblingKey(todo, wholeTask)

			// 3a. Single-signal BatchMark (inBatch == false) stored on either the agent's own key or legacy whole-task key.
			markKind, markAt := g.BatchMark(sigKind, now, "", time.Time{}, false)
			writeKey := targetKey
			if ag.Known() && rapid.Bool().Draw(rt, "legacyFallbackSingle") {
				writeKey = wholeKey
			}
			rtHistory := maps.Clone(before)
			delete(rtHistory, targetKey)
			delete(rtHistory, wholeKey)
			rtHistory[writeKey] = marker{kind: markKind, at: markAt}
			if !ForgetTurnSibling(rtHistory, g, read) {
				rt.Fatalf("single BatchMark (%s@%v) on %q was not released on withdrawal of %+v", markKind, markAt, writeKey, g)
			}
			if _, stillThere := rtHistory[writeKey]; stillThere {
				rt.Fatalf("written key %q still present after single roundtrip withdrawal", writeKey)
			}
			for k, v := range before {
				if k != targetKey && k != wholeKey && rtHistory[k] != v {
					rt.Fatalf("single roundtrip disturbed unrelated key %q: got %+v, want %+v", k, rtHistory[k], v)
				}
			}

			// 3b. Folded batch BatchMark (inBatch == true) combining g with a sibling of the opposite kind:
			// withdrawing the batch via ForgetTurnSiblingBatch in either order releases the folded "both" marker and
			// unblocks SiblingSaidIn without disturbing unrelated keys; and a strictly later independent "both" marker
			// is never deleted when both withdrawn members carry non-zero mark times.
			otherTurnSec := rapid.IntRange(0, 20).Draw(rt, "otherTurnAt")
			otherAtSec := rapid.IntRange(0, 20).Draw(rt, "otherAt")
			var otherTurnAt, otherAt time.Time
			if otherTurnSec > 0 {
				otherTurnAt = directiveAt(otherTurnSec)
			}
			if otherAtSec > 0 {
				otherAt = directiveAt(otherAtSec)
			}
			otherReport := sigType != 0
			otherKind := "idle"
			if otherReport {
				otherKind = "report"
			}
			other := NewTurnScoped(todo, "other", otherReport, !otherReport, otherTurnAt, otherAt).Of(ag)
			var batchKind string
			var batchMarkAt time.Time
			if rapid.Bool().Draw(rt, "gFirstInBatch") {
				k1, a1 := g.BatchMark(sigKind, now, "", time.Time{}, false)
				batchKind, batchMarkAt = other.BatchMark(otherKind, now, k1, a1, true)
			} else {
				k1, a1 := other.BatchMark(otherKind, now, "", time.Time{}, false)
				batchKind, batchMarkAt = g.BatchMark(sigKind, now, k1, a1, true)
			}
			batchHistory := maps.Clone(before)
			delete(batchHistory, targetKey)
			delete(batchHistory, wholeKey)
			batchWriteKey := targetKey
			if ag.Known() && rapid.Bool().Draw(rt, "legacyFallbackBatch") {
				batchWriteKey = wholeKey
			}
			batchHistory[batchWriteKey] = marker{kind: batchKind, at: batchMarkAt}
			withdrawOrder := []TurnScoped{g, other}
			if rapid.Bool().Draw(rt, "reverseWithdrawOrder") {
				withdrawOrder = []TurnScoped{other, g}
			}
			if !ForgetTurnSiblingBatch(batchHistory, withdrawOrder, scopedSelf, read) {
				rt.Fatalf("folded BatchMark (%s@%v) on %q was not released when withdrawing %+v", batchKind, batchMarkAt, batchWriteKey, withdrawOrder)
			}
			if _, stillThere := batchHistory[batchWriteKey]; stillThere {
				rt.Fatalf("folded batch key %q still present after withdrawal", batchWriteKey)
			}
			said := func(key string) (string, time.Time) { return batchHistory[key].kind, batchHistory[key].at }
			if g.SiblingSaidIn(sigKind, said) || other.SiblingSaidIn(otherKind, said) {
				rt.Fatalf("withdrawn batch signals still suppressed after releasing folded marker")
			}
			for k, v := range before {
				if k != targetKey && k != wholeKey && batchHistory[k] != v {
					rt.Fatalf("folded batch roundtrip disturbed unrelated key %q: got %+v, want %+v", k, batchHistory[k], v)
				}
			}
			if !g.markAt().IsZero() && !other.markAt().IsZero() {
				laterBoth := marker{kind: "both", at: laterOf(g.markAt(), other.markAt()).Add(time.Second)}
				laterHistory := map[string]marker{batchWriteKey: laterBoth}
				if ForgetTurnSiblingBatch(laterHistory, withdrawOrder, scopedSelf, read) || laterHistory[batchWriteKey] != laterBoth {
					rt.Fatalf("withdrawing older batch disturbed later independent both marker %+v: got %+v", laterBoth, laterHistory)
				}
			}

			// 3c. Same-kind folded batch (inBatch == true): withdrawing both members always clears the folded marker
			// and leaves unrelated keys untouched.
			sameOther := NewTurnScoped(todo, "same-other", sigType == 0, sigType == 1, otherTurnAt, otherAt).Of(ag)
			sk1, sa1 := g.BatchMark(sigKind, now, "", time.Time{}, false)
			sk2, sa2 := sameOther.BatchMark(sigKind, now, sk1, sa1, true)
			sameHistory := maps.Clone(before)
			delete(sameHistory, targetKey)
			delete(sameHistory, wholeKey)
			sameHistory[batchWriteKey] = marker{kind: sk2, at: sa2}
			if !ForgetTurnSiblingBatch(sameHistory, []TurnScoped{g, sameOther}, scopedSelf, read) {
				rt.Fatalf("same-kind folded batch (%s@%v) on %q was not released", sk2, sa2, batchWriteKey)
			}
			if _, stillThere := sameHistory[batchWriteKey]; stillThere {
				rt.Fatalf("same-kind folded batch key %q still present after withdrawing both members", batchWriteKey)
			}
			for k, v := range before {
				if k != targetKey && k != wholeKey && sameHistory[k] != v {
					rt.Fatalf("same-kind folded batch roundtrip disturbed unrelated key %q: got %+v, want %+v", k, sameHistory[k], v)
				}
			}
		}
	})
}

// Cutoff is what Under read for the signal's agent.
func TestTurnScopedCutoff(t *testing.T) {
	day := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	byAgent, _ := TurnDirectives{}.Noted(agentA, day.Add(time.Minute))
	g := NewTurnScoped("todo_1", "r", true, false, day, day)
	if got := g.Of(agentA).Under(day, byAgent).Cutoff(); !got.Equal(day.Add(time.Minute)) {
		t.Errorf("A's cutoff is %v, want its own", got)
	}
	if got := g.Of(agentB).Under(day, byAgent).Cutoff(); !got.Equal(day) {
		t.Errorf("B's cutoff is %v, want the whole task's", got)
	}
	if got := g.Of(agentA).Cutoff(); !got.IsZero() {
		t.Errorf("a signal not read under the ledger has the cutoff %v", got)
	}
}
