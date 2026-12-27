package extmgr

import (
	"context"
	"errors"
	"time"

	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr/memoryhost"
)

func (h *Manager) purgeSignal() chan struct{} {
	h.purgeOnce.Do(func() { h.purgeWake = make(chan struct{}, 1) })
	return h.purgeWake
}

func (h *Manager) wakePurges() {
	select {
	case h.purgeSignal() <- struct{}{}:
	default:
	}
}

func (h *Manager) archivePurgeSelector(source string, inbox bool) assistantwire.PurgeSelector {
	s := assistantwire.PurgeSelector{Source: source, IncludeInbox: inbox}
	if c := h.connectorByID(source); c != nil {
		s.ArchiveSources = h.forgetArchiveSources(c)
	}
	return s
}

// beginConnectorPurge fences the data before the connector's slow switch and
// drain. Replaying a locally settled request does not switch off a connector
// the owner has since explicitly enabled.
func (h *Manager) beginConnectorPurge(ctx context.Context, source string, inbox bool, id assistantwire.PurgeID) (assistantwire.PurgeID, *sourceForgotten, error) {
	st := memorypurge.StoreOf(h.store)
	if st == nil {
		return id, nil, nil
	}
	i, err := memorypurge.Accept(ctx, st, id, h.archivePurgeSelector(source, inbox), nil)
	if err != nil {
		return "", nil, err
	}
	h.wakePurges()
	if i.LocalSettled() {
		result := sourceForgotten{KBForgotten: i.Archive, Inbox: i.Inbox, PurgeID: i.Tombstone.ID, PurgePhase: i.Phase}
		return i.Tombstone.ID, &result, nil
	}
	return i.Tombstone.ID, nil, nil
}

// forgetCoordinated establishes the durable fence before asking either local
// store to delete. The connector's existing cleanup reservation stops new
// collection. The old response counts continue to describe local deletion.
func (h *Manager) forgetCoordinated(ctx context.Context, source string, inbox bool, id assistantwire.PurgeID, totals bool) (sourceForgotten, error) {
	st := memorypurge.StoreOf(h.store)
	if st == nil {
		// In-process embedders without a durable manager store retain the
		// legacy deletion route.
		var out sourceForgotten
		counts, err := h.forgetArchive(ctx, source)
		out.KBForgotten = counts
		if inbox {
			n, inboxErr := h.forgetConnectorInbox(ctx, source)
			out.Inbox = n
			err = errors.Join(err, inboxErr)
		}
		return out, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), kbForgetWait)
	defer cancel()
	h.purgeMu.Lock()
	defer h.purgeMu.Unlock()
	intent, err := memorypurge.Accept(ctx, st, id, h.archivePurgeSelector(source, inbox), nil)
	if err != nil {
		return sourceForgotten{}, err
	}
	defer h.wakePurges()
	return h.resumeConnectorPurge(ctx, st, intent, totals)
}

func (h *Manager) resumeConnectorPurge(ctx context.Context, st memorypurge.Store, intent assistantwire.PurgeIntent, totals bool) (sourceForgotten, error) {
	t := intent.Tombstone
	source := t.Selector.Source
	out := sourceForgotten{PurgeID: t.ID, PurgePhase: intent.Phase}
	if totals {
		out.KBForgotten, out.Inbox = intent.Archive, intent.Inbox
	}
	var err error
	if !intent.ArchiveDone && !h.kbOff() {
		counts, callErr := buswire.Call(ctx, h.kbCaller(), assistantwire.KBForgetMethod, assistantwire.KBForget{
			Source: source, ArchiveSources: t.Selector.ArchiveSources, PurgeID: t.ID,
		})
		out.KBForgotten = counts
		err = errors.Join(err, callErr)
		// A new assistant records its own verified local step. An older
		// one still answers the same bus method, but has no readback yet.
	}
	if !intent.InboxDone {
		n, callErr := h.forgetConnectorInbox(ctx, source)
		out.Inbox = n
		if callErr == nil {
			// Check the durable rows while the source remains stopped.
			if reader, ok := h.store.(interface {
				HasInboxSource(context.Context, string) (bool, error)
			}); ok {
				var remains bool
				remains, callErr = reader.HasInboxSource(ctx, source)
				if callErr == nil && remains {
					callErr = memorypurge.ErrReadback
				}
			}
			if callErr == nil {
				_, callErr = memorypurge.InboxDone(ctx, st, t, n)
			}
		}
		err = errors.Join(err, callErr)
	}
	if t.Selector.IncludeInbox {
		h.avatars.Drop(source)
	}
	if err != nil {
		_ = memorypurge.Failed(ctx, st, t)
	}
	ledger, loadErr := memorypurge.Load(ctx, st)
	if loadErr != nil {
		return out, errors.Join(err, loadErr)
	}
	intent = ledger.Intents[t.ID]
	if intent.LocalSettled() {
		intent, loadErr = memorypurge.ResumeEngines(ctx, st, intent, h.resolvePurgeEngine)
	}
	out.PurgePhase = intent.Phase
	return out, errors.Join(err, loadErr)
}

