package ui

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

// Replaying a space-scoped mutation whose space was already deleted must never
// fall back to another space and silently delete or edit it.
func TestStaleSpaceMutationsNeverFallBackToAnotherSpace(t *testing.T) {
	st := storeWith(t, true, "project", "project")
	a := newApp(st)

	var keepID, dropID string
	if err := st.View(func(b *kernel.Base) error {
		keepID, dropID = b.Spaces[0].ID, b.Spaces[1].ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// First drop deletes dropID cleanly.
	first := act(t, a, state{S: dropID, F: "space"}, "drop", nil)
	if !strings.HasPrefix(first.Toast, "已删除") {
		t.Fatalf("first drop toast = %q", first.Toast)
	}
	snapshot := baseJSON(t, st)

	// Replaying drop or any other space-scoped mutation against deleted dropID
	// must refuse without touching keepID.
	cases := []struct {
		name   string
		st     state
		action string
		values map[string]string
	}{
		{"double-tap drop", state{S: dropID, F: "space"}, "drop", nil},
		{"stale save", state{S: dropID, F: "space"}, "save", map[string]string{"name": "Hijacked", "about": "Wrong"}},
		{"stale quick add", state{S: dropID, T: "task", F: "new"}, "add", map[string]string{"title": "Wrong task"}},
		{"stale typenew", state{S: dropID, D: "+"}, "typenew", map[string]string{"t_key": "extra", "t_name": "Extra"}},
		{"stale typeset", state{S: dropID, D: "task", F: "name"}, "typeset", map[string]string{"t_name": "Renamed"}},
		{"stale typedrop", state{S: dropID, D: "task"}, "typedrop", nil},
		{"stale propnew", state{S: dropID, D: "task", F: "new:text"}, "propnew:text", map[string]string{"p_key": "extra", "p_name": "Extra"}},
		{"stale cardsave", state{S: dropID, D: "task", F: "card"}, "cardsave", map[string]string{"c_lead": "=title"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := act(t, a, tc.st, tc.action, tc.values)
			if res.Toast != errMissingSpace.Error() {
				t.Fatalf("%s toast = %q, want %q", tc.name, res.Toast, errMissingSpace.Error())
			}
			if got := baseJSON(t, st); got != snapshot {
				t.Fatalf("%s mutated surviving space %s", tc.name, keepID)
			}
			if got := decode(t, res.View); got.S != keepID {
				t.Fatalf("%s fallback render S = %q, want %q", tc.name, got.S, keepID)
			}
		})
	}

	// Creating a brand-new space does not target the deleted space and still works.
	created := act(t, a, state{S: dropID, C: "blank"}, "create:blank", map[string]string{"name": "Fresh"})
	if created.Toast != "已创建「Fresh」" {
		t.Fatalf("create from stale S toast = %q", created.Toast)
	}
}

// A state naming one space must never read, mutate, or delete an entity that
// belongs to a different space.
func TestCrossSpaceEntityRendersAndMutationsStayIsolated(t *testing.T) {
	st := storeWith(t, true, "project", "travel")
	a := newApp(st)

	var spaceA, spaceB, secretTrip, secretPack string
	if err := st.Update(func(b *kernel.Base, now time.Time) error {
		spaceA, spaceB = b.Spaces[0].ID, b.Spaces[1].ID
		spB := b.Spaces[1]
		title := "Private Secret Trip"
		e, err := spB.PutEntity(b, kernel.EntityInput{
			Type:   "trip",
			Title:  &title,
			Values: map[string]any{"start": "2027-05-08", "end": "2027-05-10"},
		}, now)
		if err != nil {
			return err
		}
		secretTrip = e.ID
		packTitle := "Private Passport"
		pk, err := spB.PutEntity(b, kernel.EntityInput{
			Type:   "pack",
			Title:  &packTitle,
			Values: map[string]any{"trip": secretTrip, "packed": false},
		}, now)
		if err != nil {
			return err
		}
		secretPack = pk.ID
		tr, err := travel.Open(spB, secretTrip)
		if err != nil {
			return err
		}
		return tr.Configure(now, travel.Setup{Enabled: true, Locale: "en"})
	}); err != nil {
		t.Fatal(err)
	}

	// Cross-space render with existing spaceA and entity in spaceB must stay in spaceA
	// and never expose spaceB's entity or itinerary.
	for _, s := range []state{
		{S: spaceA, E: secretTrip},
		{S: spaceA, E: secretTrip, J: &journeyState{Tab: "days"}},
	} {
		v := drawPage(t, a, s, 6)
		if got := decode(t, v); got.S != spaceA || got.E != "" || got.J != nil {
			t.Fatalf("cross-space render state = %+v, want isolated in %s", got, spaceA)
		}
		if strings.Contains(viewText(v), "Private Secret Trip") {
			t.Fatalf("cross-space render leaked entity from %s into %s", spaceB, spaceA)
		}
	}

	snapshot := baseJSON(t, st)
	// Cross-space mutations (both with existing spaceA and with a deleted/unknown space)
	// must be refused without modifying spaceB or leaking spaceB's entity in the response view.
	for _, s := range []state{
		{S: spaceA, E: secretTrip},
		{S: "deleted-space", E: secretTrip},
	} {
		for _, tc := range []struct {
			action string
			values map[string]string
		}{
			{"delete", nil},
			{"update", map[string]string{"title": "Overwritten"}},
			{"derive", map[string]string{"type": "=plan", "title": "Leaked"}},
			{"trip_pack:" + secretPack + ":rev:true", nil},
		} {
			cur := s
			if strings.HasPrefix(tc.action, "trip_pack:") {
				cur.J = &journeyState{Tab: "packing"}
			}
			res := act(t, a, cur, tc.action, tc.values)
			if res.Toast != errCrossSpaceEntity.Error() {
				t.Fatalf("state=%+v action=%s toast = %q, want %q", cur, tc.action, res.Toast, errCrossSpaceEntity.Error())
			}
			if got := baseJSON(t, st); got != snapshot {
				t.Fatalf("state=%+v action=%s modified spaceB", cur, tc.action)
			}
			if res.View != nil && strings.Contains(viewText(res.View), "Private Secret Trip") {
				t.Fatalf("state=%+v action=%s leaked target entity on refusal", cur, tc.action)
			}
		}
	}
}

func TestViewSaveStripsSecondaryHiddenSortKeys(t *testing.T) {
	st, spID, _, _ := setupMinimalTravelWithSecrets(t)
	if err := st.Update(func(b *kernel.Base, now time.Time) error {
		sp, err := b.Space(spID)
		if err != nil {
			return err
		}
		trip := cloneType(typeIn(sp, "trip"))
		trip.Views = append(trip.Views, kernel.View{
			Name: "MultiSort",
			Kind: "list",
			Sort: []kernel.Order{{By: "start"}, {By: "trip_split_group", Desc: true}},
		})
		return sp.PutType(trip, now)
	}); err != nil {
		t.Fatal(err)
	}

	app := newApp(st)
	views := mustType(t, st, spID, "trip").Views
	idx := len(views) - 1
	res := act(t, app, state{S: spID, D: "trip", F: "view:0"}, "viewsave:"+nameRef(idx, "MultiSort"), map[string]string{
		"v_name": "MultiSort",
		"v_kind": "list",
		"v_sort": "=start",
	})
	if res.Toast != "已保存" {
		t.Fatalf("viewsave toast = %q", res.Toast)
	}
	saved := mustType(t, st, spID, "trip").Views[idx]
	if slices.ContainsFunc(saved.Sort, func(o kernel.Order) bool { return o.By == "trip_split_group" }) {
		t.Fatalf("secondary hidden sort key survived viewsave: %+v", saved.Sort)
	}
}

// TestCrossSpaceMutationIsolationModel runs a deterministic multi-seed state
// machine mixing valid space/entity edits, space deletions, stale-space
// replays, and cross-space {S, E} reads/mutations against a reference model to
// prove no stale or mismatched action can ever mutate or leak another space.
func TestCrossSpaceMutationIsolationModel(t *testing.T) {
	type modelSpace struct {
		name     string
		entities map[string]string // entity ID -> title
	}
	const (
		seeds = 20
		steps = 36
	)
	coverage := map[string]int{}

	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x517cc1b727220a95))
		st := store.Open("")
		a := newApp(st)

		live := map[string]*modelSpace{}
		var liveOrder []string
		var deletedSpaces []string
		seq := 0

		createSpace := func() {
			seq++
			name := fmt.Sprintf("Space-%d-%d", seed, seq)
			res := act(t, a, state{C: "project"}, "create:project", map[string]string{"name": name, "samples": "false"})
			if res.Toast != "已创建「"+name+"」" {
				t.Fatalf("seed=%d create toast=%q", seed, res.Toast)
			}
			spID := decode(t, res.View).S
			live[spID] = &modelSpace{name: name, entities: map[string]string{}}
			liveOrder = append(liveOrder, spID)
			coverage["create_space"]++
		}

		addEntity := func(spID string) {
			seq++
			title := fmt.Sprintf("Task-%d-%d", seed, seq)
			res := act(t, a, state{S: spID, T: "task", F: "new"}, "add", map[string]string{"title": title})
			if res.Toast != "已添加「"+title+"」" {
				t.Fatalf("seed=%d add toast=%q", seed, res.Toast)
			}
			var entID string
			if err := st.View(func(b *kernel.Base) error {
				sp, err := b.Space(spID)
				if err != nil {
					return err
				}
				entID = sp.Entities[len(sp.Entities)-1].ID
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			live[spID].entities[entID] = title
			coverage["add_entity"]++
		}

		// Seed two spaces with entities so cross-space and stale-space actions are immediately reachable.
		createSpace()
		createSpace()
		addEntity(liveOrder[0])
		addEntity(liveOrder[1])

		assertModel := func(step int, op string) {
			t.Helper()
			if err := st.View(func(b *kernel.Base) error {
				if len(b.Spaces) != len(live) {
					t.Fatalf("seed=%d step=%d op=%s: spaces=%d, want %d", seed, step, op, len(b.Spaces), len(live))
				}
				for _, sp := range b.Spaces {
					want, ok := live[sp.ID]
					if !ok {
						t.Fatalf("seed=%d step=%d op=%s: unexpected space %s", seed, step, op, sp.ID)
					}
					if sp.Name != want.name {
						t.Fatalf("seed=%d step=%d op=%s: space %s name=%q, want %q", seed, step, op, sp.ID, sp.Name, want.name)
					}
					if len(sp.Entities) != len(want.entities) {
						t.Fatalf("seed=%d step=%d op=%s: space %s entities=%d, want %d", seed, step, op, sp.ID, len(sp.Entities), len(want.entities))
					}
					for _, e := range sp.Entities {
						if want.entities[e.ID] != e.Title {
							t.Fatalf("seed=%d step=%d op=%s: space %s entity %s title=%q, want %q",
								seed, step, op, sp.ID, e.ID, e.Title, want.entities[e.ID])
						}
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}

		for step := 0; step < steps; step++ {
			pick := rng.IntN(100)
			switch {
			case pick < 16 && len(liveOrder) < 5:
				createSpace()
				assertModel(step, "create_space")

			case pick < 32 && len(liveOrder) > 0:
				spID := liveOrder[rng.IntN(len(liveOrder))]
				addEntity(spID)
				assertModel(step, "add_entity")

			case pick < 46 && len(liveOrder) >= 2:
				// Delete one space legitimately and record it for subsequent stale replays.
				idx := rng.IntN(len(liveOrder))
				dropID := liveOrder[idx]
				res := act(t, a, state{S: dropID, F: "space"}, "drop", nil)
				if !strings.HasPrefix(res.Toast, "已删除") {
					t.Fatalf("seed=%d step=%d drop %s toast=%q", seed, step, dropID, res.Toast)
				}
				delete(live, dropID)
				liveOrder = slices.Delete(liveOrder, idx, idx+1)
				deletedSpaces = append(deletedSpaces, dropID)
				coverage["drop_space"]++
				assertModel(step, "drop_space")

			case pick < 66 && len(deletedSpaces) > 0:
				// Replay a stale space-scoped mutation against a deleted space; surviving spaces must be untouched.
				staleID := deletedSpaces[rng.IntN(len(deletedSpaces))]
				var res *wire.ActionResult
				switch rng.IntN(4) {
				case 0:
					res = act(t, a, state{S: staleID, F: "space"}, "drop", nil)
				case 1:
					res = act(t, a, state{S: staleID, F: "space"}, "save", map[string]string{"name": "StaleOverwrite"})
				case 2:
					res = act(t, a, state{S: staleID, T: "task", F: "new"}, "add", map[string]string{"title": "StaleTask"})
				default:
					res = act(t, a, state{S: staleID, D: "task"}, "typedrop", nil)
				}
				if res.Toast != errMissingSpace.Error() {
					t.Fatalf("seed=%d step=%d stale mutation toast=%q, want %q", seed, step, res.Toast, errMissingSpace.Error())
				}
				coverage["stale_space_refused"]++
				assertModel(step, "stale_space_refused")

			case pick < 85 && len(liveOrder) >= 2:
				// Cross-space mutation with existing S != owner(E) or deleted S != owner(E).
				idxA := rng.IntN(len(liveOrder))
				idxB := (idxA + 1 + rng.IntN(len(liveOrder)-1)) % len(liveOrder)
				spA, spB := liveOrder[idxA], liveOrder[idxB]
				if len(live[spB].entities) == 0 {
					addEntity(spB)
				}
				ids := slices.Sorted(maps.Keys(live[spB].entities))
				targetID := ids[rng.IntN(len(ids))]
				targetTitle := live[spB].entities[targetID]
				scopeS := spA
				if len(deletedSpaces) > 0 && rng.IntN(2) == 1 {
					scopeS = deletedSpaces[rng.IntN(len(deletedSpaces))]
				}
				var res *wire.ActionResult
				switch rng.IntN(3) {
				case 0:
					res = act(t, a, state{S: scopeS, E: targetID}, "delete", nil)
				case 1:
					res = act(t, a, state{S: scopeS, E: targetID, F: "edit"}, "update", map[string]string{"title": "CrossSpaceHijack"})
				default:
					res = act(t, a, state{S: scopeS, E: targetID, F: "derive"}, "derive", map[string]string{"type": "=goal", "title": "Leaked"})
				}
				if res.Toast != errCrossSpaceEntity.Error() {
					t.Fatalf("seed=%d step=%d cross-space mutation toast=%q, want %q", seed, step, res.Toast, errCrossSpaceEntity.Error())
				}
				if res.View != nil {
					got := decode(t, res.View)
					if got.E != "" || got.J != nil {
						t.Fatalf("seed=%d step=%d cross-space refusal kept entity/itinerary state: %+v", seed, step, got)
					}
					if scopeS == spA && (got.S != spA || strings.Contains(viewText(res.View), targetTitle)) {
						t.Fatalf("seed=%d step=%d cross-space refusal leaked %q into %s (got S=%s)", seed, step, targetTitle, spA, got.S)
					}
				}
				coverage["cross_space_mutation_refused"]++
				assertModel(step, "cross_space_mutation_refused")

			default:
				// Cross-space render with existing S != owner(E) must stay in S and never expose targetTitle.
				if len(liveOrder) < 2 {
					continue
				}
				idxA := rng.IntN(len(liveOrder))
				idxB := (idxA + 1 + rng.IntN(len(liveOrder)-1)) % len(liveOrder)
				spA, spB := liveOrder[idxA], liveOrder[idxB]
				if len(live[spB].entities) == 0 {
					continue
				}
				ids := slices.Sorted(maps.Keys(live[spB].entities))
				targetID := ids[rng.IntN(len(ids))]
				targetTitle := live[spB].entities[targetID]
				v := drawPage(t, a, state{S: spA, E: targetID}, 6)
				if got := decode(t, v); got.S != spA || got.E != "" {
					t.Fatalf("seed=%d step=%d cross-space render state=%+v, want S=%s E=\"\"", seed, step, got, spA)
				}
				if strings.Contains(viewText(v), targetTitle) {
					t.Fatalf("seed=%d step=%d cross-space render leaked %q", seed, step, targetTitle)
				}
				coverage["cross_space_render_isolated"]++
				assertModel(step, "cross_space_render_isolated")
			}
		}
	}

	for _, key := range []string{
		"create_space",
		"add_entity",
		"drop_space",
		"stale_space_refused",
		"cross_space_mutation_refused",
		"cross_space_render_isolated",
	} {
		if coverage[key] == 0 {
			t.Fatalf("vacuous UI isolation model coverage for %q: %v", key, coverage)
		}
	}
	t.Logf("ui isolation model seeds=%d steps=%d coverage=%v", seeds, steps, coverage)
}
