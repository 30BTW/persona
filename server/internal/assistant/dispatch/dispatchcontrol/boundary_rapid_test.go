package dispatchcontrol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func requireBoundaryHits(t *testing.T, hits map[string]int, names ...string) {
	t.Helper()
	var missing []string
	for _, name := range names {
		if hits[name] == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("rapid branches never exercised: %v (hits: %v)", missing, hits)
	}
}

func TestRapidBoundaryInitialRouteCommitProfileConsistency(t *testing.T) {
	hits := map[string]int{}
	seed, astra, solMax, archFirst, reviewFirst := fixtureProfileCandidates(t)
	solNoMax := solMax
	solNoMax.Effort = "medium"
	unapproved := assistantwire.TierCandidate{Launcher: "proxy", Model: "unapproved-model"}

	buildProfile := func(role string, choice int) *assistantwire.ModelProfile {
		switch role {
		case "architecture":
			switch choice {
			case 0:
				return &assistantwire.ModelProfile{ID: "p", Tiers: map[string]assistantwire.ModelTier{role: {Candidates: []assistantwire.TierCandidate{archFirst, astra}}}}
			case 1:
				return &assistantwire.ModelProfile{ID: "p", Tiers: map[string]assistantwire.ModelTier{role: {Candidates: []assistantwire.TierCandidate{archFirst, solMax}}}}
			default:
				return &assistantwire.ModelProfile{ID: "p", Tiers: map[string]assistantwire.ModelTier{role: {Candidates: []assistantwire.TierCandidate{unapproved, astra}}}}
			}
		case "review":
			switch choice {
			case 0:
				return &assistantwire.ModelProfile{ID: "p", Tiers: map[string]assistantwire.ModelTier{role: {Candidates: []assistantwire.TierCandidate{reviewFirst, astra}}}}
			case 1:
				return &assistantwire.ModelProfile{ID: "p", Tiers: map[string]assistantwire.ModelTier{role: {Candidates: []assistantwire.TierCandidate{reviewFirst, solMax}}}}
			default:
				return &assistantwire.ModelProfile{ID: "p", Tiers: map[string]assistantwire.ModelTier{role: {Candidates: []assistantwire.TierCandidate{reviewFirst, solNoMax}}}}
			}
		default:
			switch choice {
			case 0:
				return &assistantwire.ModelProfile{ID: "p", Tiers: map[string]assistantwire.ModelTier{role: {Candidates: []assistantwire.TierCandidate{seed, astra}}}}
			case 1:
				return &assistantwire.ModelProfile{ID: "p", Tiers: map[string]assistantwire.ModelTier{role: {Candidates: []assistantwire.TierCandidate{seed, solMax}}}}
			default:
				return &assistantwire.ModelProfile{ID: "p", Tiers: map[string]assistantwire.ModelTier{role: {Candidates: []assistantwire.TierCandidate{seed, unapproved}}}}
			}
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.SampledFrom([]string{"development", "plan", "review", "architecture", "research"}).Draw(rt, "kind")
		role := map[string]string{"development": "dev", "plan": "core", "research": "core", "review": "review", "architecture": "architecture"}[kind]
		initChoice := rapid.IntRange(0, 2).Draw(rt, "initChoice")
		driftChoice := rapid.IntRange(0, 2).Draw(rt, "driftChoice")
		restrictFirst := rapid.Bool().Draw(rt, "restrictFirst")

		initProf := buildProfile(role, initChoice)
		driftProf := buildProfile(role, driftChoice)
		cfg := Config{}
		if restrictFirst {
			firstAlias := map[string]string{"dev": "seed", "core": "seed", "review": "neon_medium", "architecture": "neon_xhigh"}[role]
			cfg.Routes = map[string][]string{kind: {firstAlias}}
		}
		q := Initial(Snapshot{Kind: kind, Phase: "initial", Signal: "none"}, cfg, initProf, nil)
		route := ""
		if len(q.Routes) > 0 {
			route = q.Routes[rapid.IntRange(0, len(q.Routes)-1).Draw(rt, "routeIdx")]
		} else {
			route = rapid.SampledFrom([]string{"seed", "astra", "sol_max", "neon_xhigh", "neon_medium"}).Draw(rt, "fallbackRoute")
		}
		p := Proposal{Schema: 1, Key: q.Key, Revision: q.Revision, Policy: "v1", Action: "route", Route: route, Reason: "pick"}

		committed := false
		var gotLauncher, gotModel string
		err := InitialRouteCommit(
			func(context.Context) (*assistantwire.ModelProfile, error) { return driftProf, nil },
			func(_, _, launcher, model, _ string) {
				committed = true
				gotLauncher, gotModel = launcher, model
			},
		)(context.Background(), q, p)

		projected := Initial(Snapshot{Kind: kind}, Config{}, driftProf, nil)
		idx := slices.Index(q.Routes, p.Route)
		wantCommit := !q.Locked && !projected.Locked && idx >= 0 && idx < len(projected.Routes) && projected.Routes[idx] == p.Route
		if committed != wantCommit || (err == nil) != wantCommit {
			rt.Fatalf("kind=%s route=%s q.Routes=%v q.Locked=%v proj.Routes=%v proj.Locked=%v: committed=%v err=%v wantCommit=%v",
				kind, route, q.Routes, q.Locked, projected.Routes, projected.Locked, committed, err, wantCommit)
		}
		if committed {
			list := driftProf.Tiers[role].List()
			if gotLauncher != list[idx].Launcher || gotModel != list[idx].Model {
				rt.Fatalf("committed wrong candidate: got %s/%s want %s/%s", gotLauncher, gotModel, list[idx].Launcher, list[idx].Model)
			}
			hits["committed"]++
			if restrictFirst && len(projected.Routes) > len(q.Routes) {
				hits["restricted_prefix_committed"]++
			}
		} else if q.Locked {
			hits["rejected_locked"]++
		} else {
			hits["rejected_drift"]++
		}
	})
	requireBoundaryHits(t, hits, "committed", "rejected_drift", "rejected_locked", "restricted_prefix_committed")
}

