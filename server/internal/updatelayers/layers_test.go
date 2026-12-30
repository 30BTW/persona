package updatelayers

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

var t0 = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func mgr(id string, online bool, s *assistantwire.SwitchStatus) ManagerInput {
	return NewManagerInput(id, "name-"+id, online, s)
}

// hubIn is the hub's own update in state, with optional conversation-turn refs
// and no versions or degradations.
func hubIn(state string, busy ...assistantwire.SwitchRef) HubInput {
	var blockers []assistantwire.SwitchBlock
	if len(busy) > 0 {
		blockers = []assistantwire.SwitchBlock{{Code: "conversation_turn", Count: len(busy), Refs: busy}}
	}
	return NewHubInput(state, assistantwire.SwitchVersion{}, assistantwire.SwitchVersion{}, blockers, nil)
}

func find(t *testing.T, l assistantwire.UpdateLayers, id string) assistantwire.UpdateLayer {
	t.Helper()
	it, ok := Find(l, id)
	if !ok {
		t.Fatalf("no item %q in %+v", id, l.Items)
	}
	return it
}

func TestBuildMergesThreeLayersInOrder(t *testing.T) {
	sw := &assistantwire.SwitchStatus{State: assistantwire.SwitchWaiting, Since: t0,
		Target:   assistantwire.SwitchVersion{Version: "2.0", Build: 20},
		Blockers: []assistantwire.SwitchBlock{{Code: "voice_call", Count: 1}}, Degraded: []string{"voice_deferred"}}
	l := Build(t0, "ep", 1, assistantwire.SwitchVersion{Version: "2.0", Build: 20},
		hubIn("idle"),
		[]ManagerInput{mgr("b", true, sw), mgr("a", true, nil)},
		[]NodeInput{NewNodeInput("n2", "", "transferring", 0), NewNodeInput("n1", "", "", 2)})
	var order []string
	for _, it := range l.Items {
		order = append(order, it.Layer+"/"+string(it.ID))
	}
	want := "hub/hub manager/a manager/b node/n1 node/n2"
	if strings.Join(order, " ") != want {
		t.Fatalf("order = %v, want %s", order, want)
	}
	if got := find(t, l, "b"); got.State != StateWaiting || got.To.Build != 20 || len(got.Degraded) != 1 {
		t.Fatalf("manager b = %+v", got)
	}
	if got := find(t, l, "n1"); got.State != StateNotNeeded || len(got.Blockers) != 1 || got.Blockers[0].Code != "legacy_runners" {
		t.Fatalf("node n1 = %+v", got)
	}
	if got := find(t, l, "n2"); got.State != StatePreparing {
		t.Fatalf("node n2 = %+v", got)
	}
	if l.Overall != StateWaiting {
		t.Fatalf("overall = %s, want waiting (the most severe item)", l.Overall)
	}
}

func TestMissingSwitchDegradesToNotNeededWithCode(t *testing.T) {
	l := Build(t0, "ep", 1, assistantwire.SwitchVersion{}, hubIn("idle"), []ManagerInput{mgr("old", true, nil)}, nil)
	it := find(t, l, "old")
	if it.State != StateNotNeeded || it.Error == nil || it.Error.Code != "no_switch_report" {
		t.Fatalf("online manager without a switch object = %+v", it)
	}
}

func TestOfflineManagerIsBlocked(t *testing.T) {
	l := Build(t0, "ep", 1, assistantwire.SwitchVersion{}, hubIn("idle"), []ManagerInput{mgr("gone", false, nil)}, nil)
	it := find(t, l, "gone")
	if it.State != StateBlocked || it.Error == nil || it.Error.Code != "offline" || it.Blockers[0].Code != "other" {
		t.Fatalf("offline manager = %+v", it)
	}
	if l.Overall != StateBlocked {
		t.Fatalf("overall = %s", l.Overall)
	}
}

