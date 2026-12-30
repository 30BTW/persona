package supervisionpolicy

// Property tests for the supervision policy state machine: role selection,
// fail-closed gates, busy-send role retention, idle role recording, startup
// roles, tone-card overwrite and code-mode guidance.
//
// Scenarios are built on the package's existing test Host (fake) and the
// expected role/policy/call table restates the documented role precedence and
// busy/idle contract. Every required branch is covered by deterministic
// witnesses first; rapid.Check then explores random scenarios and toggles
// against the same assertions. No hit-count guard depends on random draws.
//
// Pure and deterministic: no clock, network or goroutines.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func rapidPolicyFake() *fake {
	f := newFake()
	f.settings = snap{main: main, mainMachine: home, machine: home, background: bg, backgroundMachine: home}
	return f
}

func rapidPolicySession(machine, id string, assistant bool) proto.Session {
	return proto.Session{MachineID: machine, SessionID: id, Assistant: assistant}
}

func rapidCallCount(f *fake, prefix string) int {
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func rapidLeaderCalls(f *fake) []string {
	var out []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "DirectionNotesForSend ") {
			out = append(out, c)
		}
	}
	return out
}

func rapidRecordCalls(f *fake) []string {
	var out []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "RecordSupervisionRole ") {
			out = append(out, c)
		}
	}
	return out
}

func rapidHasCall(f *fake, want string) bool {
	for _, c := range f.calls {
		if c == want {
			return true
		}
	}
	return false
}

// rapidPolicyOracle computes the expected role and error from the scenario fields using the documented
// precedence: main (same machine) > background (setting on this machine, or caller) > leader > side (eligible
// assistant conversation, independent of its open tasks); runtime-lacking sessions, non-assistant sessions and
// guests get no policy; an unreadable guest registry fails closed with its error.
func rapidPolicyOracle(f *fake, machine, id string) (role supervisionrole.Role, reachable bool, wantErr error) {
	if id == "" {
		return supervisionrole.RoleSide(), false, nil
	}
	cfg := f.settings
	isMain := id == cfg.main
	if isMain {
		if machine != cfg.mainMachine {
			return supervisionrole.RoleSide(), false, nil
		}
	} else if machine != cfg.machine && !(f.leaders[id] && machine == f.directions[id]) {
		return supervisionrole.RoleSide(), false, nil
	}
	c, known := f.sessions[machine+"/"+id]
	if known && RuntimeLacks(c) {
		return supervisionrole.RoleSide(), false, nil
	}
	background := (id == cfg.background && cfg.backgroundMachine == machine) || f.bgCallers[machine+"/"+id]
	leader := f.leaders[id]
	if !isMain && !background && !leader {
		if known && !c.Assistant {
			return supervisionrole.RoleSide(), false, nil
		}
		if f.eligErr != nil {
			return supervisionrole.RoleSide(), false, f.eligErr
		}
		if f.noSide[machine+"/"+id] {
			return supervisionrole.RoleSide(), false, nil
		}
	}
	if f.guestErr != nil {
		return supervisionrole.RoleSide(), false, f.guestErr
	}
	if f.guests[machine+"/"+id] {
		return supervisionrole.RoleSide(), false, nil
	}
	switch {
	case isMain:
		role = supervisionrole.RoleMain()
	case background:
		role = supervisionrole.RoleBackground()
	case leader:
		role = supervisionrole.RoleLeader()
	default:
		role = supervisionrole.RoleSide()
	}
	return role, true, f.leaderErr
}

type rapidPolicyTB interface {
	Helper()
	Fatalf(string, ...any)
	Fatal(...any)
}