func TestRapidBoundaryOwnerWordsWithdrawnAndInjected(t *testing.T) {
	hits := map[string]int{}
	identity := func(s string) string { return s }
	ownerFn := func(it proto.Item) string { return OwnerMessageText(it, identity) }

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 6).Draw(rt, "n")
		items := make([]proto.Item, n)
		for i := range items {
			kind := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("kind_%d", i))
			text := rapid.SampledFrom([]string{"alpha", "beta", "gamma"}).Draw(rt, fmt.Sprintf("text_%d", i))
			switch kind {
			case 0: // valid owner
				items[i] = proto.Item{ClientMsgID: "c1", Role: "user", Kind: proto.KindText, Text: text, Queued: rapid.Bool().Draw(rt, fmt.Sprintf("q_%d", i))}
			case 1: // withdrawn owner
				items[i] = proto.Item{ClientMsgID: "c2", Role: "user", Kind: proto.KindText, Text: text, Withdrawn: true}
			case 2: // injected line
				items[i] = proto.Item{ClientMsgID: "c3", Role: "user", Kind: proto.KindText, Text: text, Injected: &proto.Injected{Kind: "schedule"}}
			case 3: // scheduled/automated user line without client msg id
				items[i] = proto.Item{Role: "user", Kind: proto.KindText, Text: text}
			case 4: // task notice
				items[i] = proto.Item{Role: "user", Kind: proto.KindText, Text: text, Task: &proto.TaskNote{}}
			default: // assistant line
				items[i] = proto.Item{Role: "assistant", Kind: proto.KindText, Text: text}
			}
		}
		sent := rapid.SampledFrom([]string{"alpha now", "beta now", "gamma now", "unrelated"}).Draw(rt, "sent")

		// Independent model: withdrawn and injected items are never owner words; withdrawn items never start a turn.
		for _, it := range items {
			if it.Withdrawn || it.Injected != nil {
				if got := OwnerMessageText(it, identity); got != "" {
					rt.Fatalf("withdrawn/injected item returned owner text %q: %+v", got, it)
				}
			}
		}
		latestStarter := -1
		for i := len(items) - 1; i >= 0; i-- {
			it := items[i]
			if it.Role != "user" || it.Kind != proto.KindText || it.Queued || it.Withdrawn {
				continue
			}
			if it.Task != nil && !it.Wake {
				continue
			}
			latestStarter = i
			break
		}
		wantPrefix := false
		wantStarter := false
		hasWithdrawnPrefix := false
		hasWithdrawnLast := false
		hasInjected := false
		for i, it := range items {
			if it.Role != "user" || it.Kind != proto.KindText {
				continue
			}
			if it.Withdrawn {
				if strings.HasPrefix(sent, it.Text) {
					hasWithdrawnPrefix = true
				}
				if i == len(items)-1 {
					hasWithdrawnLast = true
				}
				continue
			}
			if it.Injected != nil {
				hasInjected = true
				continue
			}
			if it.ClientMsgID == "" || it.From != "" || it.Wake {
				continue
			}
			if strings.HasPrefix(sent, it.Text) {
				wantPrefix = true
			}
			if !it.Queued && i == latestStarter {
				wantStarter = true
			}
		}
		want := wantPrefix || wantStarter
		got := OwnerWordsAllowed(items, sent, ownerFn)
		if got != want {
			rt.Fatalf("OwnerWordsAllowed=%v want %v (sent=%q items=%+v)", got, want, sent, items)
		}
		switch {
		case wantPrefix:
			hits["allowed_prefix"]++
		case wantStarter:
			hits["allowed_starter"]++
		default:
			if hasWithdrawnPrefix {
				hits["denied_withdrawn_prefix"]++
			}
			if hasWithdrawnLast {
				hits["denied_withdrawn_starter"]++
			}
			if hasInjected {
				hits["denied_injected"]++
			}
		}
	})
	requireBoundaryHits(t, hits, "allowed_prefix", "allowed_starter", "denied_withdrawn_prefix", "denied_withdrawn_starter", "denied_injected")
}