func TestUnknownStatesAreBlockedNotGuessed(t *testing.T) {
	sw := &assistantwire.SwitchStatus{State: "warp_drive"}
	l := Build(t0, "ep", 1, assistantwire.SwitchVersion{}, hubIn("mystery"),
		[]ManagerInput{mgr("m", true, sw)}, []NodeInput{NewNodeInput("n", "", "levitating", 0)})
	for _, id := range []string{HubID, "m", "n"} {
		if it := find(t, l, id); it.State != StateBlocked || it.Blockers[0].Code != "other" {
			t.Fatalf("%s = %+v, want blocked with an other blocker", id, it)
		}
	}
}

func TestHubBlockersKeepCodesAndNodeRowsHaveNoConversationRef(t *testing.T) {
	blockers := []assistantwire.SwitchBlock{
		{Code: "conversation_turn", Count: 1, Refs: []assistantwire.SwitchRef{{Kind: "conversation", ID: "c1"}}},
		{Code: "conversation_needs_you", Count: 1, Refs: []assistantwire.SwitchRef{{Kind: "conversation", ID: "c2"}}},
		// The stable node refusal is not a §11 code; the closed set renders it as other.
		{Code: "device_offline", Count: 1},
	}
	in := NewHubInput("waiting_idle", assistantwire.SwitchVersion{}, assistantwire.SwitchVersion{}, blockers, nil)
	it := find(t, Build(t0, "ep", 1, assistantwire.SwitchVersion{}, in, nil, nil), HubID)
	if len(it.Blockers) != 3 {
		t.Fatalf("hub blockers = %+v", it.Blockers)
	}
	for i, want := range []string{"conversation_turn", "conversation_needs_you", "other"} {
		if b := it.Blockers[i]; b.Code != want || b.Count != 1 {
			t.Fatalf("block %d = %+v, want %s", i, b, want)
		}
	}
	if refs := it.Blockers[2].Refs; len(refs) != 0 {
		t.Fatalf("node-level refusal fabricated refs: %+v", refs)
	}
}

func TestUnknownCodesAndDegradationsAreDropped(t *testing.T) {
	sw := &assistantwire.SwitchStatus{State: assistantwire.SwitchPending,
		Blockers: []assistantwire.SwitchBlock{{Code: "new_future_code", Count: 3}},
		Degraded: []string{"voice_cut", "not_a_code", "voice_cut"}}
	it := find(t, Build(t0, "ep", 1, assistantwire.SwitchVersion{}, hubIn("idle"), []ManagerInput{mgr("m", true, sw)}, nil), "m")
	if it.Blockers[0].Code != "other" || it.Blockers[0].Count != 3 {
		t.Fatalf("blocker = %+v", it.Blockers)
	}
	if len(it.Degraded) != 1 || it.Degraded[0] != "voice_cut" {
		t.Fatalf("degraded = %v", it.Degraded)
	}
}

func TestRedactedHasNoTitlesOrRefs(t *testing.T) {
	sw := &assistantwire.SwitchStatus{State: assistantwire.SwitchWaiting,
		Blockers: []assistantwire.SwitchBlock{{Code: "conversation_turn", Count: 2, Refs: []assistantwire.SwitchRef{
			{Kind: "conversation", ID: "conv-1", Title: "SECRET-TITLE"}}}}}
	l := Build(t0, "ep", 1, assistantwire.SwitchVersion{}, hubIn("idle", assistantwire.SwitchRef{Kind: "conversation", ID: "hubconv", Title: "HUB-SECRET"}),
		[]ManagerInput{mgr("m", true, sw)}, nil)
	b, err := json.Marshal(Redact(l))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"SECRET-TITLE", "HUB-SECRET", "conv-1", "hubconv", `"refs"`, `"title"`} {
		if strings.Contains(string(b), secret) {
			t.Fatalf("redacted projection leaks %q: %s", secret, b)
		}
	}
	if !strings.Contains(string(b), `"count":2`) {
		t.Fatalf("counts missing: %s", b)
	}
	full, _ := json.Marshal(l)
	if !strings.Contains(string(full), "SECRET-TITLE") || !strings.Contains(string(full), "HUB-SECRET") {
		t.Fatalf("the detail lost its titles: %s", full)
	}
}

