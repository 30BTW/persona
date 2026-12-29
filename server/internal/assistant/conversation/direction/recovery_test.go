package direction

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/archive"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

var onA = map[string]string{"side": "a"}

// restarted is another manager's owner on m.
func restarted(m *memory) *Owner { return New(core{m}, time.Now, time.AfterFunc) }

// A working send reads the record and the supplement as one: between the two, a promotion could move the role from the
// second to the first, and the reader would see it in neither.
func TestAWorkingRoleIsSeenWhileItMoves(t *testing.T) {
	o, _, _ := owned(t, nil)
	if err := o.RecordAcceptedRole(t.Context(), "a", "side", supervisionrole.RoleSide()); err != nil {
		t.Fatal(err)
	}
	seen := make(chan bool, 1)
	o.roles.mu.Lock() // the reader stops at the supplement
	go func() { _, ok := o.WorkingRole(t.Context(), "a", "side"); seen <- ok }()
	held := 0 // looks in a row that found the records locked
	for deadline := time.Now().Add(2 * time.Second); held < 1000 && time.Now().Before(deadline); runtime.Gosched() {
		if held++; o.mu.TryLock() {
			o.mu.Unlock()
			held = 0
		}
	}
	if held < 1000 { // nothing keeps the move out of the gap
		o.mu.Lock()
		o.m["side"] = &Direction{RoleInEffect: "side"}
		delete(o.roles.m, supervisionRoleKey("a", "side"))
		o.mu.Unlock()
	}
	o.roles.mu.Unlock()
	if !<-seen {
		t.Fatal("a role that was moving was read as unknown")
	}
}

// unknown fails unless side's role is unknown, gives no right to plan and is nowhere in the supplement, for this manager
// and the next.
func (o *Owner) unknown(t *testing.T, m *memory, when string) {
	t.Helper()
	for who, owner := range map[string]*Owner{"this manager": o, "the next": restarted(m)} {
		working := func() (ok, isMain bool) {
			role, ok := owner.WorkingRole(t.Context(), "a", "side")
			return ok, ok && role.IsMain()
		}
		if ok, _ := working(); ok {
			t.Errorf("%s: %s reads a role nobody confirmed", when, who)
		}
		if permconfirm.HasPlanSupervisionRole("side", "a", func() bool { return false }, false, false, false, false, working) {
			t.Errorf("%s: %s lets the conversation start plans", when, who)
		}
	}
	if row := string(m.rows[supervisionRolesKey]); row != "{}" || len(o.roles.m)+len(o.roles.inflight) != 0 {
		t.Errorf("%s: the supplement keeps %s, in memory %v, in flight %v", when, row, o.roles.m, o.roles.inflight)
	}
}

// handOver gives lead's direction to side as the route does; the roles move only once it is committed.
func (o *Owner) handOver(t *testing.T, m *memory) error {
	t.Helper()
	profile := map[string]any{}
	w, _, err := settings.ReadForEdit(t.Context(), core{m}.Store(), &profile)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.Replace(t.Context(), w, profile, "lead", "a", "", "side", "a", start, archive.Edit{}, convpins.Swap{}); err != nil {
		return err
	}
	o.RolesMoved(t.Context(), []string{"lead"}, []string{"side"}, map[string]string{"lead": "a", "side": "a"})
	if d := o.Of("side"); d == nil || d.Name != "Other" {
		t.Fatalf("not handed over: %+v", d)
	}
	return nil
}

// A role a send still out proposes proves nothing about the direction its conversation becomes. However that send ends,
// the role stays unknown and the supplement keeps no copy.
func TestAProposedRoleIsUnknownOnTheDirection(t *testing.T) {
	side, leader := supervisionrole.RoleSide(), supervisionrole.RoleLeader()
	ends := map[string]func(o *Owner, c *clock, carry *NotesCarry){
		"accepted": func(o *Owner, _ *clock, carry *NotesCarry) { o.SettleNotes(t.Context(), carry, true) },
		"refused":  func(o *Owner, _ *clock, carry *NotesCarry) { o.SettleNotes(t.Context(), carry, false) },
		"expired": func(o *Owner, c *clock, _ *NotesCarry) {
			c.add(notesOwnerWait)
			o.OwnerNotes(t.Context(), "side", "other")
		},
	}
	for _, c := range []struct {
		name      string
		confirmed []supervisionrole.Role // what the conversation already runs on, if known
		proposed  supervisionrole.Role
		promoted  bool // the record is there before the roles move
	}{
		{"first role", nil, side, true},
		{"first role, no record yet", nil, side, false},
		{"side again", []supervisionrole.Role{leader}, side, true},
		{"no longer side", []supervisionrole.Role{side}, leader, true},
		{"first role is leader, no record yet", nil, leader, false},
	} {
		for end, settle := range ends {
			o, m, clock := owned(t, nil)
			for _, role := range c.confirmed {
				if err := o.RecordAcceptedRole(t.Context(), "a", "side", role); err != nil {
					t.Fatal(err)
				}
			}
			ctx, carry := o.OwnerNotes(t.Context(), "side", "m1")
			o.send(ctx, "side", "", c.proposed)
			o.OwnerNotesSent(ctx, carry, "m1")
			if c.promoted {
				if _, _, err := o.Promote(t.Context(), "side", "a", "", ""); err != nil {
					t.Fatal(err)
				}
			}
			o.RolesMoved(t.Context(), nil, []string{"side"}, onA)
			o.unknown(t, m, c.name+", still out")
			settle(o, clock, carry)
			o.settled(t, c.name+", "+end)
			o.unknown(t, m, c.name+", "+end)
		}
	}
}