func TestRapidBoundaryStrictJSONMapAndEmbedded(t *testing.T) {
	hits := map[string]int{}
	type leaf struct {
		Target string `json:"target"`
	}
	type container struct {
		leaf
		ByKey map[string]leaf `json:"by_key,omitempty"`
		Dash  string          `json:"-,omitempty"`
	}

	rapid.Check(t, func(rt *rapid.T) {
		mode := rapid.IntRange(0, 4).Draw(rt, "mode")
		var dst container
		switch mode {
		case 0:
			raw := []byte(`{"target":"ok","by_key":{"k1":{"target":"v1"}}}`)
			if err := StrictJSON(raw, &dst); err != nil || dst.Target != "ok" || dst.ByKey["k1"].Target != "v1" {
				rt.Fatalf("valid map+embedded rejected: err=%v dst=%+v", err, dst)
			}
			hits["valid_map"]++
		case 1:
			badKey := rapid.SampledFrom([]string{"Target", "TARGET", "tArGeT"}).Draw(rt, "badMapKey")
			raw := []byte(fmt.Sprintf(`{"by_key":{"k1":{%q:"v1"}}}`, badKey))
			if err := StrictJSON(raw, &dst); err == nil {
				rt.Fatalf("non-canonical map key %q accepted: %+v", badKey, dst)
			}
			hits["rejected_map_case"]++
		case 2:
			badKey := rapid.SampledFrom([]string{"Target", "TARGET"}).Draw(rt, "badEmbKey")
			raw := []byte(fmt.Sprintf(`{%q:"v1"}`, badKey))
			if err := StrictJSON(raw, &dst); err == nil {
				rt.Fatalf("non-canonical embedded key %q accepted: %+v", badKey, dst)
			}
			hits["rejected_embedded_case"]++
		case 3:
			raw := []byte(`{"-":"literal"}`)
			if err := StrictJSON(raw, &dst); err != nil || dst.Dash != "literal" {
				rt.Fatalf("literal dash field rejected: err=%v dst=%+v", err, dst)
			}
			hits["valid_dash"]++
		default:
			if err := StrictJSON([]byte(`{"target":"ok"}`), nil); err == nil {
				rt.Fatal("nil output target accepted")
			}
			hits["rejected_nil_out"]++
		}
	})
	requireBoundaryHits(t, hits, "valid_map", "rejected_map_case", "rejected_embedded_case", "valid_dash", "rejected_nil_out")
}

type boundaryWaitRec struct {
	Key   string
	Stamp time.Time
	Open  bool
}