func TestRefsAreCappedAtFive(t *testing.T) {
	var refs []assistantwire.SwitchRef
	for i := 0; i < 9; i++ {
		refs = append(refs, assistantwire.SwitchRef{Kind: "conversation", ID: "c"})
	}
	sw := &assistantwire.SwitchStatus{State: assistantwire.SwitchWaiting,
		Blockers: []assistantwire.SwitchBlock{{Code: "conversation_turn", Count: 9, Refs: refs}}}
	it := find(t, Build(t0, "ep", 1, assistantwire.SwitchVersion{}, hubIn("idle"), []ManagerInput{mgr("m", true, sw)}, nil), "m")
	if len(it.Blockers[0].Refs) != 5 || it.Blockers[0].Count != 9 {
		t.Fatalf("refs = %d, count = %d", len(it.Blockers[0].Refs), it.Blockers[0].Count)
	}
}

func TestRedactSwitchKeepsCodesAndCounts(t *testing.T) {
	r := RedactSwitch(assistantwire.SwitchStatus{State: assistantwire.SwitchDraining,
		Blockers: []assistantwire.SwitchBlock{{Code: "hub_request", Count: 4, Refs: []assistantwire.SwitchRef{{ID: "x", Title: "T"}}}}})
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), "\"T\"") || strings.Contains(string(b), `"x"`) || !strings.Contains(string(b), `"count":4`) {
		t.Fatalf("RedactSwitch = %s", b)
	}
}

func TestEqualIgnoresGeneratedAtAndRevision(t *testing.T) {
	a := Build(t0, "ep", 1, assistantwire.SwitchVersion{}, hubIn("idle"), nil, nil)
	b := Build(t0.Add(time.Minute), "ep", 7, assistantwire.SwitchVersion{}, hubIn("idle"), nil, nil)
	if !Equal(a, b) {
		t.Fatal("same status at another time is not equal")
	}
	c := Build(t0, "ep", 1, assistantwire.SwitchVersion{}, hubIn("failed"), nil, nil)
	if Equal(a, c) {
		t.Fatal("a changed hub state is equal")
	}
}

func TestStampKeepsSinceUntilStateChanges(t *testing.T) {
	var s Since
	items := []assistantwire.UpdateLayer{{Layer: LayerHub, ID: HubID, State: StatePreparing}}
	s.Stamp(items, t0)
	if !items[0].Since.Equal(t0) {
		t.Fatalf("first since = %v", items[0].Since)
	}
	items = []assistantwire.UpdateLayer{{Layer: LayerHub, ID: HubID, State: StatePreparing}}
	s.Stamp(items, t0.Add(time.Minute))
	if !items[0].Since.Equal(t0) {
		t.Fatalf("since moved without a state change: %v", items[0].Since)
	}
	items = []assistantwire.UpdateLayer{{Layer: LayerHub, ID: HubID, State: StateSwitching}}
	s.Stamp(items, t0.Add(2*time.Minute))
	if !items[0].Since.Equal(t0.Add(2 * time.Minute)) {
		t.Fatalf("since after a state change = %v", items[0].Since)
	}
}

func TestSummaryListsEachItem(t *testing.T) {
	l := Build(t0, "ep", 1, assistantwire.SwitchVersion{}, hubIn("updated"), []ManagerInput{mgr("m", false, nil)}, nil)
	s := Summarize(l)
	if len(s) != 2 || s[0].State != StateSwitched || s[1].State != StateBlocked {
		t.Fatalf("summary = %+v", s)
	}
}

