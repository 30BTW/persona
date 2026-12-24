package taskapp

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

func TestExternalNewWorkReservesNoTodoForSupervisor(t *testing.T) {
	now := time.Now()
	dir := w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: "direction"}
	for _, route := range []w.ExternalDeliveryRoute{w.ExternalDeliveryAuto, w.ExternalDeliverySupervisorFirst} {
		policy := w.ExternalPolicy{DeliveryRoute: &route, NewItemPolicy: new(w.ExternalNewItemPolicy("auto_todo"))}
		candidate := NewExternalCandidate(dir, "", "", "active", policy, true, false, now)
		sel := NewExternalSelection(w.ExternalRef{}, []ExternalCandidate{candidate}, nil, now, false)
		work := w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "event"}}
		plan, err := ExternalPlanFromVerdict(work, sel, "new", nil, nil)
		if err != nil || plan.Owner == nil || plan.Owner.Scope != dir || plan.Ask {
			t.Fatalf("plan=%+v err=%v", plan, err)
		}
		review := route == w.ExternalDeliverySupervisorFirst
		if plan.Owner.AutoTodo == review || (plan.Owner.Target == dir) != review {
			t.Fatalf("route=%q owner=%+v", route, plan.Owner)
		}
	}
}

func TestExternalNewWorkPolicyAndAmbiguityMatrix(t *testing.T) {
	now := time.Now()
	dirA := w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: "dir-a"}
	dirB := w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: "dir-b"}
	fyiDir := w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: "dir-fyi"}
	pol := func(route w.ExternalDeliveryRoute, nip *w.ExternalNewItemPolicy) w.ExternalPolicy {
		return w.ExternalPolicy{DeliveryRoute: &route, NewItemPolicy: nip}
	}
	ask := new(w.ExternalNewItemPolicy("ask_owner"))
	auto := new(w.ExternalNewItemPolicy("auto_todo"))
	unknown := new(w.ExternalNewItemPolicy("custom_unknown"))

	cases := []struct {
		name      string
		cands     []ExternalCandidate
		work      w.ExternalInboxWork
		wantAsk   bool
		wantOwner *w.ExternalInboxTarget
		wantAuto  bool
	}{
		{
			name:      "unique direct auto_todo creates auto_todo target",
			cands:     []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, auto), true, false, now)},
			work:      w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev0"}},
			wantOwner: &dirA,
			wantAuto:  true,
		},
		{
			name:      "unique auto_todo + supervisor_first routes to supervisor without auto_todo",
			cands:     []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, auto), true, false, now)},
			work:      w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev0b"}},
			wantOwner: &dirA,
		},
		{
			name:    "unique auto_todo + supervisor_first with shared cursor falls back to ask",
			cands:   []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, auto), true, false, now)},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev0c", SharedCursor: true}},
			wantAsk: true,
		},
		{
			name:      "unique ask_owner + supervisor_first routes to supervisor without auto_todo",
			cands:     []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, ask), true, false, now)},
			work:      w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev1"}},
			wantOwner: &dirA,
		},
		{
			name:      "unique nil policy + supervisor_first defaults to ask_owner screening",
			cands:     []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, nil), true, false, now)},
			work:      w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev2"}},
			wantOwner: &dirA,
		},
		{
			name:    "unique ask_owner + supervisor_first with shared cursor falls back to ask",
			cands:   []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, ask), true, false, now)},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev3", SharedCursor: true}},
			wantAsk: true,
		},
		{
			name:    "unique ask_owner + supervisor_first with manual task falls back to ask",
			cands:   []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, ask), true, false, now)},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev3b", ManualTask: "todo_manual"}},
			wantAsk: true,
		},
		{
			name:    "unique ask_owner + supervisor_first with watch only falls back to ask",
			cands:   []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, ask), true, false, now)},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev3c", WatchOnly: true}},
			wantAsk: true,
		},
		{
			name:    "unknown policy + supervisor_first falls back to ask",
			cands:   []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, unknown), true, false, now)},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev3d"}},
			wantAsk: true,
		},
		{
			name:    "unique ask_owner + auto route preserves ask",
			cands:   []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, ask), true, false, now)},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev4"}},
			wantAsk: true,
		},
		{
			name: "unique supervisor_first owner plus fyi direction routes to owner",
			cands: []ExternalCandidate{
				NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, ask), true, false, now),
				NewExternalCandidate(fyiDir, "", "", "active", pol(w.ExternalDeliveryAuto, ask), false, false, now),
			},
			work:      w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev5"}},
			wantOwner: &dirA,
		},
		{
			name: "two supervisor_first ask_owner directions are ambiguous",
			cands: []ExternalCandidate{
				NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, ask), true, false, now),
				NewExternalCandidate(dirB, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, ask), true, false, now),
			},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev6"}},
			wantAsk: true,
		},
		{
			name: "mixed auto_todo and ask_owner directions are ambiguous (order A,B)",
			cands: []ExternalCandidate{
				NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, auto), true, false, now),
				NewExternalCandidate(dirB, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, ask), true, false, now),
			},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev7"}},
			wantAsk: true,
		},
		{
			name: "mixed auto_todo and ask_owner directions are ambiguous (order B,A)",
			cands: []ExternalCandidate{
				NewExternalCandidate(dirB, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, ask), true, false, now),
				NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, auto), true, false, now),
			},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev8"}},
			wantAsk: true,
		},
		{
			name: "mixed direct auto_todo and direct ask_owner directions are ambiguous",
			cands: []ExternalCandidate{
				NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, auto), true, false, now),
				NewExternalCandidate(dirB, "", "", "active", pol(w.ExternalDeliveryAuto, ask), true, false, now),
			},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev9"}},
			wantAsk: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sel := NewExternalSelection(w.ExternalRef{}, tc.cands, nil, now, false)
			plan, err := ExternalPlanFromVerdict(tc.work, sel, "new", nil, nil)
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if plan.Ask != tc.wantAsk {
				t.Fatalf("plan.Ask=%v want=%v (plan=%+v)", plan.Ask, tc.wantAsk, plan)
			}
			if tc.wantOwner == nil {
				if plan.Owner != nil {
					t.Fatalf("expected nil owner, got %+v", plan.Owner)
				}
				return
			}
			if plan.Owner == nil || plan.Owner.Scope != *tc.wantOwner || plan.Owner.AutoTodo != tc.wantAuto {
				t.Fatalf("unexpected owner: %+v want scope=%+v auto=%v", plan.Owner, *tc.wantOwner, tc.wantAuto)
			}
			if tc.wantAuto && plan.Owner.Target.Kind != w.ExternalTargetTodo {
				t.Fatalf("expected auto_todo target kind todo, got %+v", plan.Owner.Target)
			}
		})
	}

	// Resumed AutoTodo delivery must be rejected by DeliveryTime if a second owning direction appears.
	autoOwner := w.ExternalInboxDelivery{
		Target:   w.ExternalInboxTarget{Kind: w.ExternalTargetTodo, ID: "todo_ev0"},
		Scope:    dirA,
		AutoTodo: true,
	}
	uniqueSel := NewExternalSelection(w.ExternalRef{}, []ExternalCandidate{
		NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, auto), true, false, now),
	}, nil, now, false)
	if _, ok := uniqueSel.DeliveryTime(autoOwner, true); !ok {
		t.Fatal("expected unique auto_todo direction to be allowed")
	}
	ambiguousSel := NewExternalSelection(w.ExternalRef{}, []ExternalCandidate{
		NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, auto), true, false, now),
		NewExternalCandidate(dirB, "", "", "active", pol(w.ExternalDeliveryAuto, ask), true, false, now),
	}, nil, now, false)
	if _, ok := ambiguousSel.DeliveryTime(autoOwner, true); ok {
		t.Fatal("expected DeliveryTime to reject resumed AutoTodo when a second owning direction exists")
	}
}

