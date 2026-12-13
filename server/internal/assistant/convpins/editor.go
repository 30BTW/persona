package convpins

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const ArchiveKey = "assistant.archived"

var (
	ErrUnavailable = i18n.Err("http-status.unavailable")
	ErrMissing     = i18n.Err("http-status.not_found")
	ErrRole        = i18n.Err("assistant-conversations.pin_role")
	ErrFull        = i18n.Err("assistant-conversations.pin_limit")
	ErrDeleted     = i18n.Err("assistant-conversation_delete.deleted")
	ErrArchived    = i18n.Err("assistant-conversations.inactive_direction")
	ErrStale       = i18n.Err("assistant-conversations.pin_stale")
)

type deletion struct {
	Hidden  bool   `json:"hidden_segment,omitempty"`
	Machine string `json:"machine_id"`
	ID      string `json:"session_id"`
}

type evidence struct {
	archives    map[string]*struct{}
	deleted     map[string]deletion
	sameMachine func(string, string) bool
}

func readEvidence(ctx context.Context, read func(context.Context, string, any) error, sameMachine func(string, string) bool) (evidence, error) {
	facts := evidence{sameMachine: sameMachine}
	if err := read(ctx, ArchiveKey, &facts.archives); err != nil {
		return facts, err
	}
	err := read(ctx, db.ConversationDeletionsKey, &facts.deleted)
	return facts, err
}

func (facts evidence) check(machine, id string) error {
	for _, row := range facts.deleted {
		if !row.Hidden && row.ID == id && (machine == "" || facts.sameMachine(row.Machine, machine)) {
			return ErrDeleted
		}
	}
	if facts.archives[id] != nil {
		return ErrArchived
	}
	return nil
}

func (facts evidence) visible(pins []assistantwire.ConversationPin) []assistantwire.ConversationPin {
	return slices.DeleteFunc(slices.Clone(pins), func(pin assistantwire.ConversationPin) bool {
		return facts.check(string(pin.MachineID), string(pin.ConversationID)) != nil
	})
}

func Project(ctx context.Context, store platform.Store, pins []assistantwire.ConversationPin, sameMachine func(string, string) bool) ([]assistantwire.ConversationPin, error) {
	if len(pins) == 0 {
		return nil, nil
	}
	if store == nil {
		return nil, ErrUnavailable
	}
	facts, err := readEvidence(ctx, func(ctx context.Context, key string, out any) error {
		_, err := store.Setting(ctx, key, out)
		return err
	}, sameMachine)
	if err != nil {
		return nil, err
	}
	return facts.visible(pins), nil
}

func CheckLeaders(ctx context.Context, write settings.ProfileEdit, ids []string, sameMachine func(string, string) bool, host func(string) string) error {
	facts, err := readEvidence(ctx, write.ReadGuarded, sameMachine)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := facts.check(host(id), id); err != nil {
			return err
		}
	}
	return nil
}

func Eligible(row proto.Session, manager, origin, ref string) bool {
	return row.Assistant && !row.IsDeleted() && !row.Archived && !row.IsAgentIntroduced() &&
		(row.Manager == "" || row.Manager == manager) && row.Space == "" &&
		origin != "aside" && origin != "subagent" && origin != "meeting" && origin != "weekly_review" && ref != assistantwire.PurposeOwnerWordsProgress
}

func Target(id, primary, owner string, machines []string, logical []db.LogicalConversation, sameMachine func(string, string) bool, lookup func(string) (proto.Session, bool)) (proto.Session, error) {
	rows := make(map[string]proto.Session)
	for _, machine := range machines {
		row, ok := lookup(machine)
		if !ok || !row.Assistant || row.SessionID != id || row.MachineID != "" && !sameMachine(row.MachineID, machine) {
			continue
		}
		row.MachineID = machine
		rows[machine] = row
	}
	for _, root := range logical {
		if root.Deleted && root.SessionID == id {
			delete(rows, root.MachineID)
		}
		for _, segment := range root.Segments {
			if segment.SessionID == id && root.SessionID != id {
				delete(rows, segment.MachineID)
			}
		}
	}
	lists := func(machine, _ string) bool { _, found := rows[machine]; return found }
	var target proto.Session
	for machine, row := range rows {
		if logicalrow.IsShadowedAssistant(machine, id, primary, func(string) string { return owner }, sameMachine, logical, lists) {
			continue
		}
		if target.MachineID != "" && !sameMachine(target.MachineID, machine) {
			return proto.Session{}, ErrUnavailable
		}
		target = row
	}
	if target.MachineID == "" {
		return target, ErrMissing
	}
	return target, nil
}