func TestEqualComparesTimeInstantsAndNilVsEmptySlices(t *testing.T) {
	now := time.Now() // carries monotonic clock reading
	noMono := now.Round(0)
	plus8 := time.FixedZone("+08:00", 8*3600)
	deadline := t0.Add(5 * time.Minute)

	a := Build(now, "ep", 1, assistantwire.SwitchVersion{Version: "2.0", Build: 20},
		hubIn("idle"),
		[]ManagerInput{mgr("m", true, &assistantwire.SwitchStatus{
			State:    assistantwire.SwitchWaiting,
			Since:    now,
			Deadline: deadline,
			Blockers: []assistantwire.SwitchBlock{{Code: "voice_call", Count: 1, Refs: []assistantwire.SwitchRef{}}},
			Degraded: []string{},
		})}, nil)
	b := Build(now.Add(time.Minute), "ep", 9, assistantwire.SwitchVersion{Version: "2.0", Build: 20},
		hubIn("idle"),
		[]ManagerInput{mgr("m", true, &assistantwire.SwitchStatus{
			State:    assistantwire.SwitchWaiting,
			Since:    noMono.In(plus8),
			Deadline: deadline.In(plus8),
			Blockers: []assistantwire.SwitchBlock{{Code: "voice_call", Count: 1, Refs: nil}},
			Degraded: nil,
		})}, nil)

	if !Equal(a, b) {
		t.Fatal("Equal returned false for identical instants across monotonic clock, timezone, and nil/empty slices")
	}

	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	var decoded assistantwire.UpdateLayers
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if !Equal(a, decoded) {
		t.Fatal("Equal returned false after JSON round-trip of identical snapshot")
	}

	// Empty vs nil Items slice must also compare equal.
	if !Equal(assistantwire.UpdateLayers{Epoch: "ep", Items: nil}, assistantwire.UpdateLayers{Epoch: "ep", Items: []assistantwire.UpdateLayer{}}) {
		t.Fatal("Equal returned false for nil vs empty Items")
	}

	// A 1ns difference in Since or Deadline must compare unequal.
	b.Items[1].Deadline = deadline.Add(time.Nanosecond)
	if Equal(a, b) {
		t.Fatal("Equal returned true despite different Deadline instant")
	}
}