type boundaryWaitMachine struct {
	ws    *WaitStore[boundaryWaitRec]
	keys  []string
	model map[string]boundaryWaitRec
	hits  map[string]int
}

func (m *boundaryWaitMachine) Insert(rt *rapid.T) {
	k := rapid.SampledFrom(m.keys).Draw(rt, "key")
	rec := boundaryWaitRec{Key: k, Stamp: time.Unix(1000, 0).UTC(), Open: true}
	_, won, err := m.ws.InsertIfAbsent(context.Background(), &rec)
	if err != nil {
		rt.Fatalf("InsertIfAbsent(%s): %v", k, err)
	}
	_, existed := m.model[k]
	if won == existed {
		rt.Fatalf("InsertIfAbsent(%s) won=%v existed=%v", k, won, existed)
	}
	if won {
		m.model[k] = rec
		m.hits["inserted"]++
	} else {
		m.hits["dup_insert"]++
	}
}

func (m *boundaryWaitMachine) Update(rt *rapid.T) {
	k := rapid.SampledFrom(m.keys).Draw(rt, "key")
	closeRow := rapid.Bool().Draw(rt, "closeRow")
	nilMutate := rapid.IntRange(0, 5).Draw(rt, "nilMutate") == 0
	if nilMutate {
		if _, _, err := m.ws.UpdateCAS(context.Background(), k, time.Time{}, nil); !errors.Is(err, ErrRejected) {
			rt.Fatalf("UpdateCAS(nil mutate) = %v, want ErrRejected", err)
		}
		m.hits["nil_mutate_rejected"]++
		return
	}
	cur, existed := m.model[k]
	got, won, err := m.ws.UpdateCAS(context.Background(), k, time.Time{}, func(r *boundaryWaitRec) (bool, error) {
		if closeRow {
			r.Open = false
		}
		return true, nil
	})
	if !existed {
		if err == nil {
			rt.Fatalf("UpdateCAS missing %s returned nil err", k)
		}
		return
	}
	if err != nil {
		rt.Fatalf("UpdateCAS(%s): %v", k, err)
	}
	if won != cur.Open {
		rt.Fatalf("UpdateCAS(%s) won=%v want %v", k, won, cur.Open)
	}
	if won {
		if !got.Stamp.After(cur.Stamp) {
			rt.Fatalf("UpdateCAS did not advance stamp: before=%v after=%v", cur.Stamp, got.Stamp)
		}
		m.model[k] = *got
		if closeRow {
			m.hits["closed"]++
		} else {
			m.hits["updated_open"]++
		}
	}
}

func (m *boundaryWaitMachine) List(rt *rapid.T) {
	rows, err := m.ws.ListOpen(context.Background())
	if err != nil {
		rt.Fatalf("ListOpen: %v", err)
	}
	var want []string
	for k, r := range m.model {
		if r.Open {
			want = append(want, k)
		}
	}
	slices.Sort(want)
	got := make([]string, len(rows))
	for i, r := range rows {
		got[i] = r.Key
	}
	if !slices.Equal(got, want) {
		rt.Fatalf("ListOpen = %v, want sorted %v", got, want)
	}
	if len(want) >= 2 {
		m.hits["listed_multi"]++
	}
}

func (m *boundaryWaitMachine) Check(rt *rapid.T) {
	m.List(rt)
}

func TestRapidBoundaryWaitStoreStateMachine(t *testing.T) {
	hits := map[string]int{}
	keys := []string{
		"dw1_00000000000000000000000000000001",
		"dw1_00000000000000000000000000000002",
		"dw1_00000000000000000000000000000003",
		"dw1_00000000000000000000000000000004",
	}
	rapid.Check(t, func(rt *rapid.T) {
		st := newRapidMemoryStore()
		ws, err := NewWaitStore(st, errors.New("missing"), func(r *boundaryWaitRec) (string, *time.Time, bool) {
			return r.Key, &r.Stamp, r.Open
		})
		if err != nil {
			rt.Fatal(err)
		}
		sm := &boundaryWaitMachine{
			ws:    ws,
			keys:  keys,
			model: map[string]boundaryWaitRec{},
			hits:  hits,
		}
		rt.Repeat(rapid.StateMachineActions(sm))
	})
	requireBoundaryHits(t, hits, "inserted", "dup_insert", "updated_open", "closed", "listed_multi", "nil_mutate_rejected")
}