func TestExternalReviewReservationRequiresCurrentScopedMove(t *testing.T) {
	now := time.Now()
	ref := w.ExternalRef{Provider: "push", Container: w.ExternalRefNode{Kind: "source", ID: "push"}}
	policy := w.ExternalPolicy{Mode: new(w.ExternalForwardMode("realtime")), ActionRole: new(w.ExternalActionRole("owner")), DeliveryRoute: new(w.ExternalDeliverySupervisorFirst)}
	routes := ExternalRoutes{config: w.ExternalRoutingConfiguration{
		Lookup:   w.ExternalBindingLookup{Matches: []w.ExternalBindingMatch{{ExternalRef: ref, BindingID: "binding", TargetKind: "direction", TargetID: "review"}}},
		Bindings: []w.ExternalBinding{{ID: "binding", ExternalBindingInput: w.ExternalBindingInput{ExternalRef: ref, TargetKind: "direction", TargetID: "review", Policy: policy}}},
	}}
	for _, tc := range []struct {
		name          string
		watch, shared bool
		cursor, asked string
		want          bool
	}{
		{"current", false, false, "move", "", true},
		{"watch only", true, false, "move", "", false},
		{"shared", false, true, "move", "", false},
		{"stale", false, false, "old", "", false},
		{"answered", false, false, "move", "event", false},
	} {
		event := w.ExternalInboxEvent{Key: "event", Cursor: tc.cursor, Ref: ref, Path: []w.ExternalRef{ref}, WatchOnly: tc.watch, SharedCursor: tc.shared}
		key, at := routes.SupervisorReview([]w.ExternalInboxEvent{event}, "move", tc.asked, now)
		if (key == "event") != tc.want || tc.want && !at.Equal(now) {
			t.Fatalf("%s: key %q at %v", tc.name, key, at)
		}
	}
}