func TestEqualDetectsEverySignificantFieldChange(t *testing.T) {
	// Guard against newly added wire fields silently escaping Equal.
	if got := reflect.TypeOf(assistantwire.UpdateLayers{}).NumField(); got != 6 {
		t.Fatalf("UpdateLayers has %d fields; update Equal and this test", got)
	}
	if got := reflect.TypeOf(assistantwire.UpdateLayer{}).NumField(); got != 11 {
		t.Fatalf("UpdateLayer has %d fields; update Equal and this test", got)
	}
	if got := reflect.TypeOf(assistantwire.SwitchBlock{}).NumField(); got != 3 {
		t.Fatalf("SwitchBlock has %d fields; update Equal and this test", got)
	}
	if got := reflect.TypeOf(assistantwire.SwitchRef{}).NumField(); got != 3 {
		t.Fatalf("SwitchRef has %d fields; update Equal and this test", got)
	}
	if got := reflect.TypeOf(assistantwire.SwitchVersion{}).NumField(); got != 2 {
		t.Fatalf("SwitchVersion has %d fields; update Equal and this test", got)
	}
	if got := reflect.TypeOf(assistantwire.UpdateLayerError{}).NumField(); got != 2 {
		t.Fatalf("UpdateLayerError has %d fields; update Equal and this test", got)
	}

	makeBase := func() assistantwire.UpdateLayers {
		return assistantwire.UpdateLayers{
			Epoch:       "ep-1",
			Revision:    1,
			GeneratedAt: t0,
			Target:      assistantwire.SwitchVersion{Version: "2.0", Build: 20},
			Overall:     StateWaiting,
			Items: []assistantwire.UpdateLayer{{
				Layer:    LayerManager,
				ID:       "m1",
				Name:     "Manager 1",
				State:    StateWaiting,
				From:     assistantwire.SwitchVersion{Version: "1.0", Build: 10},
				To:       assistantwire.SwitchVersion{Version: "2.0", Build: 20},
				Since:    t0,
				Deadline: t0.Add(time.Minute),
				Degraded: []string{"voice_cut"},
				Blockers: []assistantwire.SwitchBlock{{
					Code:  "conversation_turn",
					Count: 1,
					Refs:  []assistantwire.SwitchRef{{Kind: assistantwire.SwitchRefConversation, ID: "c1", Title: "T1"}},
				}},
				Error: &assistantwire.UpdateLayerError{Code: "offline", Message: "down"},
			}},
		}
	}

	mutations := []struct {
		name   string
		mutate func(*assistantwire.UpdateLayers)
	}{
		{"Epoch", func(l *assistantwire.UpdateLayers) { l.Epoch = "ep-2" }},
		{"Target.Version", func(l *assistantwire.UpdateLayers) { l.Target.Version = "2.1" }},
		{"Target.Build", func(l *assistantwire.UpdateLayers) { l.Target.Build = 21 }},
		{"Overall", func(l *assistantwire.UpdateLayers) { l.Overall = StateBlocked }},
		{"Items len", func(l *assistantwire.UpdateLayers) { l.Items = nil }},
		{"Item.Layer", func(l *assistantwire.UpdateLayers) { l.Items[0].Layer = LayerNode }},
		{"Item.ID", func(l *assistantwire.UpdateLayers) { l.Items[0].ID = "m2" }},
		{"Item.Name", func(l *assistantwire.UpdateLayers) { l.Items[0].Name = "Manager 2" }},
		{"Item.State", func(l *assistantwire.UpdateLayers) { l.Items[0].State = StateFailed }},
		{"Item.From", func(l *assistantwire.UpdateLayers) { l.Items[0].From.Build = 11 }},
		{"Item.To", func(l *assistantwire.UpdateLayers) { l.Items[0].To.Version = "2.1" }},
		{"Item.Since", func(l *assistantwire.UpdateLayers) { l.Items[0].Since = t0.Add(time.Second) }},
		{"Item.Deadline", func(l *assistantwire.UpdateLayers) { l.Items[0].Deadline = time.Time{} }},
		{"Item.Degraded", func(l *assistantwire.UpdateLayers) { l.Items[0].Degraded = []string{"voice_deferred"} }},
		{"Item.Blockers.Code", func(l *assistantwire.UpdateLayers) { l.Items[0].Blockers[0].Code = "voice_call" }},
		{"Item.Blockers.Count", func(l *assistantwire.UpdateLayers) { l.Items[0].Blockers[0].Count = 2 }},
		{"Item.Blockers.Refs.Title", func(l *assistantwire.UpdateLayers) { l.Items[0].Blockers[0].Refs[0].Title = "T2" }},
		{"Item.Error nil", func(l *assistantwire.UpdateLayers) { l.Items[0].Error = nil }},
		{"Item.Error.Code", func(l *assistantwire.UpdateLayers) { l.Items[0].Error.Code = "other" }},
		{"Item.Error.Message", func(l *assistantwire.UpdateLayers) { l.Items[0].Error.Message = "changed" }},
	}

	base := makeBase()
	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			changed := makeBase()
			tc.mutate(&changed)
			if Equal(base, changed) {
				t.Fatalf("Equal failed to detect mutation to %s", tc.name)
			}
		})
	}
}