func rapidCheckPolicyResult(tb rapidPolicyTB, f *fake, machine, id string) {
	tb.Helper()
	wantRole, reachable, gateErr := rapidPolicyOracle(f, machine, id)
	if gateErr != nil && gateErr != f.leaderErr {
		// Ownership or guest registry errors return before any policy is selected.
		text, wireRole, err := New(f).supervisionInstructionsWithRole(context.Background(), machine, id)
		if !errors.Is(err, gateErr) || text != "" || wireRole != assistantwire.SupervisionRoleNone {
			tb.Fatalf("gate error result = %q %q %v, want empty/none/%v", text, wireRole, err, gateErr)
		}
		if pubText, pubErr := New(f).Instructions(context.Background(), machine, id); (pubErr == nil) != (err == nil) || (pubText == "") != (text == "") {
			tb.Fatalf("Instructions = %q %v, want parity with %q %v", pubText, pubErr, text, err)
		}
		return
	}
	text, wireRole, err := New(f).supervisionInstructionsWithRole(context.Background(), machine, id)
	if !reachable {
		if err != nil || text != "" || wireRole != assistantwire.SupervisionRoleNone {
			tb.Fatalf("gated result = %q %q %v, want empty/none", text, wireRole, err)
		}
		if pubText, pubErr := New(f).Instructions(context.Background(), machine, id); (pubErr == nil) != (err == nil) || (pubText == "") != (text == "") {
			tb.Fatalf("Instructions = %q %v, want parity with %q %v", pubText, pubErr, text, err)
		}
		if n := rapidCallCount(f, "DirectionNotesForSend "); n != 0 {
			tb.Fatalf("gated call reached DirectionNotesForSend %d times: %q", n, f.calls)
		}
		if n := rapidCallCount(f, "RecordSupervisionRole "); n != 0 {
			tb.Fatalf("gated call recorded a role %d times: %q", n, f.calls)
		}
		return
	}

	// rapidRolePolicy is the role's complete policy, except a side conversation's fixed conditional safety
	// instruction (#41245): task facts ride the dynamic context and calls are authorized live.
	rapidRolePolicy := func(r supervisionrole.Role) string {
		if r == supervisionrole.RoleSide() {
			return prompts.RenderSupervisionSafety()
		}
		return fmt.Sprintf("policy %s #1", word(r))
	}

	c, known := f.sessions[machine+"/"+id]
	idle := !known || !f.busy[c.SessionID]
	policyRole := wantRole
	idleArg := idle
	policy := rapidRolePolicy(wantRole)
	recordExpected := idle
	switch {
	case idle && f.recordErr != nil:
		policy = prompts.RenderSupervisionInstructions()
		idleArg = false
	case idle:
		// The role policy is already selected above; a side role carries the fixed safety fragment.
	case known && !idle:
		if held, ok := f.working[machine+"/"+id]; ok {
			policyRole = held
			policy = rapidRolePolicy(held)
		} else {
			policy = prompts.RenderSupervisionInstructions()
		}
	}
	wantText := policy
	if f.leaderErr != nil {
		if !errors.Is(err, f.leaderErr) {
			tb.Fatalf("err = %v, want %v", err, f.leaderErr)
		}
		wantText = ""
	} else if err != nil {
		tb.Fatalf("unexpected err: %v (id %q machine %q)", err, id, machine)
	}
	if text != wantText {
		tb.Fatalf("text = %q, want %q (id %q machine %q role %s)", text, wantText, id, machine, word(wantRole))
	}
	// The wire role is the selected policy role even when NotesInEffect itself failed: the caller still knows
	// which role's policy was attempted.
	if wireRole != assistantwire.SupervisionRole(word(policyRole)) {
		tb.Fatalf("wireRole = %q, want %q (id %q)", wireRole, word(policyRole), id)
	}
	leaders := rapidLeaderCalls(f)
	wantCall := fmt.Sprintf("DirectionNotesForSend %s idle=%t %s", id, idleArg, word(wantRole))
	if len(leaders) != 1 || leaders[0] != wantCall {
		tb.Fatalf("DirectionNotesForSend calls = %q, want [%q]", leaders, wantCall)
	}
	records := rapidRecordCalls(f)
	if recordExpected {
		wantRecord := fmt.Sprintf("RecordSupervisionRole %s/%s %s", machine, id, word(wantRole))
		if len(records) != 1 || records[0] != wantRecord {
			tb.Fatalf("RecordSupervisionRole calls = %q, want [%q]", records, wantRecord)
		}
	} else if len(records) != 0 {
		tb.Fatalf("busy send recorded a role: %q", records)
	}
	if pubText, pubErr := New(f).Instructions(context.Background(), machine, id); (pubErr == nil) != (err == nil) ||
		(pubText == "") != (text == "") {
		tb.Fatalf("Instructions = %q %v, want parity with %q %v", pubText, pubErr, text, err)
	}
}

type rapidRoleToggles struct {
	busy, working, recordErr, leaderErr bool
	workingRole                         supervisionrole.Role
}