type fakeDispatchStore struct {
	work   []w.ExternalInboxWork
	owners []w.ExternalInboxDelivery
	saved  []w.ExternalInboxPlan
	done   bool
}

func (s *fakeDispatchStore) ReadyExternalInboxEvents(context.Context, time.Time, int) ([]w.ExternalInboxWork, error) {
	return s.work, nil
}
func (s *fakeDispatchStore) RenewExternalInboxSweepLease(context.Context, *db.ManagerBackgroundLease, time.Duration) error {
	return nil
}
func (s *fakeDispatchStore) SaveExternalInboxProgress(_ context.Context, _ string, _ time.Time, plan *w.ExternalInboxPlan, done bool) error {
	if plan != nil {
		cp := *plan
		if plan.Owner != nil {
			o := *plan.Owner
			cp.Owner = &o
		}
		s.saved = append(s.saved, cp)
	}
	s.done = done
	return nil
}
func (s *fakeDispatchStore) RecentExternalInboxOwners(context.Context, w.ExternalRef, string) ([]w.ExternalInboxDelivery, error) {
	return s.owners, nil
}

type sentOwnerCall struct {
	dest  w.ExternalInboxDelivery
	route w.ExternalDeliveryRoute
}

type fakeDispatchHost struct {
	selections  []ExternalSelection
	selIdx      int
	verdict     w.ExternalVerdict
	active      bool
	todoExists  bool
	triageCalls int
	sentOwners  []sentOwnerCall
	classified  []string
	offered     int
}

func (h *fakeDispatchHost) Visibility(context.Context) (*w.InboxVisibilityConfig, error) {
	return &w.InboxVisibilityConfig{}, nil
}
func (h *fakeDispatchHost) LoadTodos(context.Context) error { return nil }
func (h *fakeDispatchHost) Gate(context.Context, w.ExternalInboxWork, *w.InboxVisibilityConfig) (string, error) {
	return "", nil
}
func (h *fakeDispatchHost) Select(context.Context, w.ExternalInboxWork) (ExternalSelection, error) {
	i := h.selIdx
	if i >= len(h.selections) {
		i = len(h.selections) - 1
	}
	h.selIdx++
	return h.selections[i], nil
}
func (h *fakeDispatchHost) Watches(context.Context, time.Time, w.ExternalInboxWork, []w.ExternalWatch) error {
	return nil
}
func (h *fakeDispatchHost) Triage(context.Context, w.ExternalTriageInput) ([]w.ExternalVerdict, error) {
	h.triageCalls++
	return []w.ExternalVerdict{h.verdict}, nil
}
func (h *fakeDispatchHost) Classify(_ context.Context, _ w.ExternalInboxWork, tier string) error {
	h.classified = append(h.classified, tier)
	return nil
}
func (h *fakeDispatchHost) Active(context.Context, w.ExternalInboxDelivery) bool { return h.active }
func (h *fakeDispatchHost) TodoExists(w.ExternalTargetID) bool                   { return h.todoExists }
func (h *fakeDispatchHost) SendOwner(_ context.Context, _ w.ExternalInboxWork, d *w.ExternalInboxDelivery, route w.ExternalDeliveryRoute, _ func() error) error {
	h.sentOwners = append(h.sentOwners, sentOwnerCall{dest: *d, route: route})
	return nil
}
func (h *fakeDispatchHost) RecordFYI(context.Context, w.ExternalInboxWork, w.ExternalInboxDelivery) error {
	return nil
}
func (h *fakeDispatchHost) OfferTodo(context.Context, w.ExternalInboxWork) error {
	h.offered++
	return nil
}

