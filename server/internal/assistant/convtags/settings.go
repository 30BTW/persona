package convtags

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings are the sidebar's groups and filter row: a segment of the flat assistant profile. Both members are always
// written, null when they were never set.
type Settings struct{ v stored }

// stored is the persisted shape. It stays unnamed (an alias), so a decode error names only the member.
type stored = struct {
	// ConversationTagFilters is the user's exact filter-entry order above the conversation list (#12018). Nil keeps
	// the automatic all-in-use-tag row; a non-nil empty list is a deliberately customized empty row.
	ConversationTagFilters []string `json:"conversation_tag_filters"`
	// ConversationGroups are the groups of chats in their order, each a tag and its color (#25940). Nil is never set,
	// and the filter entries stand in (Groups); an empty list is no group.
	ConversationGroups []assistantwire.ConversationGroup `json:"conversation_groups"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Groups is the group list in effect.
func (s Settings) Groups() []assistantwire.ConversationGroup {
	return Groups(s.v.ConversationGroups, s.v.ConversationTagFilters)
}

// SavedGroups is the group list as saved, nil when it was never set.
func (s Settings) SavedGroups() []assistantwire.ConversationGroup { return s.v.ConversationGroups }

// Filters are the saved filter entries.
func (s Settings) Filters() []string { return s.v.ConversationTagFilters }

// Set saves both.
func (s *Settings) Set(groups []assistantwire.ConversationGroup, filters []string) {
	s.v.ConversationGroups, s.v.ConversationTagFilters = groups, filters
}

// ShowGroups makes the list in effect the group list, for a view.
func (s *Settings) ShowGroups() { s.v.ConversationGroups = s.Groups() }

// GroupedChecker is ReadGroupedChecker on these groups.
func (s Settings) GroupedChecker(ctx context.Context, write settings.ProfileEdit) (func(string) bool, error) {
	return ReadGroupedChecker(ctx, write, s.v.ConversationGroups, s.v.ConversationTagFilters)
}

// Edit applies the lists a settings request carries (ApplyProfileGroupFields).
func (s *Settings) Edit(ctx context.Context, write settings.ProfileEdit, writeGroups bool, groups []assistantwire.ConversationGroup, writeFilters bool, filters []string,
	sync func(prev, next []assistantwire.ConversationGroup, records Records) (ResidentTransition, error)) (ResidentTransition, error) {
	return ApplyProfileGroupFields(ctx, write, &s.v.ConversationGroups, &s.v.ConversationTagFilters, writeGroups, groups, writeFilters, filters, sync)
}
