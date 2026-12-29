package direction

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole/supervisionroleadapt"
)

// assistant.supervision_roles supplements Direction.RoleInEffect for main, background and side conversations that
// have no direction record. In particular, a manager upgraded while an old full-policy process works must not invent
// a role-filtered fingerprint for it. An idle send records its proposed role with the send's NotesCarry: a refusal
// restores the previous role, while acceptance keeps it durably for later working sends and manager restarts.
const supervisionRolesKey = "assistant.supervision_roles"

type supervisionRoleBook struct {
	mu       sync.Mutex
	loaded   bool
	m        map[string]string
	dirty    bool // an accepted or rolled-back in-memory role still needs its durable write retried
	inflight map[string]*supervisionRoleFlight
}

type supervisionRoleFlight struct {
	moved []*supervisionRoleMove
}

// supervisionRoleMove is one in-flight role change. The book's map holds the newest proposed role, just as a direction
// holds its newest notes move; prev restores the last confirmed role when every carrier of this move was refused.
type supervisionRoleMove struct {
	key      string
	prev     string
	hadPrev  bool
	role     string
	carriers int
}

// supervisionRoleKey is unambiguous without NUL, which PostgreSQL jsonb rejects even in an escaped object key.
func supervisionRoleKey(machine, id string) string {
	return strconv.Itoa(len(machine)) + ":" + machine + id
}

// validSupervisionRole is the role a stored word names; an empty or unknown word names none, which its readers fail
// closed on.
func validSupervisionRole(word string) (role supervisionrole.Role, ok bool) {
	supervisionroleadapt.Restore(supervisionroleadapt.Record{Role: word}).Match(
		func(r supervisionrole.Role) { role, ok = r, true }, func() {})
	return role, ok
}

// supervisionRoleWord is role as a direction's RoleInEffect and the supplement store it.
func supervisionRoleWord(role supervisionrole.Role) string {
	return supervisionroleadapt.Store(role).Role
}

// loadRoles loads the supplement once; b.mu is held. Unknown roles are ignored by its readers and fail closed to
// the complete legacy policy, never to a broader role-filtered one.
func (o *Owner) loadRoles(ctx context.Context) bool {
	b := &o.roles
	if b.loaded {
		return true
	}
	m := map[string]string{}
	if st := o.core.Store(); st != nil {
		if _, err := st.Setting(ctx, supervisionRolesKey, &m); err != nil {
			o.core.Logf("load assistant supervision roles: %v", err)
			return false
		}
	}
	if m == nil {
		m = map[string]string{}
	}
	b.m, b.loaded = m, true
	return true
}