// Only unfinished connector work needs a retry timer. Startup also covers
// restored ledgers and a crash between acceptance and notification.
func (h *Manager) memoryPurgeLoop(ctx context.Context) {
	st := memorypurge.StoreOf(h.store)
	if st == nil {
		return
	}
	wake := h.purgeSignal()
	for {
		if !h.drQuarantined() {
			h.retryMemoryPurges(ctx, st)
		}
		ledger, err := memorypurge.Load(ctx, st)
		var retry <-chan time.Time
		pending := err != nil
		for _, i := range ledger.Intents {
			if i.Pending() && i.Tombstone.Selector.Artifact == nil {
				pending = true
				break
			}
		}
		if pending {
			retry = time.After(time.Minute)
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-retry:
		}
	}
}

func (h *Manager) retryMemoryPurges(ctx context.Context, st memorypurge.Store) {
	l, err := memorypurge.Load(ctx, st)
	if err != nil {
		return
	}
	for _, intent := range l.Intents {
		if !intent.Pending() || ctx.Err() != nil {
			continue
		}
		t := intent.Tombstone
		if intent.LocalSettled() && h.extensions != nil {
			if cfg := h.extensions.memory.EngineConfig(); cfg != nil {
				for _, b := range memoryhost.Bindings(cfg) {
					if b.ConfirmCleanPurge != string(t.ID) {
						continue
					}
					p := h.extensions.reg.Snapshot(b.Extension)
					if !memoryhost.Matches(b, p) {
						continue
					}
					target := assistantwire.PurgeTarget{Installation: db.ExtensionInstallationScope(p.Record.StorageKey(), p.Record.InstalledAt), Dataset: b.Dataset}
					if intent.Blocks(target) {
						_ = memorypurge.ConfirmClean(ctx, st, t.ID, target)
					}
				}
			}
		}
		if t.Selector.Artifact != nil {
			// The provenance service owns node file cleanup, and no engine holds a copy.
			continue
		}
		finish := func() {}
		if !intent.LocalSettled() {
			// The public deletion path already switched off this source,
			// but a restored snapshot can contain an older switch.
			if builtinNodeHandoff(t.Selector.Source) {
				finish, err = h.startIMessagePurgeRetry(ctx)
				if err != nil {
					continue
				}
			} else if h.connectors.Get(t.Selector.Source) != nil {
				finish, err = h.startConnectorCleanup(ctx, t.Selector.Source, !t.Selector.IncludeInbox)
				if err != nil {
					continue
				}
			}
		}
		h.purgeMu.Lock()
		// The HTTP call may have settled steps since this round's snapshot.
		current, err := memorypurge.Load(ctx, st)
		if err == nil {
			if i, ok := current.Intents[t.ID]; ok && i.Pending() {
				round, cancel := context.WithTimeout(ctx, kbForgetWait)
				_, _ = h.resumeConnectorPurge(round, st, i, false)
				cancel()
			}
		}
		h.purgeMu.Unlock()
		finish()
	}
}