func drawPolicy(rt *rapid.T, label string) w.ExternalPolicy {
	route := rapid.SampledFrom([]w.ExternalDeliveryRoute{
		w.ExternalDeliveryAuto, w.ExternalDeliverySupervisorFirst,
	}).Draw(rt, label+"_route")
	nipKind := rapid.SampledFrom([]string{"nil", "ask_owner", "auto_todo", "unknown"}).Draw(rt, label+"_nip")
	var nip *w.ExternalNewItemPolicy
	if nipKind != "nil" {
		v := w.ExternalNewItemPolicy(nipKind)
		nip = &v
	}
	return w.ExternalPolicy{DeliveryRoute: &route, NewItemPolicy: nip}
}

func drawDirections(rt *rapid.T, label string, now time.Time, allowFuture bool) []ExternalCandidate {
	ids := []w.ExternalTargetID{"dir-a", "dir-b", "dir-c"}
	n := rapid.IntRange(0, len(ids)).Draw(rt, label+"_n")
	cands := make([]ExternalCandidate, 0, n)
	for i := range n {
		owner := rapid.Bool().Draw(rt, label+"_owner")
		at := now
		if allowFuture && rapid.Bool().Draw(rt, label+"_future") {
			at = now.Add(time.Hour)
		}
		target := w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: ids[i]}
		cands = append(cands, NewExternalCandidate(target, "", "", "active", drawPolicy(rt, label), owner, false, at))
	}
	return cands
}

func uniqueDirectAutoTodoScope(sel ExternalSelection) (w.ExternalInboxTarget, bool) {
	var match *ExternalCandidate
	for i := range sel.candidates {
		c := &sel.candidates[i]
		if !c.owner || c.target.Kind != w.ExternalTargetDirection {
			continue
		}
		if match != nil {
			return w.ExternalInboxTarget{}, false
		}
		match = c
	}
	if match == nil || match.policy.NewItemPolicy == nil || *match.policy.NewItemPolicy != "auto_todo" {
		return w.ExternalInboxTarget{}, false
	}
	if sel.DeliveryRoute(match.Recipient()) == w.ExternalDeliverySupervisorFirst {
		return w.ExternalInboxTarget{}, false
	}
	return match.target, true
}