func TestStampPreservesReportedSinceAndHandlesNilReceiver(t *testing.T) {
	// Nil receiver must not panic.
	var nilSince *Since
	nilSince.Stamp([]assistantwire.UpdateLayer{{Layer: LayerHub, ID: HubID, State: StatePreparing}}, t0)

	// Reported non-zero Since is preserved if a later poll in the same state omits Since.
	var s Since
	plus8 := time.FixedZone("+08:00", 8*3600)
	reported := t0.In(plus8)
	first := []assistantwire.UpdateLayer{{Layer: LayerManager, ID: "m1", State: StateWaiting, Since: reported}}
	s.Stamp(first, t0.Add(5*time.Minute))
	if !first[0].Since.Equal(reported) {
		t.Fatalf("first since = %v, want %v", first[0].Since, reported)
	}
	second := []assistantwire.UpdateLayer{{Layer: LayerManager, ID: "m1", State: StateWaiting}}
	s.Stamp(second, t0.Add(6*time.Minute))
	if !second[0].Since.Equal(reported) {
		t.Fatalf("second since = %v, want preserved %v", second[0].Since, reported)
	}
	if !Equal(assistantwire.UpdateLayers{Items: first}, assistantwire.UpdateLayers{Items: second}) {
		t.Fatal("snapshots before and after preserved Since stamp should be equal")
	}

	// A corrected non-zero Since reported in the same state updates the cached
	// timestamp so a subsequent omission retains the corrected instant (A -> B -> omitted => B).
	corrected := t0.Add(90 * time.Second).In(time.FixedZone("-05:00", -5*3600))
	third := []assistantwire.UpdateLayer{{Layer: LayerManager, ID: "m1", State: StateWaiting, Since: corrected}}
	s.Stamp(third, t0.Add(7*time.Minute))
	if !third[0].Since.Equal(corrected) {
		t.Fatalf("third since = %v, want corrected %v", third[0].Since, corrected)
	}
	fourth := []assistantwire.UpdateLayer{{Layer: LayerManager, ID: "m1", State: StateWaiting}}
	s.Stamp(fourth, t0.Add(8*time.Minute))
	if !fourth[0].Since.Equal(corrected) {
		t.Fatalf("fourth since = %v, want retained corrected %v", fourth[0].Since, corrected)
	}
	if !Equal(assistantwire.UpdateLayers{Items: third}, assistantwire.UpdateLayers{Items: fourth}) {
		t.Fatal("snapshots before and after retaining corrected Since should be equal")
	}

	// Disappearance clears cached state so reappearance with omitted Since stamps new now.
	s.Stamp(nil, t0.Add(9*time.Minute))
	reappearedAt := t0.Add(10 * time.Minute)
	fifth := []assistantwire.UpdateLayer{{Layer: LayerManager, ID: "m1", State: StateWaiting}}
	s.Stamp(fifth, reappearedAt)
	if !fifth[0].Since.Equal(reappearedAt) {
		t.Fatalf("reappeared since = %v, want %v", fifth[0].Since, reappearedAt)
	}

	// Keys with "/" in Layer vs ID must not collide.
	var s2 Since
	pair := []assistantwire.UpdateLayer{
		{Layer: "a/b", ID: "c", State: StatePreparing},
		{Layer: "a", ID: "b/c", State: StateWaiting},
	}
	s2.Stamp(pair, t0)
	pair2 := []assistantwire.UpdateLayer{
		{Layer: "a/b", ID: "c", State: StatePreparing},
		{Layer: "a", ID: "b/c", State: StateWaiting},
	}
	s2.Stamp(pair2, t0.Add(time.Minute))
	if !pair2[0].Since.Equal(t0) || !pair2[1].Since.Equal(t0) {
		t.Fatalf("colliding keys lost Since: %+v", pair2)
	}
}

