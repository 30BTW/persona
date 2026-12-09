package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// User-defined tags of assistant conversations (issue #9719): zero or more short labels per conversation, editable by
// both the user and the assistant. The book follows assistant.archived (conversations.go): the assistant owns the data
// in its settings store, keyed by conversation id, with the machine id and who changed it; the hub only forwards the
// routes. No database table or migration.
const conversationTagsKey = "assistant.conversation_tags"

// conversationTags is one conversation's current tag set and the provenance of its last change.
type conversationTags struct {
	MachineID string    `json:"machine_id"`
	Tags      []string  `json:"tags"`
	At        time.Time `json:"at"`
	By        string    `json:"by"` // user | assistant (titles.go's titleBy*)
}

type conversationTagsBook struct {
	mu     sync.Mutex
	loaded bool
	m      map[string]*conversationTags // by session id
}

// tagsLocked reads the book once; b.mu is held. A failed read leaves it unloaded (nothing is saved over it).
func (s *Service) tagsLocked(ctx context.Context) bool {
	b := &s.tags
	if b.loaded {
		return true
	}
	m := map[string]*conversationTags{}
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, conversationTagsKey, &m); err != nil {
			s.logf("load conversation tags: %v", err)
			return false
		}
	}
	if m == nil {
		m = map[string]*conversationTags{}
	}
	b.m, b.loaded = m, true
	return true
}

// conversationTagsSet returns the tags by conversation id (a copy of each list); false while the book could not be read.
func (s *Service) conversationTagsSet() (map[string][]string, bool) {
	records, ok := s.conversationTagsRecords()
	if !ok {
		return nil, false
	}
	out := make(map[string][]string, len(records))
	for id, t := range records {
		if len(t.Tags) > 0 {
			out[id] = slices.Clone(t.Tags)
		}
	}
	return out, true
}

// conversationTagsRecords snapshots the map under its lock; writers replace records rather than mutating them.
// A publisher may iterate this snapshot after unlocking, including while a later write adds or drops tags.
func (s *Service) conversationTagsRecords() (map[string]*conversationTags, bool) {
	b := &s.tags
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.tagsLocked(context.Background()) {
		return nil, false
	}
	return maps.Clone(b.m), true
}

// setConversationTags replaces conversation id's tags after normalization; by is who asked (user | assistant). It
// reports whether anything changed. A conversation that cannot be read (deleted, unknown) is refused.
func (s *Service) setConversationTags(ctx context.Context, machine, id string, tags []string, by string) (bool, error) {
	if !validSessionID(id) || machine == "" {
		return false, errors.New("invalid conversation id")
	}
	if err := s.conversationAvailable(ctx, machine, id); err != nil {
		return false, err
	}
	normalized, err := convtags.NormalizeTags(tags)
	if err != nil {
		return false, err
	}
	st := s.store()
	if st == nil {
		return false, errors.New("no database")
	}
	groups := s.settings(ctx).ConversationGroups // read before the book's lock
	b := &s.tags
	b.mu.Lock()
	if !s.tagsLocked(ctx) {
		b.mu.Unlock()
		return false, errors.New("conversation tags could not be read")
	}
	cur := b.m[id]
	var prev []string
	if cur != nil {
		prev = cur.Tags
	}
	// a chat is in one group (#25940): every write that tags it keeps one group tag
	if normalized = convtags.OneGroup(prev, normalized, groups); cur != nil && slices.Equal(prev, normalized) {
		b.mu.Unlock()
		return false, nil
	}
	next := &conversationTags{MachineID: machine, Tags: normalized, At: time.Now().UTC(), By: by}
	if len(normalized) == 0 {
		delete(b.m, id) // an empty tag set leaves no record, as one never tagged has none
	} else {
		b.m[id] = next
	}
	if err := st.PutSetting(ctx, conversationTagsKey, b.m); err != nil {
		// Keep memory as the database has it: reload on the next use.
		b.loaded = false
		b.mu.Unlock()
		return false, err
	}
	b.mu.Unlock()
	s.publish(ctx) // the apps get the decorated list with the new tags now; never under the book lock (snapshot re-reads it)
	return true, nil
}

// dropConversationTags deletes a conversation's tag record, used when the conversation itself is deleted
// (conversation_delete.go). A missing record is not an error.
func (s *Service) dropConversationTags(ctx context.Context, id string) error {
	st := s.store()
	if st == nil {
		return errors.New("no database")
	}
	b := &s.tags
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.tagsLocked(ctx) {
		return errors.New("conversation tags could not be read")
	}
	if _, ok := b.m[id]; !ok {
		return nil
	}
	delete(b.m, id)
	if err := st.PutSetting(ctx, conversationTagsKey, b.m); err != nil {
		b.loaded = false
		return err
	}
	return nil
}