func TestExternalDispatchResumedAuthorityProperty(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	rapid.Check(t, func(rt *rapid.T) {
		scopeID := rapid.SampledFrom([]w.ExternalTargetID{"dir-a", "dir-b"}).Draw(rt, "scope")
		scope := w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: scopeID}
		autoTodo := rapid.Bool().Draw(rt, "auto_todo")
		tried := rapid.Bool().Draw(rt, "tried")
		delivered := rapid.Bool().Draw(rt, "delivered")
		shared := rapid.Bool().Draw(rt, "shared")
		manual := w.TaskID(rapid.SampledFrom([]string{"", "todo_manual"}).Draw(rt, "manual"))
		readyMode := rapid.SampledFrom([]string{"zero", "due", "future"}).Draw(rt, "ready")

		owner := w.ExternalInboxDelivery{Target: scope, Scope: scope, AutoTodo: autoTodo, Tried: tried, Delivered: delivered}
		if autoTodo {
			owner.Target = w.ExternalInboxTarget{Kind: w.ExternalTargetTodo, ID: "todo_ev"}
		}
		plan := w.ExternalInboxPlan{Admitted: true, Owner: &owner}
		work := w.ExternalInboxWork{
			ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev", SharedCursor: shared, ManualTask: manual},
			Plan:               &plan,
		}
		cands := drawDirections(rt, "refreshed", now, true)
		var readyAt time.Time
		switch readyMode {
		case "due":
			readyAt = now
		case "future":
			readyAt = now.Add(time.Hour)
		}
		sel := NewExternalSelection(w.ExternalRef{}, cands, nil, readyAt, false)
		store := &fakeDispatchStore{work: []w.ExternalInboxWork{work}}
		host := &fakeDispatchHost{selections: []ExternalSelection{sel}}
		if err := DispatchExternalInbox(context.Background(), host, store, &triagepace.Book{}, nil, now); err != nil {
			rt.Fatalf("unexpected error: %v", err)
		}

		if delivered {
			if len(host.sentOwners) != 0 {
				rt.Fatalf("delivered owner must not send again: %+v", host.sentOwners)
			}
			return
		}
		if tried {
			if len(host.sentOwners) != 1 {
				rt.Fatalf("tried owner must always reconcile via SendOwner even when policy changes, got %d", len(host.sentOwners))
			}
			return
		}

		// Unattempted, undelivered owner:
		delivAt, allowed := sel.DeliveryTime(owner, true)
		if !allowed {
			if len(host.sentOwners) != 0 {
				rt.Fatalf("disallowed unattempted owner must not call SendOwner: %+v", host.sentOwners)
			}
			if autoTodo {
				if readyMode == "due" && host.offered != 1 {
					rt.Fatalf("disallowed auto_todo with due ReadyAt must offer confirmation, offered=%d", host.offered)
				}
				if readyMode == "zero" && !shared && manual == "" && len(host.classified) != 1 {
					rt.Fatalf("disallowed auto_todo with zero ReadyAt must classify action, classified=%v", host.classified)
				}
			} else if !shared && manual == "" && len(host.classified) != 1 {
				rt.Fatalf("disallowed non-auto owner must classify action, classified=%v", host.classified)
			}
			return
		}

		if delivAt.After(now) {
			if len(host.sentOwners) != 0 {
				rt.Fatalf("future DeliveryTime must wait, sent=%+v", host.sentOwners)
			}
			return
		}
		if len(host.sentOwners) != 1 {
			rt.Fatalf("allowed due owner must deliver once, sent=%+v", host.sentOwners)
		}
		if host.sentOwners[0].dest.AutoTodo && host.sentOwners[0].route != w.ExternalDeliverySupervisorFirst {
			uniqScope, ok := uniqueDirectAutoTodoScope(sel)
			if !ok || uniqScope != scope {
				rt.Fatalf("unauthorized AutoTodo delivery slipped through: scope=%+v cands=%+v", scope, cands)
			}
		}
	})
}

