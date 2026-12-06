package assistant

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/conversationtopicsadapt"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	// conversationTopicsContextMaxBytes hard-caps the live <persona-context> topics section in UTF-8 bytes.
	conversationTopicsContextMaxBytes = 1024
	// conversationTopicsRecoveryMaxBytes caps the topics state entry injected only on RecoveryOnly compaction hooks.
	conversationTopicsRecoveryMaxBytes = 512
	// conversationTopicsRecentLimit caps how many recent handed_off/resolved topics may follow needs_action items.
	conversationTopicsRecentLimit = 3
	// Per-field UTF-8 byte caps prevent a single verbose topic from crowding out sibling topics.
	conversationTopicTitleMaxBytes  = 140
	conversationTopicDetailMaxBytes = 100
	// conversationTopicsContextTimeout bounds the fail-open DB read so slow storage never blocks turn feedback.
	conversationTopicsContextTimeout = 500 * time.Millisecond
)

type conversationTopicContextStore interface {
	LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error)
	AssistantConversationTopics(context.Context, db.AssistantConversationTopicKey) (*db.AssistantConversationTopicSnapshot, error)
}

func (s *Service) readPhysicalLogicalConversation(ctx context.Context, st conversationTopicContextStore, machine, session string) (*db.LogicalConversation, error) {
	var found *db.LogicalConversation
	for _, alias := range s.physicalAliases(machine) {
		c, err := st.LogicalConversation(ctx, alias, session)
		if err != nil {
			return nil, err
		}
		if c == nil {
			continue
		}
		if c.Deleted {
			return nil, db.ErrConversationDeleted
		}
		if found != nil && (found.MachineID != c.MachineID || found.SessionID != c.SessionID) {
			return nil, db.ErrConversationEpoch
		}
		found = c
	}
	return found, nil
}

// conversationTopicsForContext loads the current logical conversation's durable topic board strictly within
// (machine, expectedSpace, logicalConversationID). It is read-only, bounded in latency, and fails open on any
// store unavailability or error without fabricating an empty state.
func (s *Service) conversationTopicsForContext(ctx context.Context, machine, session, expectedSpace string) (*db.AssistantConversationTopicSnapshot, string) {
	if machine == "" || !validSessionID(session) || s.isGuest(ctx, machine, session) {
		return nil, ""
	}
	st, ok := s.store().(conversationTopicContextStore)
	if !ok {
		return nil, ""
	}
	readCtx, cancel := context.WithTimeout(ctx, conversationTopicsContextTimeout)
	defer cancel()

	c, err := s.readPhysicalLogicalConversation(readCtx, st, machine, session)
	if errors.Is(err, db.ErrConversationDeleted) || c == nil || c.Deleted {
		return nil, ""
	}
	if err != nil {
		s.logf("assistant: conversation topics lookup skipped for %s: %v", short(session), err)
		return nil, ""
	}
	if space, known := s.logicalConversationSpace(readCtx, c); known && space != expectedSpace {
		return nil, ""
	}
	key, err := conversationtopicsadapt.Key(c.MachineID, expectedSpace, c.SessionID)
	if err != nil {
		return nil, ""
	}
	snap, err := st.AssistantConversationTopics(readCtx, db.AssistantConversationTopicKey{
		MachineID:             key.MachineID,
		Space:                 key.Space,
		LogicalConversationID: key.LogicalConversationID,
	})
	if err != nil {
		s.logf("assistant: conversation topics context unavailable for %s: %v", short(session), err)
		return nil, ""
	}
	if snap == nil {
		return nil, ""
	}
	if snap.Board.LogicalConversationID != c.SessionID || snap.Board.Space != expectedSpace || !s.physicalSameMachine(snap.Board.MachineID, c.MachineID) {
		return nil, ""
	}
	return snap, c.SessionID
}

// conversationTopicsSection renders the current conversation's bounded <persona-context> topics section, or "" when
// the setting is off, no active topics exist or the store is unavailable. Off reads nothing from the topic store.
func (s *Service) conversationTopicsSection(ctx context.Context, machine, session, expectedSpace string) string {
	if !s.conversationTopicsContextOn(ctx) {
		return ""
	}
	snap, _ := s.conversationTopicsForContext(ctx, machine, session, expectedSpace)
	if snap == nil {
		return ""
	}
	return fitConversationTopicsSnapshot(snap, answerLanguage(s.hello(ctx).Locale), conversationTopicsContextMaxBytes)
}