func TestRapidBoundaryResolveWaitMachineAndSettled(t *testing.T) {
	hits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		scenario := rapid.IntRange(0, 4).Draw(rt, "scenario")
		switch scenario {
		case 0:
			id, err := ResolveWaitMachine("caller", "Unique Box", nil, nil,
				fakeWaitDevices{list: []devices.Summary{{ID: "box-1", Name: "Unique Box"}}}, nil)
			if err != nil || id != "box-1" {
				rt.Fatalf("unique name: id=%q err=%v", id, err)
			}
			hits["resolved_unique_name"]++
		case 1:
			id, err := ResolveWaitMachine("caller", "uid-unique", nil, nil, fakeWaitDevices{},
				fakeWaitPhysical{views: []devices.View{{Summary: devices.Summary{ID: "box-2"}, Info: proto.NodeInfo{MachineUID: "uid-unique"}}}})
			if err != nil || id != "box-2" {
				rt.Fatalf("unique uid: id=%q err=%v", id, err)
			}
			hits["resolved_unique_uid"]++
		case 2:
			id, err := ResolveWaitMachine("caller", "Shared Name", nil, nil,
				fakeWaitDevices{list: []devices.Summary{{ID: "b1", Name: "Shared Name"}, {ID: "b2", Name: "Shared Name"}}}, nil)
			if err == nil || id != "" {
				rt.Fatalf("ambiguous name resolved: id=%q err=%v", id, err)
			}
			hits["rejected_ambiguous_name"]++
		case 3:
			id, err := ResolveWaitMachine("caller", "uid-dup", nil, nil, fakeWaitDevices{},
				fakeWaitPhysical{views: []devices.View{
					{Summary: devices.Summary{ID: "b1"}, Info: proto.NodeInfo{MachineUID: "uid-dup"}},
					{Summary: devices.Summary{ID: "b2"}, Info: proto.NodeInfo{MachineUID: "uid-dup"}},
				}})
			if err == nil || id != "" {
				rt.Fatalf("ambiguous uid resolved: id=%q err=%v", id, err)
			}
			hits["rejected_ambiguous_uid"]++
		default:
			id, err := ResolveWaitMachine("caller", "Empty ID Box", nil, nil,
				fakeWaitDevices{list: []devices.Summary{{ID: "", Name: "Empty ID Box"}}}, nil)
			if err == nil || id != "" {
				rt.Fatalf("empty ID matched: id=%q err=%v", id, err)
			}
			hits["rejected_empty_id"]++
		}

		// SettledTodo slice isolation and empty owner rejection.
		now := time.Unix(1000, 0)
		crit := []string{rapid.SampledFrom([]string{"c1", "c2"}).Draw(rt, "crit")}
		orig := crit[0]
		ag := []SettledAgent{NewSettledAgent("box", "s1", true, now)}
		todo := NewSettledTodo("t1", "p", false, "").WithSupervision("", false, 1, now, crit).WithAgents(ag)
		crit[0] = "tampered"
		ag[0] = NewSettledAgent("evil", "s2", true, now)
		got, ok := todo.Criteria("box", "s1")
		if !ok || len(got) != 1 || got[0] != orig {
			rt.Fatalf("slice isolation failed: got=%v ok=%v want %q", got, ok, orig)
		}
		hits["settled_isolated"]++

		emptyM := rapid.SampledFrom([]string{"", "box"}).Draw(rt, "emptyM")
		emptyS := ""
		if emptyM == "box" {
			emptyS = ""
		}
		if OwnsAgent(false, []SettledAgent{NewSettledAgent(emptyM, emptyS, true, now)}, emptyM, emptyS) {
			rt.Fatalf("empty identity (%q,%q) claimed ownership", emptyM, emptyS)
		}
		hits["empty_owner_rejected"]++
	})
	requireBoundaryHits(t, hits,
		"resolved_unique_name", "resolved_unique_uid", "rejected_ambiguous_name",
		"rejected_ambiguous_uid", "rejected_empty_id", "settled_isolated", "empty_owner_rejected")
}

