// Package larkxdm owns the assistant side of allowlisted one-to-one Lark private-DM guests: selected context,
// independent sessions, draft review, owner confirmation and idempotent delivery. It has no access to owner tools.
//
//persona:layer application
package larkxdm

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	// ReplyTool is the only tool offered to this guest kind.
	ReplyTool = assistantwire.LarkxDMReplyTool
	// GuestKind marks its independent conversation in the assistant guest book.
	GuestKind = "larkx_dm"
	// DecisionCallerKey separates these owner decisions from bot handoffs.
	DecisionCallerKey = "larkx:dm_guest"
)

// Store is the assistant's durable settings store.
type Store interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

// Host is the narrow assistant surface the guest component needs.
type Host interface {
	Store() Store
	MachineID(ctx context.Context) string
	KnowledgeDir() string
	MemoryContents(ctx context.Context, names []string) (map[string]string, error)
	Owner(ctx context.Context) string
	Locale(ctx context.Context) string
	Lang(ctx context.Context) i18n.Lang
	Logf(format string, args ...any)
	// StartGuest starts either an isolated visitor guest (fullSession=false) or an opt-in ordinary Persona
	// conversation (fullSession=true), returning the runtime session id. unrestricted is the turn's one reading of
	// the owner's switch, the value its record keeps; the host does not read the switch again.
	StartGuest(ctx context.Context, machine, id, key, prompt string, tools []string, purpose string, fullSession, unrestricted bool) (string, error)
	SendOnce(ctx context.Context, machine string, params map[string]any) error
	// SessionReusable reports whether a previously bound conversation is still active (not archived, deleted, or
	// confirmed missing on machine). Returning false causes the next visitor turn to start a fresh session.
	SessionReusable(ctx context.Context, machine, session string) bool
	KnowsSession(ctx context.Context, key, requestSession, session string) bool
	Audit(ctx context.Context, action, reason string, turn assistantwire.LarkxDMGuestTurn, session string)
	// SendAnswer delivers one text piece to the visitor. class is SendClassAnswer for the reviewed draft or
	// SendClassHoldNotice for the one-time "held for owner" placeholder; the host maps it to distinct idempotent refs.
	SendAnswer(ctx context.Context, chatID, requestID, text, class string) error
	RaiseDecision(ctx context.Context, req assistantwire.OutsideDecisionRequest) (string, error)
	WithdrawDecision(ctx context.Context, id string) error
	ReviewModel(ctx context.Context, system, question, answer string) (action, reason string, err error)
}

// FullSessionThreadBinder attaches an opt-in full-session guest conversation to its owner channel thread.
type FullSessionThreadBinder interface {
	BindFullSessionThread(ctx context.Context, chatID, rootID, machine, session string) bool
}

// BindOption configures explicit collaborator ports alongside Bind.
type BindOption func(*Service)

// WithWorkspaceHost binds the explicit workspace-research and guest-stop collaborator port.
func WithWorkspaceHost(wh WorkspaceHost) BindOption {
	return func(s *Service) { s.workspace = wh }
}

// WithThreadBinder binds the explicit full-session owner channel thread binder.
func WithThreadBinder(b FullSessionThreadBinder) BindOption {
	return func(s *Service) { s.threadBinder = b }
}

// Service owns the durable request book and optional test model override. The zero value is ready; Bind installs the
// host and any explicit collaborator ports once from the root package's thin wiring.
type Service struct {
	host         Host
	workspace    WorkspaceHost
	threadBinder FullSessionThreadBinder
	once         sync.Once
	policyMu     sync.RWMutex
	book         larkxDMBook
	starts       visitorStarts // the visitors' starts (visitor_starts.go)
	review       func(context.Context, string, string) (reviewDecision, error)
	newID        func() string
	// unrestricted reports the owner's explicit default-off escape for full DM sessions.
	unrestricted func(context.Context) bool
}

// SetUnrestrictedPolicy installs the owner-config policy used by tests and root wiring.
func (s *Service) SetUnrestrictedPolicy(policy func(context.Context) bool) {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	s.unrestricted = policy
}

// Bind installs the ambient assistant host and any explicit collaborator ports. Repeated calls are harmless.
func (s *Service) Bind(h Host, opts ...BindOption) {
	s.once.Do(func() {
		s.host = h
		for _, opt := range opts {
			if opt != nil {
				opt(s)
			}
		}
	})
}

func (s *Service) larkxDMBook() *larkxDMBook { return &s.book }

func (s *Service) nextSessionID() string {
	if s.newID != nil {
		return s.newID()
	}
	return newGuestSessionID()
}