func TestExternalDispatchTriageFlipAndCoalesceProperty(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	existingTodo := w.ExternalInboxTarget{Kind: w.ExternalTargetTodo, ID: "todo_existing"}
	todoCand := NewExternalCandidate(existingTodo, "Existing", "", "active",
		w.ExternalPolicy{DeliveryRoute: new(w.ExternalDeliveryAuto)}, true, false, now)

	rapid.Check(t, func(rt *rapid.T) {
		preDirs := drawDirections(rt, "pre", now, false)
		postDirs := drawDirections(rt, "post", now, false)
		preSel := NewExternalSelection(w.ExternalRef{}, append(append([]ExternalCandidate{}, preDirs...), todoCand), nil, now, false)
		postSel := NewExternalSelection(w.ExternalRef{}, append(append([]ExternalCandidate{}, postDirs...), todoCand), nil, now, false)

		shared := rapid.Bool().Draw(rt, "shared")
		manual := w.TaskID(rapid.SampledFrom([]string{"", "todo_manual"}).Draw(rt, "manual"))
		hasPrior := rapid.Bool().Draw(rt, "has_prior")
		var owners []w.ExternalInboxDelivery
		todoExists := false
		if hasPrior {
			pScope := w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: rapid.SampledFrom([]w.ExternalTargetID{"dir-a", "dir-b"}).Draw(rt, "prior_scope")}
			pAuto := rapid.Bool().Draw(rt, "prior_auto")
			pDeliv := rapid.Bool().Draw(rt, "prior_deliv")
			todoExists = rapid.Bool().Draw(rt, "todo_exists")
			pTarget := pScope
			if pAuto {
				pTarget = w.ExternalInboxTarget{Kind: w.ExternalTargetTodo, ID: "todo_prior"}
			}
			owners = append(owners, w.ExternalInboxDelivery{Target: pTarget, Scope: pScope, AutoTodo: pAuto, Delivered: pDeliv})
		}

		work := w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev", SharedCursor: shared, ManualTask: manual}}
		store := &fakeDispatchStore{work: []w.ExternalInboxWork{work}, owners: owners}
		host := &fakeDispatchHost{
			selections: []ExternalSelection{preSel, postSel},
			verdict:    w.ExternalVerdict{Disposition: "new"},
			active:     hasPrior,
			todoExists: todoExists,
		}
		if err := DispatchExternalInbox(context.Background(), host, store, &triagepace.Book{}, nil, now); err != nil {
			rt.Fatalf("unexpected error: %v", err)
		}
		if host.triageCalls != 1 {
			rt.Fatalf("expected triage to execute once, got %d", host.triageCalls)
		}

		// Invariant 1: Direct AutoTodo delivery NEVER occurs unless BOTH pre and post authorize it
		// (or an active uncreated prior.AutoTodo was authorized in postSel when coalescing).
		for _, call := range host.sentOwners {
			if call.dest.AutoTodo && call.route != w.ExternalDeliverySupervisorFirst {
				postScope, postOK := uniqueDirectAutoTodoScope(postSel)
				if !postOK || postScope != call.dest.Scope {
					rt.Fatalf("AutoTodo delivered without unique post-refresh authorization: call=%+v post=%+v", call, postDirs)
				}
				if !hasPrior || manual != "" {
					preScope, preOK := uniqueDirectAutoTodoScope(preSel)
					if !preOK || preScope != call.dest.Scope {
						rt.Fatalf("triage refresh escalated AutoTodo authority: call=%+v pre=%+v post=%+v", call, preDirs, postDirs)
					}
				}
			}
		}

		// Invariant 2: When preSel & postSel agree on a unique supervisor_first + ask_owner/nil direction
		// (and current non-shared, non-manual, no prior owner), it screens via supervisor without OfferTodo.
		if !hasPrior && !shared && manual == "" && len(preDirs) == 1 && len(postDirs) == 1 &&
			preDirs[0].owner && postDirs[0].owner && preDirs[0].target == postDirs[0].target &&
			preSel.DeliveryRoute(preDirs[0].Recipient()) == w.ExternalDeliverySupervisorFirst &&
			postSel.DeliveryRoute(postDirs[0].Recipient()) == w.ExternalDeliverySupervisorFirst &&
			(preDirs[0].policy.NewItemPolicy == nil || *preDirs[0].policy.NewItemPolicy == "ask_owner") &&
			(postDirs[0].policy.NewItemPolicy == nil || *postDirs[0].policy.NewItemPolicy == "ask_owner") {
			if len(host.sentOwners) != 1 || host.sentOwners[0].dest.AutoTodo || host.offered != 0 || len(host.classified) != 0 {
				rt.Fatalf("supervisor_first+ask_owner failed screening: sent=%+v offered=%d classified=%v", host.sentOwners, host.offered, host.classified)
			}
		}

		// Invariant 3: Deferred classification runs if coalescing moves a supervisor_first plan to Ask or non-supervisor route.
		if !shared && manual == "" && len(host.sentOwners) == 1 && host.sentOwners[0].route != w.ExternalDeliverySupervisorFirst {
			if len(host.classified) == 0 {
				rt.Fatalf("non-supervisor delivery missed action classification: sent=%+v", host.sentOwners)
			}
		}
	})
}

