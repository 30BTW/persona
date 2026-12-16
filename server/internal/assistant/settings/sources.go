package settings

import (
	"reflect"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type origin struct{ kind uint8 }

var (
	// The zero origin is the hub.
	manager  = origin{1}
	builtin  = origin{2}
	explicit = origin{3}
)

type explanation struct {
	machine, launcher, notes, voice, owner, knowledge origin
}

// DomainInputs is the immutable part of one merge used by non-task settings.
// The bus owns the decoded launcher lists. No input points back into the file.
type DomainInputs struct {
	machines                                       []string
	defaults                                       defaults
	why                                            explanation
	language                                       i18n.Lang
	owner, name                                    string
	standby, occurrences, kbOff, kbReadOnly        bool
	autonomy, reversible, rewindOff, autoMemoryOff bool
	launchers                                      map[string][]assistantwire.ConfiguredLauncher
}

type defaults struct {
	machine         wireids.MachineID
	launcher, notes string
	voice           proto.OutboundVoiceGateMode
}

func domainInputs(h assistantwire.Hello, own ownconfig.Config) DomainInputs {
	p := h.Assistant
	in := DomainInputs{
		machines: slices.Clone(p.Machines), launchers: h.Models.Launchers,
		defaults: defaults{wireids.MachineID(p.MachineID), p.Launcher, strings.TrimSpace(h.OwnerNotes), p.OutboundVoiceGate},
		language: i18n.Lang(h.Locale).Or(i18n.Default), owner: strings.TrimSpace(h.Owner), name: h.AssistantName,
		standby: p.Standby, occurrences: h.NotifyOccurrences,
		autonomy: p.InternalFleetAutonomy, reversible: p.AutoApproveReversibleSettings,
		rewindOff: p.AssistantRewindOff, autoMemoryOff: p.AutoMemoryOff,
	}
	if h.KB != nil {
		in.kbOff, in.kbReadOnly = h.KB.Off, !h.KB.Off && h.KB.ReadOnly
	}
	if own.KB != nil {
		in.why.knowledge = manager
	}
	if a := own.Assistant; a != nil {
		if a.Machine != nil && slices.Contains(in.machines, *a.Machine) {
			in.why.machine = manager
		}
		if a.Launcher != nil {
			in.why.launcher = manager
		}
		if a.Notes != nil {
			in.why.notes = manager
		}
		if a.Owner != nil {
			in.why.owner = manager
		}
		in.why.voice = manager
	}
	return in
}

// SavedDefaults is the saved non-task projection used during a merge.
type SavedDefaults struct {
	main     wireids.SessionID
	route    wireids.MachineID
	zone     string
	machine  wireids.MachineID
	launcher string
	notes    *string
	voice    *proto.OutboundVoiceGateMode
}

func Saved(machine, launcher string, notes *string, voice *proto.OutboundVoiceGateMode) SavedDefaults {
	return SavedDefaults{machine: wireids.MachineID(machine), launcher: launcher, notes: notes, voice: voice}
}

// WithMain records the remaining non-task profile fields that the hub reads.
// They have no manager override and only change on a new saved value.
func (s SavedDefaults) WithMain(main, route, zone string) SavedDefaults {
	s.main, s.route, s.zone = wireids.SessionID(main), wireids.MachineID(route), zone
	return s
}

func (s SavedDefaults) placement(in DomainInputs) (defaults, explanation) {
	v, why := in.defaults, in.why
	if s.machine != "" && slices.Contains(in.machines, s.machine.String()) {
		v.machine, why.machine = s.machine, explicit
	}
	if s.launcher != "" {
		v.launcher, why.launcher = s.launcher, explicit
	} else if v.launcher == "" {
		v.launcher, why.launcher = "claude", builtin
	}
	return v, why
}

func (s SavedDefaults) resolve(in DomainInputs) (defaults, explanation) {
	v, why := s.placement(in)
	if s.notes != nil {
		v.notes, why.notes = strings.TrimSpace(*s.notes), explicit
	}
	v.voice = outboundvoice.ResolveGateMode(s.voice, v.voice)
	if s.voice != nil && s.voice.Valid() {
		why.voice = explicit
	} else if in.defaults.voice == "" {
		why.voice = builtin
	}
	return v, why
}

// Placement uses the same resolution as a source change, without reading a file.
func Placement(machine, launcher string, p assistantwire.Placement) (string, string) {
	v, _ := Saved(machine, launcher, nil, nil).placement(DomainInputs{
		machines: p.Machines, defaults: defaults{machine: wireids.MachineID(p.MachineID), launcher: p.Launcher},
	})
	return v.machine.String(), v.launcher
}

// SourceChanges names the consumers of the changed projections. The zero
// value has no effects. A view change alone never requests a snapshot.
type SourceChanges struct {
	view, profile, inventory, language, knowledge, extensions, zone bool
	launchers                                                       []wireids.MachineID
}

func (c SourceChanges) View() bool                     { return c.view }
func (c SourceChanges) Profile() bool                  { return c.profile }
func (c SourceChanges) Inventory() bool                { return c.inventory }
func (c SourceChanges) Language() bool                 { return c.language }
func (c SourceChanges) Context() bool                  { return c.inventory || c.knowledge || c.zone }
func (c SourceChanges) Extensions() bool               { return c.extensions }
func (c SourceChanges) Launchers() []wireids.MachineID { return c.launchers }

func externalChanges(a, b DomainInputs) SourceChanges {
	c := SourceChanges{inventory: !slices.Equal(a.machines, b.machines), language: a.language != b.language,
		knowledge: a.kbOff != b.kbOff || a.kbReadOnly != b.kbReadOnly}
	c.extensions = c.inventory || c.knowledge || c.language || a.owner != b.owner ||
		a.standby != b.standby || a.occurrences != b.occurrences
	c.view = c.inventory || c.knowledge || c.language || a.owner != b.owner || a.name != b.name ||
		a.autonomy != b.autonomy || a.reversible != b.reversible || a.rewindOff != b.rewindOff || a.autoMemoryOff != b.autoMemoryOff
	for id, list := range a.launchers {
		if id != "" && !reflect.DeepEqual(list, b.launchers[id]) {
			c.launchers = append(c.launchers, wireids.MachineID(id))
		}
	}
	for id := range b.launchers {
		if _, had := a.launchers[id]; id != "" && !had {
			c.launchers = append(c.launchers, wireids.MachineID(id))
		}
	}
	c.view = c.view || len(c.launchers) != 0
	return c
}

// Compare resolves both sides with the same saved choices. A masked change
// does not invalidate a consumer. Only placement reaches Snapshot.Profile.
func Compare(oldInputs, newInputs DomainInputs, saved SavedDefaults) SourceChanges {
	a, b := oldInputs, newInputs
	c := externalChanges(a, b)
	if c.inventory || a.defaults != b.defaults || a.why != b.why {
		before, was := saved.resolve(a)
		after, now := saved.resolve(b)
		c.profile = before.machine != after.machine || before.launcher != after.launcher
		c.view = c.view || before != after || was != now
	}
	return c
}

// withPriorSave accounts separately for a concurrent durable edit. Compare
// the actual endpoints so opposing changes cannot publish a transient value.
func (c SourceChanges) withPriorSave(a, b DomainInputs, previous, saved SavedDefaults) SourceChanges {
	old, was := previous.resolve(a)
	next, now := saved.resolve(b)
	c.zone = previous.zone != saved.zone
	c.profile = c.zone || previous.main != saved.main || previous.route != saved.route ||
		old.machine != next.machine || old.launcher != next.launcher
	c.view = c.view || c.profile || old != next || was != now
	return c
}