// A conversation started as a leader runs on that role before it leads. It keeps the role when it stops leading before
// its first idle send, however it came to lead.
func TestAStartedLeaderKeepsItsRoleThroughAShortDirection(t *testing.T) {
	leader := supervisionrole.RoleLeader()
	for name, lead := range map[string]func(o *Owner, m *memory) error{
		"listed": func(o *Owner, _ *memory) error {
			o.RolesMoved(t.Context(), nil, []string{"side"}, onA)
			return nil
		},
		"promoted": func(o *Owner, _ *memory) error {
			_, _, err := o.Promote(t.Context(), "side", "a", "", "")
			o.RolesMoved(t.Context(), nil, []string{"side"}, onA)
			return err
		},
		"handed over": func(o *Owner, m *memory) error { return o.handOver(t, m) },
	} {
		o, m, _ := owned(t, map[string]*Direction{"lead": {Name: "Other", MachineID: "a", RoleInEffect: "leader"}})
		if err := o.RecordAcceptedRole(t.Context(), "a", "side", leader); err != nil {
			t.Fatal(err)
		}
		keeps := func(when string) {
			for who, owner := range map[string]*Owner{"this manager": o, "the next": restarted(m)} {
				if role, ok := owner.WorkingRole(t.Context(), "a", "side"); !ok || role != leader {
					t.Errorf("%s, %s: %s reads %v %v", name, when, who, role, ok)
				}
			}
			if row := string(m.rows[supervisionRolesKey]); row != "{}" {
				t.Errorf("%s, %s: the supplement keeps %s", name, when, row)
			}
		}
		if err := lead(o, m); err != nil {
			t.Fatal(err)
		}
		keeps("leading")
		o.End(t.Context(), "side")
		o.RolesMoved(t.Context(), []string{"side"}, nil, onA)
		keeps("ended")
	}
}

// The supplement may still hold a role from before a conversation's record, which outdates it. A direction handed to the
// conversation does not bring that role back, and a handoff that was not committed leaves the row as it was.
func TestAHandoffDropsTheReceiversOutdatedRole(t *testing.T) {
	ended := start.Add(-time.Hour)
	o, m, _ := owned(t, map[string]*Direction{
		"lead": {Name: "Other", MachineID: "a", RoleInEffect: "leader"},
		"side": {MachineID: "a", RoleInEffect: "side", EndedAt: &ended},
	})
	if err := m.PutSetting(t.Context(), supervisionRolesKey, map[string]string{supervisionRoleKey("a", "side"): "main"}); err != nil {
		t.Fatal(err)
	}
	before := string(m.rows[supervisionRolesKey])
	m.fail("", settings.ProfileKey)
	if err := o.handOver(t, m); err == nil {
		t.Fatal("the failed commit was hidden")
	}
	m.fail("", "")
	if row, held := string(m.rows[supervisionRolesKey]), o.roles.m[supervisionRoleKey("a", "side")]; row != before || held != "main" {
		t.Fatalf("a handoff that was not committed left %s, in memory %q", row, held)
	}
	if err := o.handOver(t, m); err != nil {
		t.Fatal(err)
	}
	o.unknown(t, m, "handed over")
	o.End(t.Context(), "side")
	o.RolesMoved(t.Context(), []string{"side"}, nil, onA)
	o.unknown(t, m, "left before its first idle send")
}

