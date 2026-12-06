package assistant

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/conversationtopicsadapt"
	"github.com/nwverse/persona/server/internal/assistant/topicsnapshot"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	// conversationTopicsContextMaxBytes hard-caps the live <persona-context> topics section in UTF-8 bytes.
	conversationTopicsContextMaxBytes = 1024
	// conversationTopicsRecoveryMaxBytes caps the topics state entry injected only on RecoveryOnly compaction hooks.
	conversationTopicsRecoveryMaxBytes = 512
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
	return topicsnapshot.Fit(snap, answerLanguage(s.hello(ctx).Locale), conversationTopicsContextMaxBytes)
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
	text := topicsnapshot.Fit(snap, answerLanguage(s.hello(ctx).Locale), conversationTopicsRecoveryMaxBytes)
	if text == "" {
		return prompts.RecoveryEntry{}, false
	}
	return prompts.RecoveryEntry{
		Source: "conversation/" + logicalID + "/topics",
		Text:   text,
	}, true
}