func rapidRunRoleScenario(tb rapidPolicyTB, scenario int, tg rapidRoleToggles, hits map[string]int) {
	tb.Helper()
	f := rapidPolicyFake()
	var machine, id, key string
	switch scenario {
	case 0: // main on its machine
		id, machine, key = main, home, "main_ok"
		f.sessions = map[string]proto.Session{home + "/" + main: rapidPolicySession(home, main, true)}
	case 1: // main on the wrong machine
		id, machine, key = main, away, "main_wrong_machine"
		f.sessions = map[string]proto.Session{away + "/" + main: rapidPolicySession(away, main, true)}
	case 2: // background supervisor by setting
		id, machine, key = bg, home, "background_ok"
		f.sessions = map[string]proto.Session{home + "/" + bg: rapidPolicySession(home, bg, true)}
	case 3: // background caller on this machine
		id, machine, key = "caller-1", home, "background_caller"
		f.bgCallers = map[string]bool{home + "/" + id: true}
		f.sessions = map[string]proto.Session{home + "/" + id: rapidPolicySession(home, id, true)}
	case 4: // direction leader
		id, machine, key = "leader-1", home, "leader_ok"
		f.leaders = map[string]bool{id: true}
		f.directions = map[string]string{id: home}
		f.sessions = map[string]proto.Session{home + "/" + id: rapidPolicySession(home, id, true)}
	case 5: // side conversation on the assistant machine, eligible regardless of open tasks
		id, machine, key = "side-1", home, "side_eligible"
		f.sessions = map[string]proto.Session{home + "/" + id: rapidPolicySession(home, id, true)}
	default: // ordinary conversation on the assistant machine, also eligible as a side conversation
		id, machine, key = "other-1", home, "side_plain"
		f.sessions = map[string]proto.Session{home + "/" + id: rapidPolicySession(home, id, true)}
	}
	if tg.busy {
		f.busy = map[string]bool{id: true}
	}
	if tg.working {
		f.working = map[string]supervisionrole.Role{machine + "/" + id: tg.workingRole}
	}
	if tg.recordErr {
		f.recordErr = errors.New("role persist failed")
	}
	if tg.leaderErr {
		f.leaderErr = errors.New("notes unreadable")
	}

	c, known := f.sessions[machine+"/"+id]
	idle := !known || !f.busy[c.SessionID]
	_, reachable, wantErr := rapidPolicyOracle(f, machine, id)
	if hits != nil {
		hits[key]++
		if reachable && wantErr == nil {
			if idle && f.recordErr != nil {
				hits["idle_record_err"]++
			} else if idle {
				hits["idle_record_ok"]++
			} else if _, held := f.working[machine+"/"+id]; held {
				hits["busy_held_working"]++
			} else {
				hits["busy_no_working"]++
			}
		}
		if wantErr != nil && reachable {
			hits["leader_policy_error"]++
		}
	}
	rapidCheckPolicyResult(tb, f, machine, id)
}

