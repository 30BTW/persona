package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// chainPermission is an ordinary permission (no owner's word in it) raised by agent box/session.
func chainPermission(id, session string) proto.Interaction {
	now := time.Now()
	return proto.Interaction{ID: id, MachineID: "box", SessionID: session, Kind: proto.IxPermission, ToolName: "Bash",
		ToolInput: json.RawMessage(`{"command":"go test ./..."}`), CreatedAt: now, ExpiresAt: now.Add(48 * time.Hour)}
}

// pendingCard puts ix on the fleet as a pending card, as nodeInteraction does before it routes it.
func pendingCard(s *Service, ix proto.Interaction) *pending {
	p := &pending{ix: ix, done: make(chan proto.Resolution, 1)}
	s.fleet.mu.Lock()
	s.ixMapLocked()[ix.ID] = p
	s.fleet.mu.Unlock()
	return p
}

// chainState reads card p's route under the lock: where it waits, whether it parked, and whether the owner was told.
func chainState(s *Service, p *pending) (at string, onChain, parked, told bool, reminders int) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if p.route != nil {
		at, onChain, parked, reminders = p.route.at(), p.route.onChain, p.route.parked, p.route.reminders
	}
	return at, onChain, parked, p.told, reminders
}

// Step 3's hard boundary (design 3.3.2, G3): a dispatched agent's card climbs from its dispatching conversation through
// its space's lead to main and stops there; however many holds run out, it waits with main and never reaches the owner.
func TestChainCardClimbsToMainAndNeverReachesTheOwner(t *testing.T) {
	s := custodyWorld(t)
	ix := chainPermission("ix_chain", "by-research")
	p := pendingCard(s, ix)
	if !s.routeOnChain(ix) {
		t.Fatal("a dispatched agent's ordinary card did not go on its custody chain")
	}
	s.fleet.mu.Lock()
	ladder := slices.Clone(p.route.ladder)
	s.fleet.mu.Unlock()
	if want := []string{"research", "lead", "main"}; !slices.Equal(ladder, want) {
		t.Fatalf("chain rungs %v, want %v", ladder, want)
	}
	now := time.Now()
	var seen []string
	for i := range 3 * (askRemindMax + 3) {
		at, onChain, _, told, _ := chainState(s, p)
		if told || !onChain {
			t.Fatalf("tick %d: the card left its chain (told=%v onChain=%v)", i, told, onChain)
		}
		if len(seen) == 0 || seen[len(seen)-1] != at {
			seen = append(seen, at)
		}
		now = now.Add(askHoldFor + time.Minute)
		s.askTick(now)
	}
	at, _, parked, told, reminders := chainState(s, p)
	if at != "main" || !parked || told {
		t.Fatalf("after every hold ran out: at %q parked=%v told=%v, want parked with main and the owner never told", at, parked, told)
	}
	if reminders > askRemindMax {
		t.Fatalf("main was reminded %d times, more than %d", reminders, askRemindMax)
	}
	if want := []string{"research", "lead", "main"}; !slices.Equal(seen, want) {
		t.Fatalf("the card went through %v, want %v", seen, want)
	}
	// A turn of main's that ends without acting on the card keeps it with main too.
	s.fleet.mu.Lock()
	s.escalateChainCardWakeLocked(p, "main", now)
	if at, _, _, told, _ := chainState(s, p); at != "main" || told {
		t.Fatalf("a wake without action at main moved the card to %q (told=%v)", at, told)
	}
	// ask_escalate at main hands it on only for a card the owner must decide (why_owner).
	s.fleet.mu.Lock()
	if _, handled, err := s.escalateChainAskLocked(context.Background(), p, "main", escalation{}); !handled || err == nil ||
		!strings.Contains(err.Error(), "interaction_answer") {
		t.Fatalf("ask_escalate at main without why_owner: handled=%v err=%v, want refused", handled, err)
	}
	s.fleet.mu.Lock()
	_, handled, err := s.escalateChainAskLocked(context.Background(), p, "main", escalation{whyOwner: "spends money"})
	if handled || err != nil {
		t.Fatalf("ask_escalate at main with why_owner: handled=%v err=%v, want left to the owner's path", handled, err)
	}
	s.fleet.mu.Unlock()
}

// routedTo answers by custody: the dispatcher covers its agents, a lead its space's, main every agent; no one else. A
// rung below main that hands the card on goes one rung up.
func TestRoutedToFollowsTheCustodyChain(t *testing.T) {
	s := custodyWorld(t)
	research, loner := chainPermission("ix_research", "by-research"), chainPermission("ix_loner", "by-loner")
	p := pendingCard(s, research)
	pendingCard(s, loner)
	for _, ix := range []proto.Interaction{research, loner} {
		if !s.routeOnChain(ix) {
			t.Fatalf("%s not routed", ix.ID)
		}
	}
	for _, tc := range []struct {
		card, self string
		main, want bool
	}{
		{"ix_research", "research", false, true},
		{"ix_research", "lead", false, true},
		{"ix_research", "main", true, true},
		{"ix_research", "writing", false, false}, // another member of the space
		{"ix_research", "loner", false, false},
		{"ix_loner", "loner", false, true},
		{"ix_loner", "lead", false, false}, // loner is not in the lead's space
		{"ix_loner", "main", true, true},
	} {
		if _, ok := s.routedTo(tc.card, tc.self, tc.main); ok != tc.want {
			t.Errorf("routedTo(%s, %s) = %v, want %v", tc.card, tc.self, ok, tc.want)
		}
	}
	s.fleet.mu.Lock()
	if text, handled, err := s.escalateChainAskLocked(context.Background(), p, "research", escalation{}); !handled || err != nil ||
		!strings.Contains(text, "lead") {
		t.Fatalf("escalate from research: %q handled=%v err=%v", text, handled, err)
	}
	if at, _, _, told, _ := chainState(s, p); at != "lead" || told {
		t.Fatalf("after research handed it up: at %q told=%v, want lead", at, told)
	}
}

