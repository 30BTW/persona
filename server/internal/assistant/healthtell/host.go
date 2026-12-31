// Package healthtell is Tell Health's host side (docs/assistant/health.md): the claimed Health extension keeps the
// owner's sentences and their order, and asks this package to deliver one (bridge.go). It chooses the conversation, the
// ongoing one, the day's training chat or a new one in the Health space, and sends at most once per key (claimed.go).
// It also keeps those two conversation pointers and the claimed Health tools and cards. It reaches the rest of the
// assistant only through its Host, and the root reaches it only through its exported names.
//
//persona:layer application
package healthtell

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what Tell Health takes from the rest of the assistant: the platform's base, and what it asks of the settings,
// the conversations and the starts in its own words (docs/server/architecture.md "The assistant root package").
// kernel/assembly implements it with narrow root callbacks.
type Host interface {
	platform.Base

	// MachineID is the assistant's computer as the settings name it; "" when none is set.
	MachineID(ctx context.Context) string
	// NoteReportTurn notes that a sentence was just sent into conversation session, so the turn it starts is pushed
	// whatever its length.
	NoteReportTurn(session string)
	// SendText sends text into the conversation ref once, under clientMsgID, as a user turn the owner did not type: not
	// vouched as the owner's and never an approval reply.
	SendText(ctx context.Context, ref assistantwire.SessionRef, text, clientMsgID string) error
	// StartUserSignedIn starts a conversation with the user's words in the background, with Start's protection and
	// naming, in the profile the assistant's conversations have.
	StartUserSignedIn(ctx context.Context, p assistantwire.StartParams) (proto.Session, error)
	// TrainingChatOpen is whether machine's conversation session is still there and is the Health space's.
	TrainingChatOpen(ctx context.Context, machine, session string, ongoing bool) bool
	// UserSpoke notes that the user talks in the conversation ref again.
	UserSpoke(ctx context.Context, ref assistantwire.SessionRef)
}

// Option configures explicit collaborator hooks on a Component.
type Option func(*Component)

// WithHealthDisabled wires the gate reporting whether Health delivery is switched off.
func WithHealthDisabled(fn func() bool) Option {
	return func(c *Component) { c.healthDisabled = fn }
}

// Component is Tell Health on a Host, with the locks of its two conversation pointers.
type Component struct {
	host           Host
	claim          ClaimHost
	healthDisabled func() bool
	preferences    preferenceCache

	// mainChatLock is a one-token semaphore serializing main-chat selection, delivery and adoption. A channel lets
	// waiters stop as soon as their context ends, unlike a blocking Mutex.Lock.
	mainChatLock   chan struct{}
	trainingChatMu sync.Mutex // KeepTrainingChat's read and write of the training chat, one at a time

	// turns binds the tells a running node turn took, from its start report, so its
	// end report can write their execution facts once. Keyed per process and turn.
	turnMu sync.Mutex
	turns  map[nodeTurnKey]turnExecutions
}

// New is Tell Health on h with any explicit collaborator options.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h, mainChatLock: make(chan struct{}, 1), turns: map[nodeTurnKey]turnExecutions{}}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func (c *Component) isHealthDisabled() bool {
	return c.healthDisabled != nil && c.healthDisabled()
}
