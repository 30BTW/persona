package nodeslots

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	// ErrMoved: what is installed changed since it was read. The change syncs the computers itself.
	ErrMoved = errors.New("what is installed changed meanwhile")
	// ErrNoIdentities: an extension that was renamed cannot run on a node that keeps no identities.
	ErrNoIdentities = errors.New("the node keeps no extension identities")
	// ErrUnknownFiles: the slot has files, and which installation they belong to cannot be told. They stay.
	ErrUnknownFiles = errors.New("the files on this computer are from an unknown installation")

	errNotEmptied = errors.New("the files of the removed installation are still on this computer")
)

// Stamp is a time as nodes are told of it: at Postgres's microsecond precision before it was ever stored, or a reload
// would appear to move it backwards.
func Stamp(at time.Time) int64 { return at.Truncate(time.Microsecond).UnixNano() }

// Revision is p's committed revision for a node that has its slot named, 0 for one told of its ID alone.
func Revision(p *extension.Extension) int64 {
	if p.Record.StorageID == "" {
		return 0
	}
	return Stamp(p.Record.UpdatedAt)
}

// Identity is p's installation as nodes are told of it.
func Identity(p *extension.Extension) proto.PluginNodeIdentity {
	return proto.PluginNodeIdentity{ID: proto.PluginNodeExtensionID(p.Record.ID), StorageID: proto.PluginNodeStorageID(p.Record.StorageKey()),
		Revision: Revision(p), InstalledAt: Stamp(p.Record.InstalledAt)}
}

// Manager is what a sync of one computer needs of the extension manager.
type Manager interface {
	// Call asks the computer's node.
	Call(ctx context.Context, method string, params, out any) error
	// Current says whether all is still what is installed.
	Current(all []*extension.Extension) bool
	// Withdrawn says that a program of id must not run on this computer: id is not installed, not on or not picked for it.
	Withdrawn(id string) bool
}

// Plan is one sync of one computer.
type Plan struct {
	manager Manager
	kept    map[string]db.ExtensionNodeSlot
	node    proto.PluginNodeIdentityReply // as of its last answer
	all     []*extension.Extension
	adopted map[string]bool  // slots whose extension is told of its slot for this node only
	held    map[string]error // slots whose program must not run here now, and why
}

// Prepare stops what must not run on the computer and binds what may: afterwards the programs of Extensions that are
// not Held can start, and Sync is to follow. node is the node's answer to an empty plugin.node.identity. The caller
// holds the computer's sync lock.
func Prepare(ctx context.Context, m Manager, store any, node proto.PluginNodeIdentityReply, all []*extension.Extension) (*Plan, error) {
	s := &Plan{manager: m, node: node, all: slices.Clone(all), adopted: map[string]bool{}, held: map[string]error{}}
	if node.Supported {
		// Before the read below: when it fails nothing else is sent, and a program without a lease would run on.
		if err := s.stop(ctx); err != nil {
			return nil, err
		}
	}
	if reader, ok := store.(interface {
		ExtensionNodeSlots(context.Context) (map[string]db.ExtensionNodeSlot, error)
	}); ok {
		var err error
		if s.kept, err = reader.ExtensionNodeSlots(ctx); err != nil {
			return nil, err
		}
	}
	for i, p := range s.all {
		s.all[i] = s.adopt(p)
	}
	if !m.Current(s.all) {
		return nil, ErrMoved
	}
	if !node.Supported {
		if slices.ContainsFunc(s.all, func(p *extension.Extension) bool { return p.Record.StorageID != "" }) {
			return nil, ErrNoIdentities
		}
		return s, nil
	}
	// Slots the node has bound come first: one that takes back its earlier name frees the other's.
	order := slices.Clone(s.all)
	slices.SortStableFunc(order, func(a, b *extension.Extension) int {
		_, first := s.bound(a.Record.StorageKey())
		_, second := s.bound(b.Record.StorageKey())
		switch {
		case first == second:
			return 0
		case first:
			return -1
		}
		return 1
	})
	for _, p := range order {
		if p.Record.StorageID == "" {
			continue
		}
		err := s.bind(ctx, p)
		if err == nil {
			continue
		}
		if !errors.Is(err, ErrUnknownFiles) && !errors.Is(err, errNotEmptied) {
			// One extension the node refuses must not hold up the others; a lost answer may have been a yes.
			var now proto.PluginNodeIdentityReply
			if lost := m.Call(ctx, proto.MethodPluginNodeIdentity, proto.PluginNodeIdentityRequest{}, &now); lost != nil {
				return nil, err
			}
			s.node = now
			if has, ok := s.bound(p.Record.StorageKey()); ok && has == Identity(p) {
				continue
			}
		}
		s.held[p.Record.StorageKey()] = err
	}
	return s, nil
}

