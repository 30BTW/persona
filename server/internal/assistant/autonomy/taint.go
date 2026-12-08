package autonomy

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type externalDataTurnContextKey struct{}

// WithExternalDataTurnContext marks ctx as executing inside an untrusted external-data turn.
func WithExternalDataTurnContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, externalDataTurnContextKey{}, true)
}

// IsExternalDataTurnContext reports whether ctx was tagged as an untrusted external-data turn.
func IsExternalDataTurnContext(ctx context.Context) bool {
	v, _ := ctx.Value(externalDataTurnContextKey{}).(bool)
	return v
}

type externalDataMark struct {
	machine string
	reason  string
	at      time.Time
}

// MarkExternalDataTurn taints session on machine as currently processing untrusted external content
// until a verified owner turn starts, TurnEnded fires, or ExternalDataTurnTTL elapses.
func (e *Engine) MarkExternalDataTurn(machine, session, reason string, now time.Time) {
	if e == nil {
		return
	}
	session = strings.TrimSpace(session)
	if session == "" {
		return
	}
	if now.IsZero() {
		now = e.nowUTC()
	} else {
		now = now.UTC()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.extDataTurns == nil {
		e.extDataTurns = map[string]externalDataMark{}
	}
	if len(e.extDataTurns) >= maxExternalDataMarks {
		e.pruneExternalDataTurnsLocked(now)
	}
	e.extDataTurns[session] = externalDataMark{
		machine: strings.TrimSpace(machine),
		reason:  strings.TrimSpace(reason),
		at:      now,
	}
}

// ClearExternalDataTurn clears any active external-data-turn taint mark on session.
func (e *Engine) ClearExternalDataTurn(machine, session string) {
	if e == nil {
		return
	}
	session = strings.TrimSpace(session)
	if session == "" {
		return
	}
	machine = strings.TrimSpace(machine)
	e.mu.Lock()
	if m, ok := e.extDataTurns[session]; ok {
		if m.machine == "" || machine == "" || m.machine == machine {
			delete(e.extDataTurns, session)
		}
	}
	e.mu.Unlock()
}

// HasExternalDataTurn reports whether (machine, session) has an active external-data-turn taint mark.
func (e *Engine) HasExternalDataTurn(machine, session string, now time.Time) bool {
	if e == nil {
		return false
	}
	session = strings.TrimSpace(session)
	if session == "" {
		return false
	}
	if now.IsZero() {
		now = e.nowUTC()
	} else {
		now = now.UTC()
	}
	machine = strings.TrimSpace(machine)
	e.mu.Lock()
	defer e.mu.Unlock()
	m, ok := e.extDataTurns[session]
	if !ok {
		return false
	}
	if now.Sub(m.at) > ExternalDataTurnTTL {
		delete(e.extDataTurns, session)
		return false
	}
	if m.machine != "" && machine != "" && m.machine != machine {
		return false
	}
	return true
}

func (e *Engine) pruneExternalDataTurnsLocked(now time.Time) {
	for k, m := range e.extDataTurns {
		if now.Sub(m.at) > ExternalDataTurnTTL {
			delete(e.extDataTurns, k)
		}
	}
	for len(e.extDataTurns) >= maxExternalDataMarks {
		oldestKey := ""
		var oldestAt time.Time
		for k, m := range e.extDataTurns {
			if oldestKey == "" || m.at.Before(oldestAt) || (m.at.Equal(oldestAt) && k < oldestKey) {
				oldestKey, oldestAt = k, m.at
			}
		}
		if oldestKey == "" {
			break
		}
		delete(e.extDataTurns, oldestKey)
	}
}

// DetectExternalDataTurn inspects a dispatched turn's text, MessageSource, and meeting flag to detect
// untrusted external or stranger-originated content injected into a conversation or Agent session.
func DetectExternalDataTurn(text string, source *proto.MessageSource, isMeeting bool) string {
	if isMeeting {
		return "meeting_turn"
	}
	if source != nil {
		if source.Kind == proto.SourceExtension {
			return "extension_event"
		}
		if source.Kind == proto.SourceNotice && strings.EqualFold(strings.TrimSpace(source.Title), "Inbox") {
			return "inbox_notice"
		}
	}
	if strings.Contains(text, "<persona-untrusted-inbox-event>") {
		return "inbox_forward_event"
	}
	if strings.Contains(text, "<persona_inbox_event>") {
		return "external_inbox_event"
	}
	return ""
}

// DetectExternalDataSend inspects a SendParams message for untrusted external-share or inbox-event payloads.
func DetectExternalDataSend(text string, viaMarked bool) string {
	if viaMarked {
		return "external_share_via"
	}
	return DetectExternalDataTurn(text, nil, false)
}