func TestRapidBoundaryRecoveryEligibilityAlignment(t *testing.T) {
	hits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		scenario := rapid.IntRange(0, 7).Draw(rt, "scenario")
		checkOK, claimOK, hasHandoff := true, true, true
		status := assistantwire.TodoHandoffDeliveryStatus(rapid.SampledFrom([]string{"unknown", "pending", "rejected"}).Draw(rt, "nonAcceptedStatus"))
		hasID, hasTodoID, hasTargetMachine, hasTargetSession := true, true, true, true

		switch scenario {
		case 0:
			switch rapid.IntRange(0, 2).Draw(rt, "closedGate") {
			case 0:
				checkOK = false
			case 1:
				claimOK = false
			default:
				hasHandoff = false
			}
		case 1:
			// Complete non-accepted handoff eligible for recovery.
		case 2:
			status = "accepted"
		case 3:
			hasTargetMachine = false
		case 4:
			hasTargetSession = false
		case 5:
			hasTodoID = false
		case 6:
			hasID = false
		default:
			checkOK = rapid.Bool().Draw(rt, "arbCheckOK")
			claimOK = rapid.Bool().Draw(rt, "arbClaimOK")
			hasHandoff = rapid.Bool().Draw(rt, "arbHasHandoff")
			status = assistantwire.TodoHandoffDeliveryStatus(rapid.SampledFrom([]string{"unknown", "pending", "rejected", "accepted"}).Draw(rt, "arbStatus"))
			hasID = rapid.Bool().Draw(rt, "arbHasID")
			hasTodoID = rapid.Bool().Draw(rt, "arbHasTodoID")
			hasTargetMachine = rapid.Bool().Draw(rt, "arbHasTargetMachine")
			hasTargetSession = rapid.Bool().Draw(rt, "arbHasTargetSession")
		}

		var check func(context.Context) error
		if checkOK {
			check = func(context.Context) error { return nil }
		}
		var h *assistantwire.TodoContextHandoff
		if hasHandoff {
			h = &assistantwire.TodoContextHandoff{DeliveryStatus: status}
			if hasID {
				h.ID = "h1"
			}
			if hasTodoID {
				h.TodoID = "t1"
			}
			if hasTargetMachine {
				h.TargetMachine = "box"
			}
			if hasTargetSession {
				h.TargetSession = "s2"
			}
		}

		complete := h != nil && h.TodoID != "" && h.ID != "" && h.TargetMachine != "" && h.TargetSession != ""
		wantNeeds := check != nil && claimOK && complete && h.DeliveryStatus != "accepted"
		gotNeeds := NeedsRecover(check, claimOK, h)
		if gotNeeds != wantNeeds {
			rt.Fatalf("NeedsRecover=%v want %v (checkOK=%v claimOK=%v h=%+v)", gotNeeds, wantNeeds, checkOK, claimOK, h)
		}

		calls := 0
		st := &countingRecoverStore{onRecover: func() { calls++ }}
		err := Recover(context.Background(), st, h)
		if complete {
			if err != nil || calls != 1 {
				rt.Fatalf("Recover complete row err=%v calls=%d (h=%+v)", err, calls, h)
			}
		} else {
			if !errors.Is(err, ErrRejected) || calls != 0 {
				rt.Fatalf("Recover incomplete row err=%v calls=%d (h=%+v)", err, calls, h)
			}
		}
		if gotNeeds && (err != nil || calls != 1) {
			rt.Fatalf("NeedsRecover selected unrecoverable row: err=%v calls=%d h=%+v", err, calls, h)
		}

		if scenario == 7 {
			hits["arbitrary_combo"]++
		}
		switch {
		case gotNeeds:
			hits["eligible_recovered"]++
		case !checkOK || !claimOK || !hasHandoff:
			hits["gate_closed"]++
		case h.DeliveryStatus == "accepted" && complete:
			hits["already_accepted"]++
		case h.TodoID != "" && h.ID != "" && h.TargetMachine == "" && h.TargetSession != "":
			hits["missing_target_machine"]++
		case h.TodoID != "" && h.ID != "" && h.TargetMachine != "" && h.TargetSession == "":
			hits["missing_target_session"]++
		case h.TodoID == "" && h.ID != "" && h.TargetMachine != "" && h.TargetSession != "":
			hits["missing_todo_id"]++
		case h.TodoID != "" && h.ID == "" && h.TargetMachine != "" && h.TargetSession != "":
			hits["missing_handoff_id"]++
		}
	})
	requireBoundaryHits(t, hits,
		"eligible_recovered", "gate_closed", "already_accepted",
		"missing_target_machine", "missing_target_session", "missing_todo_id", "missing_handoff_id", "arbitrary_combo")
}