func TestEqualRapidEquivalence(t *testing.T) {
	zones := []*time.Location{
		time.UTC,
		time.FixedZone("+08:00", 8*3600),
		time.FixedZone("-05:00", -5*3600),
	}
	genTime := func(rt *rapid.T) time.Time {
		if rapid.Bool().Draw(rt, "zero") {
			return time.Time{}
		}
		sec := rapid.Int64Range(0, 2_000_000_000).Draw(rt, "sec")
		nsec := rapid.Int64Range(0, 999_999_999).Draw(rt, "nsec")
		loc := rapid.SampledFrom(zones).Draw(rt, "loc")
		return time.Unix(sec, nsec).In(loc)
	}
	genLayer := func(rt *rapid.T) assistantwire.UpdateLayer {
		var errVal *assistantwire.UpdateLayerError
		if rapid.Bool().Draw(rt, "hasErr") {
			errVal = &assistantwire.UpdateLayerError{
				Code:    rapid.String().Draw(rt, "errCode"),
				Message: rapid.String().Draw(rt, "errMsg"),
			}
		}
		var blockers []assistantwire.SwitchBlock
		if rapid.Bool().Draw(rt, "hasBlockers") {
			n := rapid.IntRange(0, 3).Draw(rt, "nBlockers")
			blockers = make([]assistantwire.SwitchBlock, n)
			for i := range blockers {
				var refs []assistantwire.SwitchRef
				if rapid.Bool().Draw(rt, "hasRefs") {
					nr := rapid.IntRange(0, 3).Draw(rt, "nRefs")
					refs = make([]assistantwire.SwitchRef, nr)
					for j := range refs {
						refs[j] = assistantwire.SwitchRef{
							Kind:  assistantwire.SwitchRefKind(rapid.String().Draw(rt, "refKind")),
							ID:    assistantwire.SwitchRefID(rapid.String().Draw(rt, "refID")),
							Title: rapid.String().Draw(rt, "refTitle"),
						}
					}
				}
				blockers[i] = assistantwire.SwitchBlock{
					Code:  rapid.String().Draw(rt, "bCode"),
					Count: rapid.IntRange(0, 10).Draw(rt, "bCount"),
					Refs:  refs,
				}
			}
		}
		var degraded []string
		if rapid.Bool().Draw(rt, "hasDegraded") {
			nd := rapid.IntRange(0, 3).Draw(rt, "nDegraded")
			degraded = make([]string, nd)
			for i := range degraded {
				degraded[i] = rapid.String().Draw(rt, "deg")
			}
		}
		return assistantwire.UpdateLayer{
			Layer:    rapid.SampledFrom([]string{LayerHub, LayerManager, LayerNode}).Draw(rt, "layer"),
			ID:       assistantwire.UpdateLayerID(rapid.String().Draw(rt, "id")),
			Name:     rapid.String().Draw(rt, "name"),
			State:    rapid.SampledFrom([]assistantwire.SwitchState{StateNotNeeded, StateWaiting, StateBlocked, StateFailed}).Draw(rt, "state"),
			From:     assistantwire.SwitchVersion{Version: rapid.String().Draw(rt, "fromV"), Build: rapid.Int64Range(0, 100).Draw(rt, "fromB")},
			To:       assistantwire.SwitchVersion{Version: rapid.String().Draw(rt, "toV"), Build: rapid.Int64Range(0, 100).Draw(rt, "toB")},
			Since:    genTime(rt),
			Deadline: genTime(rt),
			Degraded: degraded,
			Blockers: blockers,
			Error:    errVal,
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		nItems := rapid.IntRange(0, 4).Draw(rt, "nItems")
		var items []assistantwire.UpdateLayer
		if nItems > 0 || rapid.Bool().Draw(rt, "nonNilItems") {
			items = make([]assistantwire.UpdateLayer, nItems)
			for i := range items {
				items[i] = genLayer(rt)
			}
		}
		a := assistantwire.UpdateLayers{
			Epoch:       rapid.String().Draw(rt, "epoch"),
			Revision:    rapid.IntRange(0, 100).Draw(rt, "rev"),
			GeneratedAt: genTime(rt),
			Target:      assistantwire.SwitchVersion{Version: rapid.String().Draw(rt, "tV"), Build: rapid.Int64Range(0, 100).Draw(rt, "tB")},
			Overall:     rapid.SampledFrom([]assistantwire.SwitchState{StateNotNeeded, StateWaiting, StateBlocked, StateFailed}).Draw(rt, "overall"),
			Items:       items,
		}
		if !Equal(a, a) {
			rt.Fatal("Equal not reflexive")
		}
		raw, err := json.Marshal(a)
		if err != nil {
			rt.Fatal(err)
		}
		var b assistantwire.UpdateLayers
		if err := json.Unmarshal(raw, &b); err != nil {
			rt.Fatal(err)
		}
		b.Revision = a.Revision + 1
		b.GeneratedAt = a.GeneratedAt.Add(time.Hour)
		if !Equal(a, b) || !Equal(b, a) {
			rt.Fatalf("Equal failed JSON round-trip symmetry:\na=%+v\nb=%+v", a, b)
		}
	})
}