// Step 2: the owner's own card is off the chain, closing an agent in the asker's custody is not; nor is a hand-started one.
func TestOwnersOwnCardsStayOffTheChain(t *testing.T) {
	s := custodyWorld(t)
	ctx := context.Background()
	plain := chainPermission("ix_plain", "by-research")
	if s.ownersOwnCard(ctx, plain) || !s.chainCard(ctx, plain) {
		t.Fatal("an ordinary permission of a dispatched agent must climb its chain")
	}
	proposal := plain
	proposal.OwnerProposal = true
	if !s.ownersOwnCard(ctx, proposal) || s.chainCard(ctx, proposal) {
		t.Fatal("an owner proposal is the owner's own")
	}
	byHand := chainPermission("ix_hand", "started-by-hand")
	if s.chainCard(ctx, byHand) {
		t.Fatal("an agent no party started is not on a chain")
	}
	archive := func(target string) proto.Interaction {
		ix := chainPermission("ix_archive_"+target, "by-research")
		ix.ToolName = "mcp__persona__agent_archive"
		ix.ToolInput = json.RawMessage(`{"machine":"box","session_id":"` + target + `","close":true}`)
		return ix
	}
	if !s.releaseWithinCustody(ctx, archive("helper")) || s.ownersOwnCard(ctx, archive("helper")) {
		t.Fatal("closing the asker's own helper is within its custody, not the owner's decision")
	}
	if s.releaseWithinCustody(ctx, archive("by-main")) {
		t.Fatal("closing an agent outside the asker's custody is not covered")
	}
	if s.ownerKeepsAgentCard(ctx, plain) { // the scope governs only agents no party started
		t.Fatal("main_only kept a dispatched agent's card for the owner")
	}
	setSettings(t, s, func(v *Settings) { v.AgentCardSupervision = agentCardSupervisionOff }) // the owner's own switch
	if s.chainCard(ctx, plain) {
		t.Fatal(`with "Agents' cards to me" on, a card must go to the owner`)
	}
}

// Step 1 (G4): a dispatched workspace agent's report, web read and read-only command need no card; its write and plan go
// to the route, and an agent no party started has no resolved level.
func TestCapabilityDecidesBeforeACard(t *testing.T) {
	f := newFakeHub().withMachine()
	d := newFleetDevs()
	d.add("box", "Box")
	d.setSessions("box", []proto.Session{
		{MachineID: "box", SessionID: "by-main", PermissionMode: "default"},
		{MachineID: "box", SessionID: "by-hand", PermissionMode: "default"},
	})
	s := withSettings(t, f, New(Options{Hub: f, Devices: d, Logf: testLogf(t)}))
	setSettings(t, s, func(v *Settings) { v.Main = "main" })
	ctx := context.Background()
	if err := s.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	s.recordSubagentLink("box", "by-main", "server", "main", proto.SubagentOriginA2A)
	card := func(session string, kind, tool, input string) proto.Interaction {
		return proto.Interaction{ID: "ix_" + tool, MachineID: "box", SessionID: session, Kind: kind, ToolName: tool,
			ToolInput: json.RawMessage(input)}
	}
	for _, tc := range []struct {
		name    string
		ix      proto.Interaction
		decided bool
	}{
		{"web read", card("by-main", proto.IxPermission, "WebFetch", `{"url":"https://example.com"}`), true},
		{"report", card("by-main", proto.IxPermission, "mcp__persona__a2a_report", `{}`), true},
		{"report with no supervisor", card("by-main", proto.IxPermission, "mcp__persona__report_to_supervisor", `{}`), false},
		{"read-only command", card("by-main", proto.IxPermission, "Bash", `{"command":"ls"}`), true},
		{"write", card("by-main", proto.IxPermission, "Edit", `{"file_path":"a.go"}`), false},
		{"plan", card("by-main", proto.IxPlan, "ExitPlanMode", `{}`), false},
		{"started by hand", card("by-hand", proto.IxPermission, "WebFetch", `{"url":"https://example.com"}`), false},
	} {
		r, decided, err := s.capabilityDecide(ctx, tc.ix)
		if err != nil || decided != tc.decided {
			t.Errorf("%s: decided=%v err=%v, want decided=%v", tc.name, decided, err, tc.decided)
			continue
		}
		if decided && (r.Allow == nil || !*r.Allow) {
			t.Errorf("%s: %+v, want allowed", tc.name, r)
		}
	}
}