// conversationTopicsRecoverySpace resolves the authoritative space for a RecoveryOnly compaction hook, matching
// Context's space scoping (contextSpace, with a logicalConversationSpace fallback for switched execution segments)
// and failing closed on ambiguous/unknown spaces or tracks with context=none.
func (s *Service) conversationTopicsRecoverySpace(ctx context.Context, p ContextParams) (string, bool) {
	readCtx, cancel := context.WithTimeout(ctx, conversationTopicsContextTimeout)
	defer cancel()

	track, suppressMain, spaceKnown := s.contextSpace(readCtx, p, false)
	if suppressMain {
		return "", false
	}
	if !spaceKnown {
		st, ok := s.store().(conversationTopicContextStore)
		if !ok {
			return "", false
		}
		c, err := s.readPhysicalLogicalConversation(readCtx, st, p.MachineID, p.SessionID)
		if err != nil || c == nil || c.Deleted {
			return "", false
		}
		space, known := s.logicalConversationSpace(readCtx, c)
		if !known {
			return "", false
		}
		track = space
	}
	if track != "" {
		if e, ok := s.trackEntryOf(readCtx, track); ok && e.Config.Context == "none" {
			return "", false
		}
	}
	return track, true
}

// conversationTopicsRecoveryEntry renders a compact [state | conversation/<id>/topics] entry for RecoveryOnly
// mid-turn compaction hooks (where no live <persona-context> snapshot accompanies the hook). Normal post-compaction
// turns receive the live topics section directly via Context and omit this entry to avoid duplication.
func (s *Service) conversationTopicsRecoveryEntry(ctx context.Context, p ContextParams) (prompts.RecoveryEntry, bool) {
	if !s.conversationTopicsContextOn(ctx) || p.MachineID == "" || !validSessionID(p.SessionID) || s.isGuest(ctx, p.MachineID, p.SessionID) || s.isBackgroundSession(ctx, p.SessionID) {
		return prompts.RecoveryEntry{}, false
	}
	expectedSpace, ok := s.conversationTopicsRecoverySpace(ctx, p)
	if !ok {
		return prompts.RecoveryEntry{}, false
	}
	snap, logicalID := s.conversationTopicsForContext(ctx, p.MachineID, p.SessionID, expectedSpace)
	if snap == nil || logicalID == "" {
		return prompts.RecoveryEntry{}, false
	}
	text := fitConversationTopicsSnapshot(snap, answerLanguage(s.hello(ctx).Locale), conversationTopicsRecoveryMaxBytes)
	if text == "" {
		return prompts.RecoveryEntry{}, false
	}
	return prompts.RecoveryEntry{
		Source: "conversation/" + logicalID + "/topics",
		Text:   text,
	}, true
}