// stop ends the programs the computer may have running that it is not to run any more. Stopping one that is not running
// does nothing.
func (s *Plan) stop(ctx context.Context) error {
	ids := map[string]bool{}
	for _, slot := range s.node.Slots {
		if !slot.Retired && s.files(slot.StorageID.String()) {
			ids[slot.ID.String()] = true
		}
	}
	for _, slot := range s.node.OwnedSlots {
		if _, bound := s.bound(slot.String()); !bound {
			ids[slot.String()] = true // it runs under its slot's name
		}
	}
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		if !s.manager.Withdrawn(id) {
			continue
		}
		if err := s.manager.Call(ctx, proto.MethodPluginNodeStop, map[string]string{"id": id}, nil); err != nil {
			return err
		}
	}
	return nil
}

// adopt is p with its slot named, as a node that binds installations is told of it: the registry and the nodes that
// do not bind stay as they are.
func (s *Plan) adopt(p *extension.Extension) *extension.Extension {
	if !s.node.Supported || p.Record.StorageID != "" || p.Record.Source != extension.SourceInstalled && p.Record.Source != extension.SourceDev {
		return p
	}
	// One under development by the first name of a renamed extension does not get that one's slot.
	if p.Record.Source == extension.SourceDev && slices.ContainsFunc(s.all, func(other *extension.Extension) bool {
		return other.Record.ID != p.Record.ID && other.Record.StorageKey() == p.Record.ID
	}) {
		return p
	}
	adopted := *p
	adopted.Record.StorageID = p.Record.StorageKey()
	s.adopted[adopted.Record.StorageID] = true
	return &adopted
}

// Extensions is what is installed, as this node is told of it.
func (s *Plan) Extensions() []*extension.Extension { return s.all }

// Held is why p's program must not run on the computer now, nil when it may.
func (s *Plan) Held(p *extension.Extension) error { return s.held[p.Record.StorageKey()] }

// since is the first installation whose files p may use, in the node's time; known is false when nothing says. fresh
// says that p took over nothing: only what was bound to p itself is its own.
func (s *Plan) since(p *extension.Extension) (at int64, known, fresh bool) {
	slot := s.kept[p.Record.StorageKey()]
	data := slot.Installed
	if p.Record.Source == extension.SourceDev {
		// It has no row of its own, and uses what is kept in its slot. A row there without that is of a reinstall the
		// registry is about to have: the data was kept until then.
		if slot.Retained != nil {
			data = slot.Retained
		} else if data == nil && s.kept != nil {
			return Stamp(p.DevelopedSince), true, true
		}
	} else if data != nil && data.InstalledAt.UnixNano() != Identity(p).InstalledAt {
		data = nil // another installation's
	}
	if data == nil || data.Since.IsZero() {
		return 0, false, false
	}
	at = data.Since.UnixNano()
	return at, true, at == Identity(p).InstalledAt
}

// develops says whether p is under development over files of installation has that are not from before what an older
// manager kept in the slot.
func (s *Plan) develops(p *extension.Extension, has proto.PluginNodeIdentity) bool {
	kept := s.kept[p.Record.StorageKey()].Retained
	return p.Record.Source == extension.SourceDev && kept != nil && has.InstalledAt >= kept.InstalledAt.UnixNano()
}