func TestRapidBoundaryTurnFollowFlagsAndSamplesDeterminism(t *testing.T) {
	hits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		switch rapid.IntRange(0, 2).Draw(rt, "cmdKind") {
		case 0:
			cmd := rapid.SampledFrom([]string{
				"tail -F /tmp/a.log",
				"tail -f /tmp/a.log",
				"tail -qf /tmp/a.log",
				"tail -20f /tmp/a.log",
				"tail\t-f /tmp/a.log",
				"tail '-F' /tmp/a.log",
				"tail --follow=name /tmp/a.log",
				"rg\t-f pats file.go",
			}).Draw(rt, "badCmd")
			raw, _ := json.Marshal(cmd)
			if knownRead("Bash", map[string]json.RawMessage{"command": raw}) {
				rt.Fatalf("follow/flag command admitted as read: %q", cmd)
			}
			hits["follow_rejected"]++
		case 1:
			cmd := rapid.SampledFrom([]string{
				"grep -fpatterns.txt input",
				"rg -fpatterns.txt input",
				"grep -f=patterns.txt input",
				"grep -ifpatterns.txt input",
				"rg -ifpatterns.txt input",
				"grep -rifpatterns.txt dir",
				"rg -Sfpatterns.txt input",
				"grep '-fpatterns.txt' input",
				"rg \"-ifpatterns.txt\" input",
				"grep --file patterns.txt input",
				"rg --file=patterns.txt input",
			}).Draw(rt, "attachedFCmd")
			raw, _ := json.Marshal(cmd)
			if knownRead("Bash", map[string]json.RawMessage{"command": raw}) {
				rt.Fatalf("attached -f command admitted as read: %q", cmd)
			}
			hits["attached_f_rejected"]++
		default:
			cmd := rapid.SampledFrom([]string{
				"tail -n 20 /tmp/f-file.log",
				"grep -F fixed /tmp/a.txt",
				"rg needle server/internal",
				"rg --files server/internal",
				"grep -- -fpatterns.txt input",
				"cat /tmp/a.txt",
			}).Draw(rt, "goodCmd")
			raw, _ := json.Marshal(cmd)
			if !knownRead("Bash", map[string]json.RawMessage{"command": raw}) {
				rt.Fatalf("safe read command rejected: %q", cmd)
			}
			hits["read_allowed"]++
		}

		// Samples determinism across mixed timezones and tied triggers.
		st := newRapidMemoryStore()
		trig := Digest("t")
		ev1 := Digest("e1")
		r1, r2 := Digest("r1"), Digest("r2")
		nRows := rapid.IntRange(2, 4).Draw(rt, "nRows")
		zones := []string{"2026-12-27T10:00:00Z", "2026-12-27T18:00:00+08:00", "2026-12-27T05:00:00-05:00"}
		for i := range nRows {
			fail := Digest(fmt.Sprintf("f-%d", i))
			row := sample{
				Version: 2, Observed: zones[i%len(zones)], Task: Digest("task"), Attempt: Digest("att"),
				Trigger: trig, Failure: fail, Signal: "stalled", Pattern: "repeated_conclusion",
				Evidence: []string{ev1, trig}, Rounds: []string{r1, r2}, Proposal: "keep", Action: "keep",
			}
			_ = st.PutSetting(context.Background(), samplePrefix+fail, row)
		}
		first, err := Samples(context.Background(), st)
		if err != nil {
			rt.Fatal(err)
		}
		if !strings.Contains(first, `"first_stall_at":"2026-12-27T10:00:00Z"`) {
			rt.Fatalf("non-UTC first_stall_at: %s", first)
		}
		second, err := Samples(context.Background(), st)
		if err != nil || second != first {
			rt.Fatalf("Samples non-deterministic: %s vs %s (err=%v)", first, second, err)
		}
		hits["samples_deterministic_tie"]++
	})
	requireBoundaryHits(t, hits, "read_allowed", "follow_rejected", "attached_f_rejected", "samples_deterministic_tie")
}
