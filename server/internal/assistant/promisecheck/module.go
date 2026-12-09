package promisecheck

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sync"

	"github.com/nwverse/persona/server/internal/agentref"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is the assistant-root behaviour this component needs. Eligible applies the saved switch and the main/direction
// scope; LastTurn reads the exact settled exchange; SameTurn refuses a newer turn; QueueReminder admits the advisory
// through the existing durable relay.
type Host interface {
	Eligible(ctx context.Context, machine, session string) bool
	LastTurn(ctx context.Context, machine, session string) (reply string, items []proto.Item, err error)
	SameTurn(now, last proto.Session) bool
	QueueReminder(ctx context.Context, machine, session, text string) error
}

// Module checks settled turns. The zero Module has no dependencies; only NewModule makes one.
type Module struct {
	base platform.Base
	host Host
	ids  func(agentref.Ref) assistantwire.SessionRef
	mu   sync.Mutex
}

var _ seam.Module = (*Module)(nil)

// NewModule is the promise check over base and host, with ids converting the kernel's session reference. Nil
// dependencies are defects.
func NewModule(base platform.Base, host Host, ids func(agentref.Ref) assistantwire.SessionRef) *Module {
	if base == nil || host == nil || ids == nil {
		defect.Raise("promisecheck.NewModule", "the base, host or ids is nil")
	}
	return &Module{base: base, host: host, ids: ids}
}

// Name is the module's kernel name.
func (*Module) Name() seam.ModuleName { return seam.NewModuleName("promise-check") }

// Register takes the settled-turn slot. A zero Module is a defect.
func (m *Module) Register(k seam.Kernel) {
	if m == nil || m.base == nil || m.host == nil || m.ids == nil {
		defect.Raise("promisecheck.Module.Register", "a Module comes from NewModule")
	}
	k.TurnSettled(m.TurnSettled)
}

// TurnSettled runs after the conversation stayed still. The kernel has already excluded meeting side exchanges. It
// runs on its own goroutine so a slow item read cannot delay the other modules' settled hooks.
func (m *Module) TurnSettled(ctx context.Context, ref agentref.Ref) {
	ids := m.ids(ref)
	go m.Check(ctx, ids.MachineID, ids.SessionID)
}

// Check runs the advisory for one settled conversation.
func (m *Module) Check(ctx context.Context, machine, session string) {
	if !m.host.Eligible(ctx, machine, session) {
		return
	}
	last, ok := m.base.Session(ctx, machine, session)
	if !ok || !last.Assistant || last.Archived || last.Starting || last.TurnError != "" ||
		last.Status != proto.StatusDone && last.Status != proto.StatusIdle {
		return
	}
	reply, items, err := m.host.LastTurn(ctx, machine, session)
	if err != nil || promiseActionInTurn(items) {
		return
	}
	promises := untrackedPromises(reply)
	store := m.base.Store()
	if len(promises) == 0 || store == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now, ok := m.base.Session(ctx, machine, session)
	if !ok || now.Starting || now.Status != proto.StatusDone && now.Status != proto.StatusIdle || !m.host.SameTurn(now, last) {
		return
	}
	// Per-conversation fingerprints survive restart and compaction; never store reply text here.
	key := fmt.Sprintf("assistant.promise_check_seen.%x", sha256.Sum256([]byte(machine+"/"+session)))
	seen := map[string]bool{}
	if _, err := store.Setting(ctx, key, &seen); err != nil {
		return
	}
	if seen == nil {
		seen = map[string]bool{}
	}
	var fresh []string
	for _, p := range promises {
		h := fmt.Sprintf("%x", sha256.Sum256([]byte(p)))
		if !seen[h] {
			fresh = append(fresh, h)
		}
	}
	if len(fresh) == 0 {
		return
	}
	// Persist before queuing: a failed enqueue rolls back the receipt for a later retry.
	for _, h := range fresh {
		seen[h] = true
	}
	if err := store.PutSetting(ctx, key, seen); err != nil {
		return
	}
	text := prompts.RenderPromiseCheckReminder(string(m.base.Lang(ctx)))
	if err := m.host.QueueReminder(ctx, machine, session, text); err != nil {
		for _, h := range fresh {
			delete(seen, h)
		}
		_ = store.PutSetting(ctx, key, seen)
		m.base.Logf("promise check reminder: %v", err)
	}
}