// saveRoles persists the newest proposed roles; b.mu is held.
func (o *Owner) saveRoles(ctx context.Context) error {
	st := o.core.Store()
	if st == nil {
		return nil
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	return st.PutSetting(writeCtx, supervisionRolesKey, o.roles.m)
}

// WorkingRole returns the role already in effect. A direction record is authoritative once one exists;
// conversations without one use the supplement. The records stay locked for both looks, or a role on its way from one to
// the other would be seen in neither. A read failure or absent legacy baseline retains the complete policy.
func (o *Owner) WorkingRole(ctx context.Context, machine, id string) (role supervisionrole.Role, ok bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.load(ctx) {
		return role, false
	}
	if d := o.m[id]; d != nil {
		return validSupervisionRole(d.RoleInEffect)
	}
	b := &o.roles
	b.mu.Lock()
	defer b.mu.Unlock()
	if !o.loadRoles(ctx) {
		return role, false
	}
	return validSupervisionRole(b.m[supervisionRoleKey(machine, id)])
}

// RecordRole proposes an idle role on a send whose outcome its caller reports. Direction records use their
// own notes/role move instead. A policy-only lookup has no carry and therefore cannot create a baseline that a later
// send might present without the node ever accepting it.
func (o *Owner) RecordRole(ctx context.Context, machine, id string, role supervisionrole.Role) error {
	return o.recordRole(ctx, machine, id, role, false)
}

// RecordAcceptedRole records a compact startup policy after the node returned its new conversation id.
// If the durable write fails, the accepted in-memory role still prevents this manager from changing a working process
// back to the full fingerprint; the error is logged by the caller and the write is retried by a later idle selection.
func (o *Owner) RecordAcceptedRole(ctx context.Context, machine, id string, role supervisionrole.Role) error {
	return o.recordRole(ctx, machine, id, role, true)
}

func (o *Owner) recordRole(ctx context.Context, machine, id string, role supervisionrole.Role, accepted bool) error {
	_, recorded, loaded := o.Snapshot(ctx, id)
	if !loaded {
		return errRolesUnread
	}
	if recorded {
		return nil
	}
	carry := carryOf(ctx)
	b := &o.roles
	b.mu.Lock()
	defer b.mu.Unlock()
	if carry != nil && carry.roleDone {
		return nil // a hub retry's policy step already ran, or this send already settled
	}
	if !o.loadRoles(ctx) {
		return errRolesUnread
	}
	key, word := supervisionRoleKey(machine, id), supervisionRoleWord(role)
	if b.m[key] == word {
		if b.dirty {
			if err := o.saveRoles(ctx); err != nil {
				return err
			}
			b.dirty = false
		}
		if carry != nil {
			carry.roleDone = true
			if f := b.inflight[key]; f != nil {
				for i := len(f.moved) - 1; i >= 0; i-- {
					if m := f.moved[i]; m.role == word {
						m.carriers++
						carry.role = m
						break
					}
				}
			}
		}
		return nil
	}
	if carry == nil && !accepted {
		return errRolesUnread
	}
	previous, existed := b.m[key]
	m := &supervisionRoleMove{key: key, prev: previous, hadPrev: existed, role: word, carriers: 1}
	b.m[key] = word
	if err := o.saveRoles(ctx); err != nil {
		if accepted {
			b.dirty = true
		} else if existed {
			b.m[key] = previous
		} else {
			delete(b.m, key)
		}
		return err
	}
	b.dirty = false
	if carry != nil {
		if b.inflight == nil {
			b.inflight = map[string]*supervisionRoleFlight{}
		}
		f := b.inflight[key]
		if f == nil {
			f = &supervisionRoleFlight{}
			b.inflight[key] = f
		}
		if f.moved = append(f.moved, m); len(f.moved) > notesInFlightMost {
			f.moved = f.moved[1:]
		}
		carry.role, carry.roleDone = m, true
	}
	return nil
}

func (o *Owner) carryHasRole(carry *NotesCarry) bool {
	o.roles.mu.Lock()
	has := carry.role != nil
	o.roles.mu.Unlock()
	return has
}

// settleRole settles the supplement's part of a send. It mirrors settleNotes: acceptance confirms
// this and every earlier move; refusal restores the previous role once no other in-flight send carries this one.
func (o *Owner) settleRole(ctx context.Context, carry *NotesCarry, taken bool) {
	b := &o.roles
	b.mu.Lock()
	defer b.mu.Unlock()
	carry.roleDone = true
	m := carry.role
	carry.role = nil
	if m == nil {
		return
	}
	f := b.inflight[m.key]
	i := -1
	if f != nil {
		i = slices.Index(f.moved, m)
	}
	switch {
	case i < 0:
		return
	case taken:
		f.moved = f.moved[i+1:]
	case m.carriers > 1:
		m.carriers--
		return
	default:
		f.moved = slices.Delete(f.moved, i, i+1)
		if i < len(f.moved) {
			f.moved[i].prev, f.moved[i].hadPrev = m.prev, m.hadPrev
		} else if b.m[m.key] == m.role {
			if m.hadPrev {
				b.m[m.key] = m.prev
			} else {
				delete(b.m, m.key)
			}
			err := o.saveRoles(ctx)
			b.dirty = err != nil
			if err != nil {
				o.core.Logf("roll back assistant supervision role: %v", err)
			}
		}
	}
	if len(f.moved) == 0 {
		delete(b.inflight, m.key)
	}
}

var errRolesUnread = errors.New("the assistant's supervision roles could not be read or no send can settle a new role")

// RolesMoved moves a proven supplement baseline, whichever role it is, onto a direction record after leader membership
// commits. machines are where the conversations that joined or left the leaders are. A role a send still out only
// proposes proves nothing, so it leaves the direction's role unknown until the direction's own next idle send. Once the
// record is saved, the supplement holds nothing for its conversation.
// A pre-upgrade process with no recorded baseline stays unknown: assuming its old side/leader role would invent a
// compact fingerprint it never received, so its working sends correctly retain the complete legacy policy instead.
func (o *Owner) RolesMoved(ctx context.Context, before, after []string, machines map[string]string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.load(ctx) {
		return
	}
	changed, moved := false, []string(nil)
	move := func(ids, other []string, ended bool) {
		for _, id := range ids {
			if slices.Contains(other, id) {
				continue
			}
			machine := machines[id]
			d := o.m[id]
			if d == nil {
				now := o.now()
				d = &Direction{MachineID: machine, By: ByAssistant, At: now}
				if ended {
					d.EndedAt = &now
				}
			} else if d.Outside == nil && d.MachineID == "" && machine != "" {
				d.MachineID, changed = machine, true
			}
			key := supervisionRoleKey(machine, id)
			held, proposed := o.heldRole(ctx, key)
			if held == "" {
				continue
			}
			if d.RoleInEffect == "" && !proposed {
				d.RoleInEffect = held
			}
			o.m[id], moved, changed = d, append(moved, key), true
		}
	}
	move(before, after, true)
	move(after, before, false)
	if !changed {
		return
	}
	if err := o.save(ctx); err != nil {
		o.core.Logf("save assistant directions: %v", err)
		return
	}
	o.dropRoles(ctx, moved)
}

// heldRole is the role the supplement holds for a conversation ("" none), and whether a send still out proposes it.
func (o *Owner) heldRole(ctx context.Context, key string) (role string, proposed bool) {
	b := &o.roles
	b.mu.Lock()
	defer b.mu.Unlock()
	if !o.loadRoles(ctx) {
		return "", false
	}
	return b.m[key], b.inflight[key] != nil
}

// dropRoles takes conversations whose directions are saved out of the supplement, with what their sends proposed.
func (o *Owner) dropRoles(ctx context.Context, keys []string) {
	if len(keys) == 0 {
		return
	}
	b := &o.roles
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, key := range keys {
		delete(b.m, key)
		delete(b.inflight, key)
	}
	err := o.saveRoles(ctx)
	b.dirty = err != nil
	if err != nil {
		o.core.Logf("move assistant supervision role onto its direction: %v", err)
	}
}
