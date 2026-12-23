package assembly

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// DurableHistoryPorts are the conversation availability, fleet, settings and logical-conversation questions durable
// history asks of the root. The exported alias names an unexported constructor record, keeping the composition API
// explicit without adding an exported-field record to the domain ratchet.
type DurableHistoryPorts = durableHistoryPorts

type durableHistoryPorts struct {
	ConversationAvailable func(ctx context.Context, machine, id string) error
	Eligible              func(ctx context.Context, machine, sid string) bool
	ListedSession         func(ctx context.Context, machine, sid string) (proto.Session, bool)
	ListedSessions        func(ctx context.Context, machine string) ([]proto.Session, bool)
	LogicalConversation   func(ctx context.Context, machine, sid string) (*db.LogicalConversation, error)
	ObserveLogical        func(ctx context.Context, machine, sid, previous, history string, end int, revision int64) error
	PhysicalAliases       func(machine string) []string
	SameMachine           func(a, b string) bool
	Shadows               func(ctx context.Context) func(machine, sid string) bool
	AfterHistorySync      func(ctx context.Context, st durablehistory.PageStore, machine string, c proto.Session)
}

// NewDurableHistory constructs durable history on the root's narrow ports.
func NewDurableHistory(base platform.Base, routes platform.Routes, p DurableHistoryPorts, opts ...durablehistory.Option) *durablehistory.Component {
	return durablehistory.New(durableHistoryHost{Base: base, Routes: routes, durableHistoryPorts: p}, opts...)
}

type durableHistoryHost struct {
	platform.Base
	platform.Routes
	durableHistoryPorts
}

var (
	_ durablehistory.Host = durableHistoryHost{}
	// AfterHistorySync is an optional Host assertion in the component's sweep and delta-sync paths. The old root
	// adapter implemented it, so the assembly adapter keeps it explicit.
	_ interface {
		AfterHistorySync(context.Context, durablehistory.PageStore, string, proto.Session)
	} = durableHistoryHost{}
)

func (h durableHistoryHost) ConversationAvailable(ctx context.Context, machine, id string) error {
	return h.durableHistoryPorts.ConversationAvailable(ctx, machine, id)
}

func (h durableHistoryHost) Eligible(ctx context.Context, machine, sid string) bool {
	return h.durableHistoryPorts.Eligible(ctx, machine, sid)
}

func (h durableHistoryHost) ListedSession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	return h.durableHistoryPorts.ListedSession(ctx, machine, sid)
}

func (h durableHistoryHost) ListedSessions(ctx context.Context, machine string) ([]proto.Session, bool) {
	return h.durableHistoryPorts.ListedSessions(ctx, machine)
}

func (h durableHistoryHost) LogicalConversation(ctx context.Context, machine, sid string) (*db.LogicalConversation, error) {
	return h.durableHistoryPorts.LogicalConversation(ctx, machine, sid)
}

func (h durableHistoryHost) ObserveLogical(ctx context.Context, machine, sid, previous, history string, end int, revision int64) error {
	return h.durableHistoryPorts.ObserveLogical(ctx, machine, sid, previous, history, end, revision)
}

func (h durableHistoryHost) PhysicalAliases(machine string) []string {
	return h.durableHistoryPorts.PhysicalAliases(machine)
}

func (h durableHistoryHost) SameMachine(a, b string) bool {
	return h.durableHistoryPorts.SameMachine(a, b)
}

func (h durableHistoryHost) Shadows(ctx context.Context) func(machine, sid string) bool {
	return h.durableHistoryPorts.Shadows(ctx)
}

func (h durableHistoryHost) AfterHistorySync(ctx context.Context, st durablehistory.PageStore, machine string, c proto.Session) {
	h.durableHistoryPorts.AfterHistorySync(ctx, st, machine, c)
}

// HistoryLoopPorts are the other sweeps the durable-history loop drives and the current logical-index question.
type HistoryLoopPorts = historyLoopPorts

type historyLoopPorts struct {
	Store                func() platform.Store
	LogicalSweep         func(ctx context.Context)
	ConvSwitchWake       func()
	MachineFallbackSweep func(ctx context.Context, now time.Time)
	HasLogicalIndex      func(ctx context.Context) bool
}

// RunHistoryLoop does bounded revision-driven pulls, without a session subscription or a connected UI. It also catches
// up after manager/node reconnects and rollback, and keeps the logical, conversation-switch and machine-fallback
// sweeps on the same cadence as before.
func RunHistoryLoop(ctx context.Context, history *durablehistory.Component, p HistoryLoopPorts) {
	if _, ok := p.Store().(durablehistory.PageStore); !ok {
		return
	}
	history.Wake()
	wake := history.Wakes()
	for {
		p.LogicalSweep(ctx)
		p.ConvSwitchWake()
		p.MachineFallbackSweep(ctx, time.Now())
		if st := history.DB(ctx); st != nil {
			history.Sweep(ctx, st)
		} else if st, ok := p.Store().(durablehistory.PageStore); ok && p.HasLogicalIndex(ctx) {
			syncCtx := context.WithValue(context.WithValue(ctx, histguard.LogicalSourceKey{}, true), histguard.LogicalHistoryOnlyKey{}, true)
			history.Sweep(syncCtx, st)
		}
		timer := time.NewTimer(5 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
		case <-timer.C:
		}
		// Multiple revisions in one burst share a pull, and source reads stay bounded.
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