// renameConversationTag replaces tag from with to on every conversation carrying it, archived ones too, as one save
// recorded as the user's change (a group's rename, convtags).
func (s *Service) renameConversationTag(ctx context.Context, from, to string) error {
	st := s.store()
	if st == nil {
		return errors.New("no database")
	}
	b := &s.tags
	b.mu.Lock()
	if !s.tagsLocked(ctx) {
		b.mu.Unlock()
		return errors.New("conversation tags could not be read")
	}
	next := maps.Clone(b.m)
	for id, rec := range b.m {
		if tags, ok := convtags.Renamed(rec.Tags, from, to); ok {
			next[id] = &conversationTags{MachineID: rec.MachineID, Tags: tags, At: time.Now().UTC(), By: titleByUser}
		}
	}
	if err := st.PutSetting(ctx, conversationTagsKey, next); err != nil {
		b.loaded = false
		b.mu.Unlock()
		return err
	}
	b.m = next
	b.mu.Unlock()
	s.publish(ctx)
	return nil
}

// tagsHost gives convtags' routes the tag book and the settings. It keeps the Service in a field (#24085).
type tagsHost struct{ s *Service }

func (h tagsHost) ConversationMachine(ctx context.Context, id string) (string, bool) {
	return h.s.directionMachine(ctx, h.s.settings(ctx), id), validSessionID(id)
}

func (h tagsHost) ConversationTags(_ context.Context, id string) ([]string, bool) {
	tags, ok := h.s.conversationTagsSet()
	return tags[id], ok
}

func (h tagsHost) SetConversationTags(ctx context.Context, machine, id string, tags []string) (bool, error) {
	return h.s.setConversationTags(ctx, machine, id, tags, titleByUser)
}

func (h tagsHost) RenameConversationTag(ctx context.Context, from, to string) error {
	return h.s.renameConversationTag(ctx, from, to)
}

func (h tagsHost) Groups(ctx context.Context) []assistantwire.ConversationGroup {
	return h.s.settings(ctx).ConversationGroups
}

func (h tagsHost) UpdateGroups(ctx context.Context, fn func([]assistantwire.ConversationGroup, []string) ([]assistantwire.ConversationGroup, []string, error)) error {
	_, err := h.s.updateSettings(ctx, func(v *Settings) (err error) {
		v.ConversationGroups, v.ConversationTagFilters, err = fn(convtags.Groups(v.ConversationGroups, v.ConversationTagFilters), v.ConversationTagFilters)
		return err
	})
	if err == nil {
		h.s.settingsChanged(ctx)
	}
	return err
}

// toolConversationTagsSet is the conversation_tags_set MCP tool. It reaches accessible conversations across spaces
// (with cross-space mutations confirmed via privacy.Decide), replaces the whole tag set after normalization, and
// records the change as the assistant's.
func (s *Service) toolConversationTagsSet(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var a struct {
		ID   string   `json:"id"`
		Tags []string `json:"tags"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %v", err)
	}
	c, err := s.accessibleConversation(ctx, self, strings.TrimSpace(a.ID))
	if err != nil {
		return "", err
	}
	// Validate before writing so an over-long or too-many call changes nothing; setConversationTags normalizes again
	// (the same rules the PUT route and the web app go through).
	normalized, err := convtags.NormalizeTags(a.Tags)
	if err != nil {
		return "", err
	}
	name := conversationName(c, s.settings(ctx).Main)
	// the tags it will carry (setConversationTags keeps one group tag), so what is confirmed and told is what is saved
	book, _ := s.conversationTagsSet()
	kept, oneGroup := convtags.OneGroup(book[c.SessionID], normalized, s.settings(ctx).ConversationGroups), ""
	if len(kept) < len(normalized) {
		oneGroup = " A conversation is in one group at a time, so it keeps only the group it moves to: " + convtags.GroupOf(kept, s.settings(ctx).ConversationGroups) + "."
	}
	normalized = kept
	if err := s.confirmCrossSpaceMutation(ctx, self, c, "conversation_tags_set", strings.Join(normalized, ", "), "tag "+name, args, "nothing changed"); err != nil {
		return "", err
	}
	changed, err := s.setConversationTags(ctx, c.MachineID, c.SessionID, normalized, titleByAssistant)
	if err != nil {
		return "", err
	}
	switch {
	case len(normalized) == 0:
		if changed {
			// i18n-ignore: MCP tool output for the model; 「」 quotes conversation names like the neighboring conversation tools
			return fmt.Sprintf("Cleared every tag of 「%s」.", name), nil
		}
		// i18n-ignore: MCP tool output for the model; 「」 quotes conversation names like the neighboring conversation tools
		return fmt.Sprintf("「%s」 has no tags already.", name), nil
	case !changed:
		// i18n-ignore: MCP tool output for the model; 「」 quotes conversation names like the neighboring conversation tools
		return fmt.Sprintf("「%s」 already carries exactly these tags: %s.%s", name, strings.Join(normalized, ", "), oneGroup), nil
	case c.SessionID == self:
		return fmt.Sprintf("Tagged this conversation with: %s.%s", strings.Join(normalized, ", "), oneGroup), nil
	default:
		// i18n-ignore: MCP tool output for the model; 「」 quotes conversation names like the neighboring conversation tools
		return fmt.Sprintf("Set the tags of 「%s」 (%s) to: %s.%s", name, c.SessionID, strings.Join(normalized, ", "), oneGroup), nil
	}
}