func fitConversationTopicsSnapshot(snap *db.AssistantConversationTopicSnapshot, language string, maxBytes int) string {
	if snap == nil || maxBytes <= 0 || len(snap.Topics) == 0 {
		return ""
	}
	var pending, recent []db.AssistantConversationTopicRow
	for _, row := range snap.Topics {
		if row.DeletedAt != nil {
			continue
		}
		if oneLine(strings.TrimSpace(row.Title)) == "" {
			continue
		}
		switch row.Status {
		case "needs_action":
			pending = append(pending, row)
		case "handed_off", "resolved":
			recent = append(recent, row)
		}
	}
	totalLive := len(pending) + len(recent)
	if totalLive == 0 {
		return ""
	}
	slices.SortFunc(pending, func(a, b db.AssistantConversationTopicRow) int {
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	slices.SortFunc(recent, func(a, b db.AssistantConversationTopicRow) int {
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		if a.Status != b.Status {
			if a.Status == "handed_off" {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.ID, b.ID)
	})
	if len(recent) > conversationTopicsRecentLimit {
		recent = recent[:conversationTopicsRecentLimit]
	}

	candidates := make([]prompts.ConversationTopicEntry, 0, len(pending)+len(recent))
	for _, row := range pending {
		candidates = append(candidates, conversationTopicContextEntry(row))
	}
	for _, row := range recent {
		candidates = append(candidates, conversationTopicContextEntry(row))
	}

	out := prompts.ConversationTopicsSnapshot{Language: language}
	for _, cand := range candidates {
		try := out
		try.Entries = append(slices.Clip(out.Entries), cand)
		try.Omitted = totalLive - len(try.Entries)
		if len(prompts.RenderConversationTopicsSnapshot(try)) <= maxBytes {
			out = try
			continue
		}
		if cand.Detail != "" {
			noDetail := cand
			noDetail.Detail = ""
			try.Entries = append(slices.Clip(out.Entries), noDetail)
			if len(prompts.RenderConversationTopicsSnapshot(try)) <= maxBytes {
				out = try
				continue
			}
		}
		if len(out.Entries) == 0 {
			base := cand
			base.Detail = ""
			if clipped, ok := fitFirstConversationTopic(language, base, totalLive-1, maxBytes); ok {
				out.Entries = []prompts.ConversationTopicEntry{clipped}
				out.Omitted = totalLive - 1
			}
		}
		break
	}
	if len(out.Entries) == 0 {
		return ""
	}
	out.Omitted = totalLive - len(out.Entries)
	rendered := prompts.RenderConversationTopicsSnapshot(out)
	if len(rendered) > maxBytes || !utf8.ValidString(rendered) {
		return ""
	}
	return rendered
}

func conversationTopicContextEntry(row db.AssistantConversationTopicRow) prompts.ConversationTopicEntry {
	title := clipUTF8Bytes(oneLine(strings.TrimSpace(row.Title)), conversationTopicTitleMaxBytes)
	detail := ""
	switch row.Status {
	case "resolved":
		if res := oneLine(strings.TrimSpace(row.Resolution)); res != "" {
			detail = clipUTF8Bytes(res, conversationTopicDetailMaxBytes)
		}
	case "handed_off":
		if res := oneLine(strings.TrimSpace(row.Resolution)); res != "" {
			detail = clipUTF8Bytes(res, conversationTopicDetailMaxBytes)
		} else if todoID := oneLine(strings.TrimSpace(row.TodoID)); todoID != "" {
			detail = clipUTF8Bytes(todoID, conversationTopicDetailMaxBytes)
		}
	}
	return prompts.ConversationTopicEntry{
		Status: row.Status,
		Title:  title,
		Detail: detail,
	}
}

func fitFirstConversationTopic(language string, entry prompts.ConversationTopicEntry, omitted, maxBytes int) (prompts.ConversationTopicEntry, bool) {
	if entry.Title == "" || maxBytes <= 0 {
		return prompts.ConversationTopicEntry{}, false
	}
	fits := func(titleBytes int) (string, bool) {
		clipped := clipUTF8Bytes(entry.Title, titleBytes)
		if clipped == "" || clipped == "…" {
			return "", false
		}
		try := prompts.ConversationTopicsSnapshot{
			Language: language,
			Entries:  []prompts.ConversationTopicEntry{{Status: entry.Status, Title: clipped}},
			Omitted:  omitted,
		}
		rendered := prompts.RenderConversationTopicsSnapshot(try)
		return clipped, len(rendered) <= maxBytes && utf8.ValidString(rendered)
	}
	if _, ok := fits(len(entry.Title)); ok {
		return entry, true
	}
	// Find the first byte budget that overflows rendered size, then step back to the largest valid clipped title.
	firstOver := sort.Search(len(entry.Title)+1, func(budget int) bool {
		clipped := clipUTF8Bytes(entry.Title, budget)
		if clipped == "" || clipped == "…" {
			return false
		}
		try := prompts.ConversationTopicsSnapshot{
			Language: language,
			Entries:  []prompts.ConversationTopicEntry{{Status: entry.Status, Title: clipped}},
			Omitted:  omitted,
		}
		return len(prompts.RenderConversationTopicsSnapshot(try)) > maxBytes
	})
	for b := firstOver - 1; b > 0; b-- {
		if clipped, ok := fits(b); ok {
			entry.Title = clipped
			return entry, true
		}
	}
	return prompts.ConversationTopicEntry{}, false
}