func TestSinceStampRapidStateMachine(t *testing.T) {
	type keySpec struct {
		layer string
		id    assistantwire.UpdateLayerID
	}
	keyPool := []keySpec{
		{layer: LayerHub, id: HubID},
		{layer: LayerManager, id: "m1"},
		{layer: "a/b", id: "c"},
		{layer: "a", id: "b/c"},
	}
	states := []assistantwire.SwitchState{
		StatePreparing,
		StateWaiting,
		StateBlocked,
		StateSwitched,
		StateFailed,
	}
	zones := []*time.Location{
		time.UTC,
		time.FixedZone("+08:00", 8*3600),
		time.FixedZone("-05:00", -5*3600),
	}

	rapid.Check(t, func(rt *rapid.T) {
		var sut Since
		type modelEntry struct {
			state assistantwire.SwitchState
			since time.Time
		}
		model := map[keySpec]modelEntry{}

		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		clockSec := int64(1_700_000_000)

		for step := 0; step < steps; step++ {
			clockSec += rapid.Int64Range(1, 600).Draw(rt, "dt")
			nowLoc := rapid.SampledFrom(zones).Draw(rt, "nowLoc")
			now := time.Unix(clockSec, rapid.Int64Range(0, 999_999_999).Draw(rt, "nowNsec")).In(nowLoc)

			var items []assistantwire.UpdateLayer
			var expected []time.Time
			var omitted []bool
			present := map[keySpec]bool{}

			for _, k := range keyPool {
				if !rapid.Bool().Draw(rt, "present") {
					continue
				}
				present[k] = true
				st := rapid.SampledFrom(states).Draw(rt, "state")

				var reported time.Time
				isOmitted := rapid.Bool().Draw(rt, "omitSince")
				if !isOmitted {
					repSec := clockSec + rapid.Int64Range(-3600, 3600).Draw(rt, "repOffset")
					repNsec := rapid.Int64Range(0, 999_999_999).Draw(rt, "repNsec")
					repLoc := rapid.SampledFrom(zones).Draw(rt, "repLoc")
					reported = time.Unix(repSec, repNsec).In(repLoc)
				}

				prev, existed := model[k]
				var want time.Time
				switch {
				case !existed || prev.state != st:
					if !reported.IsZero() {
						want = reported
					} else {
						want = now
					}
				case !reported.IsZero():
					want = reported
				default:
					want = prev.since
				}
				model[k] = modelEntry{state: st, since: want}

				items = append(items, assistantwire.UpdateLayer{
					Layer: k.layer,
					ID:    k.id,
					State: st,
					Since: reported,
				})
				expected = append(expected, want)
				omitted = append(omitted, isOmitted)
			}

			for k := range model {
				if !present[k] {
					delete(model, k)
				}
			}

			sut.Stamp(items, now)

			for i, it := range items {
				if it.Since.IsZero() {
					rt.Fatalf("step %d item %d (%s/%s): stamped Since is zero", step, i, it.Layer, it.ID)
				}
				if !it.Since.Equal(expected[i]) {
					rt.Fatalf("step %d item %d (%s/%s): Since=%v, want %v", step, i, it.Layer, it.ID, it.Since, expected[i])
				}
				if omitted[i] {
					if it.Since.Location() != time.UTC {
						rt.Fatalf("step %d item %d (%s/%s): stamped Since location=%v, want UTC", step, i, it.Layer, it.ID, it.Since.Location())
					}
					if it.Since.Round(0) != it.Since {
						rt.Fatalf("step %d item %d (%s/%s): stamped Since retained monotonic reading", step, i, it.Layer, it.ID)
					}
				}
			}

			// Re-polling immediately with identical items but omitted Since must produce an Equal snapshot.
			repolled := make([]assistantwire.UpdateLayer, len(items))
			for i, it := range items {
				it.Since = time.Time{}
				repolled[i] = it
			}
			sut.Stamp(repolled, now.Add(time.Minute))
			if !Equal(assistantwire.UpdateLayers{Items: items}, assistantwire.UpdateLayers{Items: repolled}) {
				rt.Fatalf("step %d: re-polling with omitted Since broke Equal:\nbefore=%+v\nafter=%+v", step, items, repolled)
			}
		}
	})
}