func TestRapidSupervisionPolicyRoleSelection(t *testing.T) {
	hits := map[string]int{}
	for _, witness := range []struct {
		scenario int
		tg       rapidRoleToggles
	}{
		{0, rapidRoleToggles{}},
		{1, rapidRoleToggles{}},
		{2, rapidRoleToggles{recordErr: true}},
		{3, rapidRoleToggles{busy: true, working: true, workingRole: supervisionrole.RoleLeader()}},
		{4, rapidRoleToggles{busy: true}},
		{5, rapidRoleToggles{leaderErr: true}},
		{6, rapidRoleToggles{}},
	} {
		rapidRunRoleScenario(t, witness.scenario, witness.tg, hits)
	}
	rapid.Check(t, func(t *rapid.T) {
		rapidRunRoleScenario(t, rapid.IntRange(0, 6).Draw(t, "scenario"), rapidRoleToggles{
			busy:      rapid.Bool().Draw(t, "busy"),
			working:   rapid.Bool().Draw(t, "working"),
			recordErr: rapid.Bool().Draw(t, "record_err"),
			leaderErr: rapid.Bool().Draw(t, "leader_err"),
			workingRole: rapid.SampledFrom([]supervisionrole.Role{
				supervisionrole.RoleMain(), supervisionrole.RoleBackground(), supervisionrole.RoleLeader(), supervisionrole.RoleSide(),
			}).Draw(t, "working_role"),
		}, nil)
	})
	for _, key := range []string{"main_ok", "main_wrong_machine", "background_ok", "background_caller",
		"leader_ok", "side_eligible", "side_plain", "idle_record_ok", "idle_record_err", "busy_held_working",
		"busy_no_working", "leader_policy_error"} {
		if hits[key] == 0 {
			t.Fatalf("branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}

func rapidRunGateScenario(tb rapidPolicyTB, gate int, hits map[string]int) {
	tb.Helper()
	f := rapidPolicyFake()
	id, machine := "side-1", home
	f.sessions = map[string]proto.Session{home + "/" + id: rapidPolicySession(home, id, true)}
	var key string
	switch gate {
	case 0: // guest conversation
		f.guests = map[string]bool{home + "/" + id: true}
		key = "guest"
	case 1: // unreadable guest registry fails closed
		f.guestErr = errors.New("guests unreadable")
		key = "guest_err"
	case 2: // an unlisted conversation is still eligible (start before the session is listed)
		delete(f.sessions, home+"/"+id)
		key = "side_unlisted"
	case 3: // runtime session without the supervision policy capability
		id = main
		f.sessions = map[string]proto.Session{home + "/" + main: {
			MachineID: home, SessionID: main, Assistant: true, SourceKind: proto.SourceRuntime,
		}}
		key = "runtime_lacks"
	case 4: // runtime session with the explicit capability proceeds
		id = main
		f.sessions = map[string]proto.Session{home + "/" + main: {
			MachineID: home, SessionID: main, Assistant: true, SourceKind: proto.SourceRuntime,
			Capabilities: &proto.SessionCapabilities{SupervisionPolicy: true},
		}}
		key = "runtime_with_capability"
	case 5: // known non-assistant side chat is no side supervisor
		f.sessions[home+"/"+id] = rapidPolicySession(home, id, false)
		key = "side_not_assistant"
	default: // plain listed assistant side conversation is eligible without open tasks
		key = "side_plain"
	}
	if hits != nil {
		hits[key]++
	}
	rapidCheckPolicyResult(tb, f, machine, id)
}

func TestRapidSupervisionPolicyFailClosedGates(t *testing.T) {
	hits := map[string]int{}
	for gate := 0; gate <= 6; gate++ {
		rapidRunGateScenario(t, gate, hits)
	}
	rapid.Check(t, func(t *rapid.T) {
		rapidRunGateScenario(t, rapid.IntRange(0, 6).Draw(t, "gate"), nil)
	})
	for _, key := range []string{"guest", "guest_err", "side_unlisted", "runtime_lacks", "runtime_with_capability",
		"side_not_assistant", "side_plain"} {
		if hits[key] == 0 {
			t.Fatalf("gate branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}

func rapidRunBusyCase(tb rapidPolicyTB, caseIdx int, held supervisionrole.Role, hits map[string]int) {
	tb.Helper()
	f := rapidPolicyFake()
	id, machine := "side-1", home
	f.sessions = map[string]proto.Session{home + "/" + id: rapidPolicySession(home, id, true)}
	var key string
	switch caseIdx {
	case 0: // idle send records the role and selects the compact policy
		key = "idle_ok"
	case 1: // failed role persistence keeps the legacy complete policy for this send
		f.recordErr = errors.New("role persist failed")
		key = "record_err_legacy"
	case 2: // busy send keeps the working role and its compact policy
		f.busy = map[string]bool{id: true}
		f.working = map[string]supervisionrole.Role{home + "/" + id: held}
		key = "busy_working"
	case 3: // busy send without a durable working role keeps the legacy complete policy
		f.busy = map[string]bool{id: true}
		key = "busy_no_working"
	case 4: // an unlisted conversation is idle even when a stale busy flag exists
		delete(f.sessions, home+"/"+id)
		f.busy = map[string]bool{id: true}
		key = "unknown_idle"
	case 5: // NotesInEffect failure surfaces without a role
		f.leaderErr = errors.New("notes unreadable")
		key = "leader_err"
	default: // busy main conversation holding a different working role
		id = main
		f.sessions = map[string]proto.Session{home + "/" + main: rapidPolicySession(home, main, true)}
		f.busy = map[string]bool{main: true}
		f.working = map[string]supervisionrole.Role{home + "/" + main: supervisionrole.RoleSide()}
		key = "busy_main_held_side"
	}
	if hits != nil {
		hits[key]++
	}
	rapidCheckPolicyResult(tb, f, machine, id)
}

func TestRapidSupervisionPolicyBusyAndRecordFallback(t *testing.T) {
	hits := map[string]int{}
	for caseIdx := 0; caseIdx <= 6; caseIdx++ {
		if caseIdx == 2 {
			for _, held := range []supervisionrole.Role{
				supervisionrole.RoleMain(), supervisionrole.RoleBackground(), supervisionrole.RoleLeader(), supervisionrole.RoleSide(),
			} {
				rapidRunBusyCase(t, caseIdx, held, hits)
			}
			continue
		}
		rapidRunBusyCase(t, caseIdx, supervisionrole.RoleSide(), hits)
	}
	rapid.Check(t, func(t *rapid.T) {
		rapidRunBusyCase(t,
			rapid.IntRange(0, 6).Draw(t, "case"),
			rapid.SampledFrom([]supervisionrole.Role{
				supervisionrole.RoleMain(), supervisionrole.RoleBackground(), supervisionrole.RoleLeader(), supervisionrole.RoleSide(),
			}).Draw(t, "held"),
			nil)
	})
	for _, key := range []string{"idle_ok", "record_err_legacy", "busy_working", "busy_no_working",
		"unknown_idle", "leader_err", "busy_main_held_side"} {
		if hits[key] == 0 {
			t.Fatalf("branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}

func rapidRunPutInstructionsCase(tb rapidPolicyTB, caseIdx int, startupRole supervisionrole.Role, hits map[string]int) {
	tb.Helper()
	f := rapidPolicyFake()
	ctx := context.Background()
	machine := home
	var id string
	var startup *supervisionrole.Role
	var guest any
	direct := false
	invalidStartup := false
	var key string
	switch caseIdx {
	case 0: // side conversation carries the fixed safety instruction
		id, key = "side-1", "non_leader"
		f.sessions = map[string]proto.Session{home + "/" + id: rapidPolicySession(home, id, true)}
	case 1: // leader with direct launch
		id, key, direct = "leader-1", "leader_direct", true
		f.leaders = map[string]bool{id: true}
		f.directions = map[string]string{id: home}
		f.direct = map[string]bool{id: true}
	case 2: // leader without direct launch
		id, key = "leader-2", "leader_standard"
		f.leaders = map[string]bool{id: true}
		f.directions = map[string]string{id: home}
	case 3: // demotion: a non-assistant session gets no role policy and clears the caller's
		id, key = "other-1", "demotion"
		f.sessions = map[string]proto.Session{home + "/" + id: rapidPolicySession(home, id, false)}
	case 4: // start without an id takes the authorized startup role
		id, key = "", "startup_role"
		role := startupRole
		startup = &role
	case 5: // invalid startup context value fails closed
		id, key, invalidStartup = "", "startup_invalid", true
		ctx = context.WithValue(ctx, Startup{}, "bogus")
	default: // guest start keeps the guest marker and no role policy
		id, key = "", "startup_guest"
		role := supervisionrole.RoleLeader()
		startup = &role
		guest = true
	}
	if hits != nil {
		hits[key]++
	}
	if startup != nil {
		ctx = context.WithValue(ctx, Startup{}, *startup)
	}
	p := map[string]any{
		"supervision_instructions": "stale",
		"supervision_role":         "main",
		"direct_leader":            true,
		"style_instructions":       "stale",
		"other":                    "keep",
	}
	if guest != nil {
		p["guest"] = guest
	}
	before := maps.Clone(p)
	err := New(f).PutInstructions(ctx, machine, id, p, nil, "")
	if invalidStartup {
		if err == nil || !strings.Contains(err.Error(), "invalid supervision startup role") {
			tb.Fatalf("invalid startup err = %v", err)
		}
		if !maps.Equal(p, before) {
			tb.Fatalf("failed PutInstructions mutated params: %v -> %v", before, p)
		}
		return
	}
	if err != nil {
		tb.Fatalf("PutInstructions: %v", err)
	}
	if p["other"] != "keep" {
		tb.Fatalf("unrelated param changed: %v", p)
	}
	switch {
	case id == "" && guest == nil && startup != nil:
		wantText := fmt.Sprintf("policy %s #2", word(*startup))
		if *startup == supervisionrole.RoleSide() {
			wantText = prompts.RenderSupervisionSafety()
		}
		if p["supervision_instructions"] != wantText {
			tb.Fatalf("startup instructions = %v, want %q", p["supervision_instructions"], wantText)
		}
		if p["supervision_role"] != word(*startup) {
			tb.Fatalf("startup role = %v, want %q", p["supervision_role"], word(*startup))
		}
		if _, has := p["direct_leader"]; has {
			tb.Fatalf("startup direct_leader present: %v", p)
		}
	case id == "" && guest != nil:
		if p["supervision_instructions"] != "" {
			tb.Fatalf("guest start instructions = %v, want empty", p["supervision_instructions"])
		}
		if _, has := p["supervision_role"]; has {
			tb.Fatalf("guest start has a role: %v", p)
		}
		if p["guest"] != guest {
			tb.Fatalf("guest marker lost: %v", p)
		}
	case id == "other-1":
		if p["supervision_instructions"] != "" {
			tb.Fatalf("demotion instructions = %v, want empty", p["supervision_instructions"])
		}
		if _, has := p["supervision_role"]; has {
			tb.Fatalf("demotion kept supervision_role: %v", p)
		}
	case strings.HasPrefix(id, "leader-"):
		if p["supervision_role"] != word(supervisionrole.RoleLeader()) {
			tb.Fatalf("leader role = %v", p["supervision_role"])
		}
		if got := p["direct_leader"] == true; got != direct {
			tb.Fatalf("direct_leader = %t, want %t", got, direct)
		}
	default:
		if p["supervision_role"] != word(supervisionrole.RoleSide()) {
			tb.Fatalf("side role = %v", p["supervision_role"])
		}
		if p["supervision_instructions"] != ""+prompts.RenderSupervisionSafety() {
			tb.Fatalf("side instructions = %v", p["supervision_instructions"])
		}
		if _, has := p["direct_leader"]; has {
			tb.Fatalf("side direct_leader present: %v", p)
		}
	}
	if _, has := p["style_instructions"]; has {
		tb.Fatalf("style_instructions not cleared without a tone revision: %v", p)
	}
}

func TestRapidSupervisionPolicyPutInstructions(t *testing.T) {
	hits := map[string]int{}
	roles := []supervisionrole.Role{
		supervisionrole.RoleMain(), supervisionrole.RoleBackground(), supervisionrole.RoleLeader(), supervisionrole.RoleSide(),
	}
	for caseIdx := 0; caseIdx <= 6; caseIdx++ {
		if caseIdx == 4 {
			for _, role := range roles {
				rapidRunPutInstructionsCase(t, caseIdx, role, hits)
			}
			continue
		}
		rapidRunPutInstructionsCase(t, caseIdx, supervisionrole.RoleSide(), hits)
	}
	rapid.Check(t, func(t *rapid.T) {
		rapidRunPutInstructionsCase(t,
			rapid.IntRange(0, 6).Draw(t, "case"),
			rapid.SampledFrom(roles).Draw(t, "startup_role"),
			nil)
	})
	for _, key := range []string{"non_leader", "leader_direct", "leader_standard", "demotion",
		"startup_role", "startup_invalid", "startup_guest"} {
		if hits[key] == 0 {
			t.Fatalf("PutInstructions case %q was never exercised by the deterministic witnesses", key)
		}
	}
}

func rapidRunToneCase(tb rapidPolicyTB, toneCase int, hits map[string]int) {
	tb.Helper()
	f := rapidPolicyFake()
	id := "side-1"
	f.sessions = map[string]proto.Session{home + "/" + id: rapidPolicySession(home, id, true)}
	f.block = "tone card"
	var key string
	switch toneCase {
	case 0:
		f.revision = 1
		f.announced = map[string]bool{home: true}
		f.carries = true
		key = "tone_set"
	case 1:
		f.revision = 1
		f.announced = map[string]bool{home: true}
		f.carries = false
		key = "tone_no_carry"
	case 2:
		f.revision = 1
		f.announced = map[string]bool{home: false}
		f.carries = true
		key = "tone_not_announced"
	default:
		f.revision = 0
		f.announced = map[string]bool{home: true}
		f.carries = true
		key = "tone_revision_zero"
	}
	if hits != nil {
		hits[key]++
	}
	p := map[string]any{"style_instructions": "stale"}
	if err := New(f).PutInstructions(context.Background(), home, id, p, nil, ""); err != nil {
		tb.Fatalf("PutInstructions: %v", err)
	}
	want := f.revision != 0 && f.announced[home] && f.carries
	got, has := p["style_instructions"]
	if want {
		if !has || got != f.block {
			tb.Fatalf("style_instructions = %v (has %t), want %q", got, has, f.block)
		}
	} else if has {
		tb.Fatalf("style_instructions = %v, want absent", got)
	}
}

func TestRapidSupervisionPolicyToneOverwrite(t *testing.T) {
	hits := map[string]int{}
	for toneCase := 0; toneCase <= 3; toneCase++ {
		rapidRunToneCase(t, toneCase, hits)
	}
	rapid.Check(t, func(t *rapid.T) {
		rapidRunToneCase(t, rapid.IntRange(0, 3).Draw(t, "tone_case"), nil)
	})
	for _, key := range []string{"tone_set", "tone_no_carry", "tone_not_announced", "tone_revision_zero"} {
		if hits[key] == 0 {
			t.Fatalf("tone branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}

func rapidRunFollowsCase(tb rapidPolicyTB, caseIdx int, hits map[string]int) {
	tb.Helper()
	f := rapidPolicyFake()
	ctx := context.Background()
	emptyID := false
	var key string
	switch caseIdx {
	case 0:
		emptyID, key = true, "empty_startup_leader"
		ctx = context.WithValue(ctx, Startup{}, supervisionrole.RoleLeader())
		if !New(f).FollowsSetting(ctx, "") {
			tb.Fatal("startup leader must follow setting")
		}
	case 1:
		emptyID, key = true, "empty_startup_background"
		ctx = context.WithValue(ctx, Startup{}, supervisionrole.RoleBackground())
		if !New(f).FollowsSetting(ctx, "") {
			tb.Fatal("startup background must follow setting")
		}
	case 2:
		emptyID, key = true, "empty_startup_main"
		ctx = context.WithValue(ctx, Startup{}, supervisionrole.RoleMain())
		if New(f).FollowsSetting(ctx, "") {
			tb.Fatal("startup main must not follow setting")
		}
	case 3:
		emptyID, key = true, "empty_startup_side"
		ctx = context.WithValue(ctx, Startup{}, supervisionrole.RoleSide())
		if New(f).FollowsSetting(ctx, "") {
			tb.Fatal("startup side must not follow setting")
		}
	case 4:
		emptyID, key = true, "empty_no_startup"
		if New(f).FollowsSetting(ctx, "") {
			tb.Fatal("no startup role must not follow setting")
		}
	case 5:
		key = "leader"
		f.leaders = map[string]bool{"leader-1": true}
		if !New(f).FollowsSetting(ctx, "leader-1") {
			tb.Fatal("recorded leader must follow setting")
		}
	default:
		key = "background"
		if !New(f).FollowsSetting(ctx, bg) {
			tb.Fatal("background supervisor must follow setting")
		}
	}
	if emptyID && len(f.calls) != 0 {
		tb.Fatalf("empty id consulted the host: %q", f.calls)
	}
	if hits != nil {
		hits[key]++
	}
}

func TestRapidSupervisionPolicyFollowsSetting(t *testing.T) {
	hits := map[string]int{}
	for caseIdx := 0; caseIdx <= 6; caseIdx++ {
		rapidRunFollowsCase(t, caseIdx, hits)
	}
	// Fixed negatives for non-empty ids.
	f := rapidPolicyFake()
	f.settings.main = bg
	if New(f).FollowsSetting(context.Background(), bg) {
		t.Fatal("background that is also main must not follow setting")
	}
	f = rapidPolicyFake()
	f.leaders = map[string]bool{"plain": false}
	if New(f).FollowsSetting(context.Background(), "plain") {
		t.Fatal("ordinary conversation must not follow setting")
	}
	rapid.Check(t, func(t *rapid.T) {
		rapidRunFollowsCase(t, rapid.IntRange(0, 6).Draw(t, "case"), nil)
	})
	for _, key := range []string{"empty_startup_leader", "empty_startup_background", "empty_startup_main",
		"empty_startup_side", "empty_no_startup", "leader", "background"} {
		if hits[key] == 0 {
			t.Fatalf("FollowsSetting branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}

func rapidRunRuntimeCase(tb rapidPolicyTB, runtimeCase int, hits map[string]int) {
	tb.Helper()
	f := rapidPolicyFake()
	id := "s1"
	machine := home
	var c proto.Session
	c.MachineID, c.SessionID = machine, id
	known := true
	var key string
	switch runtimeCase {
	case 0:
		key = "not_runtime_nil_caps"
	case 1:
		c.SourceKind = proto.SourceRuntime
		key = "runtime_nil_caps"
	case 2:
		c.SourceKind = proto.SourceRuntime
		c.Capabilities = &proto.SessionCapabilities{Send: true}
		key = "runtime_other_caps"
	case 3:
		c.SourceKind = proto.SourceRuntime
		c.Capabilities = &proto.SessionCapabilities{SupervisionPolicy: true}
		key = "runtime_policy_caps"
	case 4:
		c.Capabilities = &proto.SessionCapabilities{SupervisionPolicy: true}
		key = "not_runtime_with_caps"
	case 5:
		id = ""
		key = "empty_id"
	default:
		known = false
		key = "unlisted"
	}
	if known && id != "" {
		f.sessions = map[string]proto.Session{machine + "/" + id: c}
	}
	wantLacks := c.SourceKind == proto.SourceRuntime &&
		!(c.Capabilities != nil && c.Capabilities.SupervisionPolicy)
	if RuntimeLacks(c) != wantLacks {
		tb.Fatalf("RuntimeLacks(%+v) = %t, want %t", c, !wantLacks, wantLacks)
	}
	wantWith := known && id != "" && c.SourceKind == proto.SourceRuntime &&
		c.Capabilities != nil && c.Capabilities.SupervisionPolicy
	wantWithout := known && id != "" && wantLacks
	comp := New(f)
	if got := comp.RuntimeWith(context.Background(), machine, id); got != wantWith {
		tb.Fatalf("RuntimeWith = %t, want %t for %+v", got, wantWith, c)
	}
	if got := comp.RuntimeWithout(context.Background(), machine, id); got != wantWithout {
		tb.Fatalf("RuntimeWithout = %t, want %t for %+v", got, wantWithout, c)
	}
	if hits != nil {
		hits[key]++
	}
}

func TestRapidSupervisionPolicyRuntimeCapabilities(t *testing.T) {
	hits := map[string]int{}
	for runtimeCase := 0; runtimeCase <= 6; runtimeCase++ {
		rapidRunRuntimeCase(t, runtimeCase, hits)
	}
	rapid.Check(t, func(t *rapid.T) {
		rapidRunRuntimeCase(t, rapid.IntRange(0, 6).Draw(t, "runtime_case"), nil)
	})
	for _, key := range []string{"not_runtime_nil_caps", "runtime_nil_caps", "runtime_other_caps",
		"runtime_policy_caps", "not_runtime_with_caps", "empty_id", "unlisted"} {
		if hits[key] == 0 {
			t.Fatalf("runtime branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}

func rapidRunCodeModeCase(tb rapidPolicyTB, caseIdx int, hits map[string]int) {
	tb.Helper()
	f := rapidPolicyFake()
	ctx := context.Background()
	id := "side-1"
	f.sessions = map[string]proto.Session{home + "/" + id: rapidPolicySession(home, id, true)}
	p := map[string]any{}
	level := assistantwire.CodeModeLevelRead
	wantGuidance := false
	safety := prompts.RenderSupervisionSafety()
	plain := "" + safety
	var key string
	switch caseIdx {
	case 0: // start with an allowed origin gets guidance
		id, key = "", "startup_allowed"
		ctx = context.WithValue(ctx, Startup{}, supervisionrole.RoleSide())
		p["origin"] = "task"
		wantGuidance = true
		plain = safety
	case 1: // start from the inbox is denied
		id, key = "", "startup_inbox"
		ctx = context.WithValue(ctx, Startup{}, supervisionrole.RoleSide())
		p["origin"] = "inbox"
		plain = safety
	case 2: // task execution worker is denied
		id, key = "", "startup_task_execution"
		ctx = context.WithValue(ctx, Startup{}, supervisionrole.RoleSide())
		p["origin"] = "task"
		p["task_execution"] = true
		plain = safety
	case 3: // listed assistant conversation with allowed origin gets guidance
		key = "listed_allowed"
		f.origins = nil
		wantGuidance = true
	case 4: // listed conversation from the inbox is denied
		key = "listed_inbox"
		f.sessions[home+"/"+id] = proto.Session{MachineID: home, SessionID: id, Assistant: true, Origin: "inbox"}
	case 5: // scheduled task conversation is denied
		key = "listed_scheduled"
		f.scheduled = map[string]bool{id: true}
	default: // code mode off never adds guidance
		key = "level_off"
		level = assistantwire.CodeModeLevelOff
	}
	if hits != nil {
		hits[key]++
	}
	if err := New(f).PutInstructions(ctx, home, id, p, nil, string(level)); err != nil {
		tb.Fatalf("PutInstructions: %v", err)
	}
	want := plain
	if wantGuidance {
		want = prompts.WithCodeModeGuidance(plain)
	}
	if got := p["supervision_instructions"]; got != want {
		tb.Fatalf("instructions = %q, want %q (guidance %t)", got, want, wantGuidance)
	}
}

func TestRapidSupervisionPolicyCodeModeGuidance(t *testing.T) {
	hits := map[string]int{}
	for caseIdx := 0; caseIdx <= 6; caseIdx++ {
		rapidRunCodeModeCase(t, caseIdx, hits)
	}
	rapid.Check(t, func(t *rapid.T) {
		rapidRunCodeModeCase(t, rapid.IntRange(0, 6).Draw(t, "code_mode_case"), nil)
	})
	for _, key := range []string{"startup_allowed", "startup_inbox", "startup_task_execution",
		"listed_allowed", "listed_inbox", "listed_scheduled", "level_off"} {
		if hits[key] == 0 {
			t.Fatalf("code-mode branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}

func rapidRunPutErrorCase(tb rapidPolicyTB, caseIdx int, hits map[string]int) {
	tb.Helper()
	f := rapidPolicyFake()
	ctx := context.Background()
	id := "side-1"
	f.sessions = map[string]proto.Session{home + "/" + id: rapidPolicySession(home, id, true)}
	p := map[string]any{"supervision_instructions": "stale", "supervision_role": "main", "other": "keep"}
	var key string
	switch caseIdx {
	case 0:
		f.guestErr = errors.New("guests unreadable")
		key = "guest_err"
	case 1:
		f.leaderErr = errors.New("notes unreadable")
		key = "leader_err"
	case 2:
		id, key = "", "startup_tone_set"
		ctx = context.WithValue(ctx, Startup{}, supervisionrole.RoleSide())
		f.revision = 1
		f.announced = map[string]bool{home: true}
		f.carries = true
		f.block = "tone card"
	default:
		id, key = "", "startup_tone_no_carry"
		ctx = context.WithValue(ctx, Startup{}, supervisionrole.RoleSide())
		f.revision = 1
		f.announced = map[string]bool{home: true}
		f.carries = false
	}
	if hits != nil {
		hits[key]++
	}
	before := maps.Clone(p)
	err := New(f).PutInstructions(ctx, home, id, p, nil, "")
	if f.guestErr != nil || f.leaderErr != nil {
		if err == nil {
			tb.Fatal("PutInstructions succeeded despite a failing host read")
		}
		if !maps.Equal(p, before) {
			tb.Fatalf("failed PutInstructions mutated params: %v -> %v", before, p)
		}
		return
	}
	if err != nil {
		tb.Fatalf("PutInstructions: %v", err)
	}
	if p["other"] != "keep" {
		tb.Fatalf("unrelated param changed: %v", p)
	}
	if p["supervision_instructions"] != prompts.RenderSupervisionSafety() {
		tb.Fatalf("startup instructions = %v", p["supervision_instructions"])
	}
	got, has := p["style_instructions"]
	if f.carries {
		if !has || got != f.block {
			tb.Fatalf("startup tone = %v (has %t), want %q", got, has, f.block)
		}
	} else if has {
		tb.Fatalf("startup tone = %v, want absent", got)
	}
}

func TestRapidSupervisionPolicyPutInstructionsErrorsAndStartupTone(t *testing.T) {
	hits := map[string]int{}
	for caseIdx := 0; caseIdx <= 3; caseIdx++ {
		rapidRunPutErrorCase(t, caseIdx, hits)
	}
	rapid.Check(t, func(t *rapid.T) {
		rapidRunPutErrorCase(t, rapid.IntRange(0, 3).Draw(t, "case"), nil)
	})
	for _, key := range []string{"guest_err", "leader_err", "startup_tone_set", "startup_tone_no_carry"} {
		if hits[key] == 0 {
			t.Fatalf("branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}