func TestExternalDispatchResumedAndTriageRegressions(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	dirA := w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: "dir-a"}
	dirB := w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: "dir-b"}
	existing := w.ExternalInboxTarget{Kind: w.ExternalTargetTodo, ID: "todo_existing"}
	pol := func(route w.ExternalDeliveryRoute, nip string) w.ExternalPolicy {
		p := w.ExternalPolicy{DeliveryRoute: &route}
		if nip != "" {
			v := w.ExternalNewItemPolicy(nip)
			p.NewItemPolicy = &v
		}
		return p
	}
	todoCand := NewExternalCandidate(existing, "", "", "active", pol(w.ExternalDeliveryAuto, ""), true, false, now)

	t.Run("resumed auto_todo becomes ambiguous when second owning direction appears", func(t *testing.T) {
		owner := w.ExternalInboxDelivery{
			Target: w.ExternalInboxTarget{Kind: w.ExternalTargetTodo, ID: "todo_ev"},
			Scope:  dirA, AutoTodo: true,
		}
		plan := w.ExternalInboxPlan{Admitted: true, Owner: &owner}
		work := w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev"}, Plan: &plan}
		sel := NewExternalSelection(w.ExternalRef{}, []ExternalCandidate{
			NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, "auto_todo"), true, false, now),
			NewExternalCandidate(dirB, "", "", "active", pol(w.ExternalDeliveryAuto, "ask_owner"), true, false, now),
		}, nil, now, false)
		store := &fakeDispatchStore{work: []w.ExternalInboxWork{work}}
		host := &fakeDispatchHost{selections: []ExternalSelection{sel}}
		if err := DispatchExternalInbox(context.Background(), host, store, &triagepace.Book{}, nil, now); err != nil {
			t.Fatal(err)
		}
		if len(host.sentOwners) != 0 || host.offered != 1 {
			t.Fatalf("expected ambiguous resumed auto_todo to offer confirmation, sent=%+v offered=%d", host.sentOwners, host.offered)
		}
	})

	t.Run("triage policy flip both directions and direction swap never grant auto_todo", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			preDir  ExternalCandidate
			postDir ExternalCandidate
		}{
			{"auto_to_ask", NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, "auto_todo"), true, false, now),
				NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, "ask_owner"), true, false, now)},
			{"ask_to_auto", NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, "ask_owner"), true, false, now),
				NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, "auto_todo"), true, false, now)},
			{"direction_swap", NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, "auto_todo"), true, false, now),
				NewExternalCandidate(dirB, "", "", "active", pol(w.ExternalDeliveryAuto, "auto_todo"), true, false, now)},
		} {
			work := w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev"}}
			store := &fakeDispatchStore{work: []w.ExternalInboxWork{work}}
			host := &fakeDispatchHost{
				selections: []ExternalSelection{
					NewExternalSelection(w.ExternalRef{}, []ExternalCandidate{tc.preDir, todoCand}, nil, now, false),
					NewExternalSelection(w.ExternalRef{}, []ExternalCandidate{tc.postDir, todoCand}, nil, now, false),
				},
				verdict: w.ExternalVerdict{Disposition: "new"},
			}
			if err := DispatchExternalInbox(context.Background(), host, store, &triagepace.Book{}, nil, now); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if host.triageCalls != 1 || len(host.sentOwners) != 0 || host.offered != 1 {
				t.Fatalf("%s: triage=%d sent=%+v offered=%d", tc.name, host.triageCalls, host.sentOwners, host.offered)
			}
		}
	})

	t.Run("coalescing off supervisor_first triggers deferred action classification", func(t *testing.T) {
		dirCand := NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, "ask_owner"), true, false, now)
		prior := w.ExternalInboxDelivery{Target: dirB, Scope: dirB}
		work := w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev"}}
		store := &fakeDispatchStore{work: []w.ExternalInboxWork{work}, owners: []w.ExternalInboxDelivery{prior}}
		sel := NewExternalSelection(w.ExternalRef{}, []ExternalCandidate{dirCand, todoCand}, nil, now, false)
		host := &fakeDispatchHost{
			selections: []ExternalSelection{sel, sel},
			verdict:    w.ExternalVerdict{Disposition: "new"},
			active:     true,
		}
		if err := DispatchExternalInbox(context.Background(), host, store, &triagepace.Book{}, nil, now); err != nil {
			t.Fatal(err)
		}
		if len(host.sentOwners) != 0 || host.offered != 1 || len(host.classified) != 1 || host.classified[0] != tierAction {
			t.Fatalf("expected deferred action classification + confirmation, sent=%+v offered=%d classified=%v", host.sentOwners, host.offered, host.classified)
		}
	})

	t.Run("resumed tried owner reconciles even when policy revoked", func(t *testing.T) {
		owner := w.ExternalInboxDelivery{Target: dirA, Scope: dirA, Tried: true}
		plan := w.ExternalInboxPlan{Admitted: true, Owner: &owner}
		work := w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev"}, Plan: &plan}
		sel := NewExternalSelection(w.ExternalRef{}, nil, nil, now, false)
		store := &fakeDispatchStore{work: []w.ExternalInboxWork{work}}
		host := &fakeDispatchHost{selections: []ExternalSelection{sel}}
		if err := DispatchExternalInbox(context.Background(), host, store, &triagepace.Book{}, nil, now); err != nil {
			t.Fatal(err)
		}
		if len(host.sentOwners) != 1 || !host.sentOwners[0].dest.Tried {
			t.Fatalf("expected tried owner reconciliation call, got %+v", host.sentOwners)
		}
	})
}