// The receipt of a send from before the direction comes after a later send's role was accepted: it changes nothing,
// then or when the conversation, no longer leading, is given another direction.
func TestALateReceiptLeavesTheRoleAlone(t *testing.T) {
	side, leader := supervisionrole.RoleSide(), supervisionrole.RoleLeader()
	o, m, _ := owned(t, map[string]*Direction{"lead": {Name: "Other", MachineID: "a", RoleInEffect: "leader"}})
	if err := o.RecordAcceptedRole(t.Context(), "a", "side", leader); err != nil {
		t.Fatal(err)
	}
	early, first := WithNotesCarry(t.Context(), "m1")
	o.send(early, "side", "", side)
	if _, _, err := o.Promote(t.Context(), "side", "a", "", ""); err != nil {
		t.Fatal(err)
	}
	o.RolesMoved(t.Context(), []string{"lead"}, []string{"lead", "side"}, onA)
	late, second := WithNotesCarry(t.Context(), "m2")
	o.send(late, "side", "", leader)
	o.SettleNotes(t.Context(), second, true)
	o.SettleNotes(t.Context(), first, true)
	o.settled(t, "both accepted")
	for who, owner := range map[string]*Owner{"this manager": o, "the next": restarted(m)} {
		if role, ok := owner.WorkingRole(t.Context(), "a", "side"); !ok || role != leader {
			t.Errorf("%s reads %v %v, want the later send's role", who, role, ok)
		}
	}

	o.End(t.Context(), "side")
	o.RolesMoved(t.Context(), []string{"lead", "side"}, []string{"lead"}, onA)
	if err := o.handOver(t, m); err != nil {
		t.Fatal(err)
	}
	o.unknown(t, m, "handed another direction")
}

// The role leaves the supplement only once the direction that takes it is saved: a restart in between finds it.
func TestAMovedRoleSurvivesAFailedSave(t *testing.T) {
	o, m, _ := owned(t, nil)
	if err := o.RecordAcceptedRole(t.Context(), "a", "side", supervisionrole.RoleSide()); err != nil {
		t.Fatal(err)
	}
	m.fail("", settings.DirectionsKey)
	o.RolesMoved(t.Context(), nil, []string{"side"}, onA)
	m.fail("", "")
	if role, ok := restarted(m).WorkingRole(t.Context(), "a", "side"); !ok || role != supervisionrole.RoleSide() {
		t.Fatalf("after a failed save and a restart: %v %v", role, ok)
	}
	again := restarted(m)
	again.RolesMoved(t.Context(), nil, []string{"side"}, onA)
	if d := stored(m, "side"); d == nil || d.RoleInEffect != "side" || string(m.rows[supervisionRolesKey]) != "{}" {
		t.Fatalf("moved: %+v, supplement %s", d, m.rows[supervisionRolesKey])
	}
}

// A settings batch that writes the records' row has them read again. A send refused before that read still puts its
// block and role back, on what the batch wrote, also when its request is gone.
func TestARefusalAfterASettingsBatchPutsTheBlockBack(t *testing.T) {
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	for request, settling := range map[string]context.Context{"live": t.Context(), "canceled": gone} {
		was := "v1"
		o, m, _ := owned(t, map[string]*Direction{"lead": {NotesInEffect: &was, RoleInEffect: "leader"}, "other": {Name: "Old"}})
		ctx, carry := WithNotesCarry(t.Context(), "m1")
		o.send(ctx, "lead", "v2", supervisionrole.RoleSide())
		if err := o.GuardBatchWrite(map[string]any{settings.DirectionsKey: true}, func() error {
			rows := map[string]*Direction{}
			if _, err := m.Setting(t.Context(), settings.DirectionsKey, &rows); err != nil {
				return err
			}
			rows["other"].Name = "New"
			return m.PutSetting(t.Context(), settings.DirectionsKey, rows)
		}); err != nil {
			t.Fatal(err)
		}
		o.SettleNotes(settling, carry, false)
		o.settled(t, "refused")
		for who, d := range map[string]*Direction{"memory": o.Of("lead"), "store": stored(m, "lead")} {
			if d == nil || d.NotesInEffect == nil || *d.NotesInEffect != "v1" || d.RoleInEffect != "leader" {
				t.Errorf("%s request: %s keeps what was refused: %+v", request, who, d)
			}
		}
		if d := stored(m, "other"); d == nil || d.Name != "New" {
			t.Errorf("%s request: the batch's own change was lost: %+v", request, d)
		}
	}
}

func TestAFailedProgressSaveLeavesNoMachine(t *testing.T) {
	o, m, _ := owned(t, map[string]*Direction{"lead": {By: ByUser}})
	m.fail("", "*")
	if err := o.SaveProgress(t.Context(), "lead", "b", assistantwire.LeaderProgressSnapshot{Reached: "new"}, false); err == nil {
		t.Fatal("the failed save was hidden")
	}
	if d := o.Of("lead"); d.MachineID != "" || d.Progress != nil {
		t.Fatalf("not put back: %+v", d)
	}
}
