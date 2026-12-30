package convpins

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings are the sidebar's lists of chats, one for every device: a segment of the flat assistant profile. A copy may
// be changed and dropped: no change reaches into a list another copy holds.
type Settings struct{ v stored }

// stored is the persisted shape. It stays unnamed (an alias), so a decode error names only the member.
type stored = struct {
	// RecentTaskChats: Recent lists the chats a scheduled task or the background supervisor started too, by last
	// activity with the others (#8324; since #6228 they are only in All chats). Display only; nil is off.
	RecentTaskChats *bool `json:"recent_task_chats,omitempty"`
	// ConversationOrder is the user's manual order of ordinary conversation ids (#12017). Empty keeps activity-time
	// ordering. Clients append ids they do not currently hold so a limited read cannot silently discard the rest.
	ConversationOrder        []string                              `json:"conversation_order,omitempty"`
	PinnedConversations      []assistantwire.ConversationPin       `json:"pinned_conversations,omitempty"`
	AgentConversations       []assistantwire.ConversationPlacement `json:"agent_conversations,omitempty"`
	PinnedDirectionsMigrated bool                                  `json:"pinned_directions_migrated,omitempty"`
	// GroupedPinOrigins records conversations that entered a custom sidebar group straight from Pinned,
	// so removing that group (Ungroup) can restore them to Pinned near their earlier position (#48698).
	GroupedPinOrigins []groupedPinOrigin `json:"grouped_pin_origins,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Pins are the pinned chats in their order.
func (s Settings) Pins() []assistantwire.ConversationPin { return s.v.PinnedConversations }

// SetPins replaces them.
func (s *Settings) SetPins(pins []assistantwire.ConversationPin) { s.v.PinnedConversations = pins }

// ValidPins are the pins without blanks, repeats and the two conversations that are never pinned.
func (s Settings) ValidPins(main, background string, valid func(string) bool) []assistantwire.ConversationPin {
	return Normalize(s.v.PinnedConversations, main, background, valid)
}

// NormalizeGroupPinOrigins drops invalid, blank, duplicate, main, or background Pinned-origin records.
func (s *Settings) NormalizeGroupPinOrigins(main, background string, valid func(string) bool) {
	s.v.GroupedPinOrigins = normalizeGroupedPinOrigins(s.v.GroupedPinOrigins, main, background, valid)
}

// Has reports whether id is pinned.
func (s Settings) Has(id string) bool { return HasPin(s.v.PinnedConversations, id) }

// Drop unpins id, clears any grouped-pin origin for it, and reports whether either changed.
func (s *Settings) Drop(id string) bool {
	pinDropped := DropPin(&s.v.PinnedConversations, id)
	originDropped := s.DropGroupPinOrigin(id)
	return pinDropped || originDropped
}

// Placements are the chats listed with the Agents.
func (s Settings) Placements() []assistantwire.ConversationPlacement { return s.v.AgentConversations }

// DropPlacement takes id out of the Agents list and reports whether it was there.
func (s *Settings) DropPlacement(id string) bool { return DropPlacement(&s.v.AgentConversations, id) }

// Order is the user's manual order.
func (s Settings) Order() []string { return s.v.ConversationOrder }

// SetOrder saves an order NormalizeConversationOrder returned.
func (s *Settings) SetOrder(ids []string) { s.v.ConversationOrder = ids }

// Migrated reports whether the directions that existed before pins were pinned once.
func (s Settings) Migrated() bool { return s.v.PinnedDirectionsMigrated }

// SetMigrated records that.
func (s *Settings) SetMigrated(done bool) { s.v.PinnedDirectionsMigrated = done }

// ReadOnly drops what only the pin and placement routes may write, from a settings request.
func (s *Settings) ReadOnly() {
	s.v.PinnedConversations, s.v.AgentConversations, s.v.PinnedDirectionsMigrated, s.v.GroupedPinOrigins = nil, nil, false, nil
}

// RecentTasks reports whether Recent lists the chats tasks started. Off unless saved on.
func (s Settings) RecentTasks() bool { return s.v.RecentTaskChats != nil && *s.v.RecentTaskChats }

// ListRecentTasks saves the switch; nil is never set.
func (s *Settings) ListRecentTasks(on *bool) { s.v.RecentTaskChats = on }

// SavedRecentTasks is a copy of the saved switch, or of what a request carries; nil when there is none.
func (s Settings) SavedRecentTasks() *bool {
	if s.v.RecentTaskChats == nil {
		return nil
	}
	return new(*s.v.RecentTaskChats)
}

// Promote defaults a new direction to pinned, off the Agents list, and reports whether anything changed.
func (s *Settings) Promote(ctx context.Context, write settings.ProfileEdit, leaders *[]string, id, machine string, maxLeaders int, sameMachine func(string, string) bool) (bool, error) {
	added, err := Promote(ctx, write, &s.v.PinnedConversations, leaders, id, machine, maxLeaders, sameMachine)
	if err != nil {
		return false, err
	}
	placedDropped := s.DropPlacement(id)
	originCleared := (added || s.Has(id)) && s.DropGroupPinOrigin(id)
	return placedDropped || added || originCleared, nil
}

// Lead is ApplyLeaders on these lists.
func (s *Settings) Lead(ctx context.Context, write settings.ProfileEdit, leaders *[]string, next []string, sameMachine func(string, string) bool, host func(string) string) error {
	if err := ApplyLeaders(ctx, write, &s.v.PinnedConversations, &s.v.AgentConversations, leaders, next, sameMachine, host); err != nil {
		return err
	}
	for _, pin := range s.v.PinnedConversations {
		s.DropGroupPinOrigin(string(pin.ConversationID))
	}
	return nil
}

// Migrate pins the directions that existed before pins, once.
func (s *Settings) Migrate(ctx context.Context, write settings.ProfileEdit, leaders []string, sameMachine func(string, string) bool, fallback func(string) string, grouped func() (func(string) bool, error)) error {
	if err := Migrate(ctx, write, &s.v.PinnedConversations, leaders, sameMachine, fallback, grouped); err != nil {
		return err
	}
	s.SetMigrated(true)
	return nil
}

// Place moves an eligible chat to the Agents list or back (ApplyPlacementWithChannel).
func (s *Settings) Place(ctx context.Context, write settings.ProfileEdit, leaders []string, main, background, id string, listed bool, valid func(string) bool, sameMachine func(string, string) bool,
	resolve func(string) (machine, origin, ref string, err error), channelEligible func(string) bool) (assistantwire.ConversationPlacementReceipt, string, error) {
	s.v.PinnedConversations = s.ValidPins(main, background, valid)
	s.v.AgentConversations = NormalizePlacements(s.v.AgentConversations, main, background, valid)
	s.v.GroupedPinOrigins = normalizeGroupedPinOrigins(s.v.GroupedPinOrigins, main, background, valid)
	receipt, touched, err := ApplyPlacementWithChannel(ctx, write, &s.v.AgentConversations, &s.v.PinnedConversations, leaders, main, background, id, listed, false, sameMachine, resolve, channelEligible)
	if err == nil && listed && s.DropGroupPinOrigin(id) {
		receipt.Changed = true
	}
	return receipt, touched, err
}

// Edit applies cmd to the pins (ApplyTrackedWithLimit).
func (s *Settings) Edit(ctx context.Context, cmd Command, write settings.ProfileEdit, leaders *[]string, main, background string, maxLeaders int, valid func(string) bool, sameMachine func(string, string) bool,
	resolve func(string) (string, error), promoted *bool) (assistantwire.ConversationPinReceipt, error) {
	s.v.PinnedConversations = s.ValidPins(main, background, valid)
	s.v.GroupedPinOrigins = normalizeGroupedPinOrigins(s.v.GroupedPinOrigins, main, background, valid)
	receipt, err := cmd.ApplyTrackedWithLimit(ctx, write, &s.v.PinnedConversations, leaders, main, background, maxLeaders, sameMachine, resolve, promoted)
	if err == nil && s.DropGroupPinOrigin(cmd.id) {
		receipt.Changed = true
	}
	return receipt, err
}