// bind tells the node that p's slot is this installation's, and has it empty the slot when the files in it were
// removed. A node empties a slot when its installation and its revision advance together, and only then: files that
// stay are carried over in two steps, the revision first.
func (s *Plan) bind(ctx context.Context, p *extension.Extension) error {
	slot := Identity(p)
	key := slot.StorageID.String()
	if s.nameTaken(slot) {
		return ErrUnknownFiles
	}
	has, bound := s.bound(key)
	files := s.files(key)
	since, known, fresh := s.since(p)
	switch {
	case bound && has == slot:
		return nil
	case !bound:
		// A node that does not say what it has follows the name, as it did before it was told of installations.
		if files && s.node.OwnedSlots != nil && fresh {
			return ErrUnknownFiles
		}
	case has.InstalledAt > slot.InstalledAt || has.Revision > slot.Revision:
		return ErrUnknownFiles
	case has.InstalledAt == slot.InstalledAt || has.Retired || !files:
	case known && has.InstalledAt < since, fresh && has.ID != slot.ID:
		if has.Revision == slot.Revision {
			return ErrUnknownFiles
		}
		if err := s.commit(ctx, slot); err != nil {
			return err
		}
		if s.node.OwnedSlots != nil && s.files(key) {
			return errNotEmptied
		}
		return nil
	case known || s.develops(p, has):
		if has.Revision < slot.Revision {
			carried := slot
			carried.InstalledAt = has.InstalledAt
			if err := s.commit(ctx, carried); err != nil {
				return err
			}
		}
	default:
		return ErrUnknownFiles
	}
	return s.commit(ctx, slot)
}

func (s *Plan) commit(ctx context.Context, slot proto.PluginNodeIdentity) error {
	var now proto.PluginNodeIdentityReply
	if err := s.manager.Call(ctx, proto.MethodPluginNodeIdentity, proto.PluginNodeIdentityRequest{Slots: []proto.PluginNodeIdentity{slot}}, &now); err != nil {
		return err
	}
	s.node = now
	return nil
}

// nameTaken says that the node has slot's name for another slot whose files are to stay. Binding the name here would
// have it empty that one.
func (s *Plan) nameTaken(slot proto.PluginNodeIdentity) bool {
	return slices.ContainsFunc(s.node.Slots, func(other proto.PluginNodeIdentity) bool {
		key := other.StorageID.String()
		return other.ID == slot.ID && other.StorageID != slot.StorageID && !other.Retired && s.stays(key, other) && s.files(key)
	})
}

// files says whether the node may have files in slot key.
func (s *Plan) files(key string) bool {
	return s.node.OwnedSlots == nil || slices.Contains(s.node.OwnedSlots, proto.PluginNodeStorageID(key))
}

func (s *Plan) bound(key string) (proto.PluginNodeIdentity, bool) {
	i := slices.IndexFunc(s.node.Slots, func(slot proto.PluginNodeIdentity) bool { return slot.StorageID.String() == key })
	if i < 0 {
		return proto.PluginNodeIdentity{}, false
	}
	return s.node.Slots[i], true
}

// stays says whether slot key, bound as has, is to stay on the computer. What is kept for a reinstall does, unless
// the computer has the files of an installation from before the kept data.
func (s *Plan) stays(key string, has proto.PluginNodeIdentity) bool {
	if slices.ContainsFunc(s.all, func(p *extension.Extension) bool { return p.Record.StorageKey() == key }) || s.kept[key].Installed != nil {
		return true
	}
	kept := s.kept[key].Retained
	return kept != nil && (has.InstalledAt == 0 || kept.Since.IsZero() || has.InstalledAt >= kept.Since.UnixNano())
}

// Sync is the whole state for the node: programs run.
func (s *Plan) Sync(programs []proto.PluginNodeProgram) proto.PluginNodeSync {
	out := proto.PluginNodeSync{Revision: s.node.Revision, Identity: s.node.Supported, Programs: programs}
	runs := map[string]bool{}
	for _, program := range programs {
		runs[program.StorageKey()] = true
	}
	keys := maps.Clone(s.adopted)
	for _, p := range s.all {
		keys[p.Record.StorageKey()] = true
	}
	for key := range s.kept {
		keys[key] = true
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		has, bound := s.bound(key)
		if !s.stays(key, has) || has.Retired {
			continue // a retired slot is empty, and the node refuses its name
		}
		out.Installed = append(out.Installed, key)
		if bound { // the node refuses a sync that names a slot it has bound without that binding
			out.InstalledSlots = append(out.InstalledSlots, has)
		}
		installed := slices.ContainsFunc(s.all, func(p *extension.Extension) bool { return p.Record.StorageKey() == key })
		// A renamed one that is off keeps its packages, for a rollback. A built-in may have the slot of a kept one.
		if !installed || !runs[key] && (s.adopted[key] || s.kept[key].Retained != nil) {
			out.Retained = append(out.Retained, key)
		}
	}
	return out
}