type Command struct {
	id                     string
	pin, convert, internal bool
}

func Cleanup(id string) Command { return Command{id: id, internal: true} }

func (cmd Command) Apply(ctx context.Context, write settings.ProfileEdit, pins *[]assistantwire.ConversationPin, leaders *[]string,
	main, background string, sameMachine func(string, string) bool, resolve func(string) (string, error)) (assistantwire.ConversationPinReceipt, error) {
	receipt := assistantwire.ConversationPinReceipt{ConversationID: wireids.ConversationID(cmd.id), Pinned: cmd.pin}
	if cmd.internal {
		receipt.Changed = DropPin(pins, cmd.id)
		return receipt, nil
	}
	if !settings.Conditional(write.Store()) {
		return receipt, ErrUnavailable
	}
	facts, err := readEvidence(ctx, write.ReadGuarded, sameMachine)
	if err != nil {
		return receipt, err
	}
	if err := facts.check("", cmd.id); err != nil && (cmd.pin || err != ErrArchived) {
		return receipt, err
	}
	if !cmd.pin {
		receipt.Changed = DropPin(pins, cmd.id)
		return receipt, nil
	}
	direction := slices.Contains(*leaders, cmd.id)
	if cmd.id == main || cmd.id == background || direction && !cmd.convert {
		return receipt, ErrRole
	}
	active := facts.visible(*pins)
	if slices.ContainsFunc(active, func(pin assistantwire.ConversationPin) bool { return pin.ConversationID == receipt.ConversationID }) {
		return receipt, nil
	}
	if cmd.convert && !direction {
		return receipt, ErrStale
	}
	machine, err := resolve(cmd.id)
	if err != nil {
		return receipt, err
	}
	if len(active) >= Limit {
		return receipt, ErrFull
	}
	if cmd.convert {
		End(leaders, cmd.id)
	}
	*pins = slices.Insert(active, 0, assistantwire.ConversationPin{ConversationID: receipt.ConversationID, MachineID: wireids.MachineID(machine)})
	receipt.Changed = true
	return receipt, nil
}

func (cmd Command) Finish(receipt assistantwire.ConversationPinReceipt, end func(string), publish func()) {
	if !receipt.Changed {
		return
	}
	if cmd.convert {
		end(cmd.id)
	} else if !cmd.internal {
		publish()
	}
}

func Save[T any](changed *bool) func(context.Context, settings.ProfileEdit, T) error {
	return func(ctx context.Context, write settings.ProfileEdit, record T) error {
		if *changed {
			return write.Put(ctx, map[string]any{settings.ProfileKey: record})
		}
		return write.CheckGuards(ctx)
	}
}

func Archives[T any](ctx context.Context, write settings.ProfileEdit, machine, id string, sameMachine func(string, string) bool) (map[string]*T, error) {
	rows := map[string]*T{}
	if err := write.ReadGuarded(ctx, ArchiveKey, &rows); err != nil {
		return nil, err
	}
	facts := evidence{sameMachine: sameMachine}
	if err := write.ReadGuarded(ctx, db.ConversationDeletionsKey, &facts.deleted); err != nil {
		return nil, err
	}
	if rows == nil {
		rows = map[string]*T{}
	}
	return rows, facts.check(machine, id)
}

func SaveArchive(ctx context.Context, write settings.ProfileEdit, profile, archives any, changed, identityChanged bool) error {
	if identityChanged {
		return write.Put(ctx, map[string]any{settings.ProfileKey: profile, ArchiveKey: archives})
	}
	if changed {
		return write.Put(ctx, map[string]any{ArchiveKey: archives})
	}
	return write.CheckGuards(ctx)
}
