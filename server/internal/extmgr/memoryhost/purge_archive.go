package memoryhost

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/memoryrpc"
	"github.com/nwverse/persona/server/internal/kbwire"
)

type archiveMemoryPurge struct {
	manager *Service
	grant   retainGrant
}

func (a archiveMemoryPurge) Purge(ctx context.Context, t assistantwire.PurgeTombstone, target assistantwire.PurgeTarget) (assistantwire.PurgeReceipt, error) {
	matched, remaining, err := a.run(ctx, t, target, false)
	return assistantwire.PurgeReceipt{Target: target, ID: t.ID, Epoch: t.Epoch, Matched: matched, Removed: matched - remaining,
		Pending: remaining, Operation: "archive-purge-" + retainIdentity(string(t.ID), target.Installation, target.Dataset)}, err
}

func (a archiveMemoryPurge) Readback(ctx context.Context, t assistantwire.PurgeTombstone, target assistantwire.PurgeTarget) (assistantwire.PurgeReadback, error) {
	_, remaining, err := a.run(ctx, t, target, true)
	return assistantwire.PurgeReadback{Target: target, ID: t.ID, Epoch: t.Epoch, Checkpoint: t.Epoch, Remaining: remaining}, err
}

func (a archiveMemoryPurge) run(ctx context.Context, t assistantwire.PurgeTombstone, target assistantwire.PurgeTarget, readback bool) (int, int, error) {
	h, grant := a.manager, a.grant
	if grant.target != target {
		return 0, 0, memorypurge.ErrConflict
	}
	l, err := memorypurge.Load(ctx, memorypurge.StoreOf(h.store))
	if err != nil {
		return 0, 0, err
	}
	i, found := l.Intents[t.ID]
	if !found || i.Tombstone.Epoch != t.Epoch || !i.LocalSettled() {
		return 0, 0, memorypurge.ErrReadback
	}
	if i.ArchiveScope == nil {
		return 0, 0, memorypurge.ErrReadback
	}
	docs, err := a.documents(ctx, i.ArchiveScope.Chats)
	if err != nil || len(docs) == 0 {
		return 0, 0, err
	}
	return a.runDocuments(ctx, t, docs, readback)
}

func (a archiveMemoryPurge) documents(ctx context.Context, chats []kbwire.RetainPurgeChat) ([]memoryRetainSourceRef, error) {
	if len(chats) == 0 {
		return nil, nil
	}
	store, ok := a.manager.store.(interface {
		KBRetainPurgeCandidates(context.Context, kbwire.EventConsumer, []string) ([]kbwire.RetainPurgeCandidate, error)
	})
	if !ok {
		return nil, memorypurge.ErrUnavailable
	}
	ids := make([]string, 0, len(chats))
	selected := make(map[kbwire.RetainPurgeChat]bool)
	for _, chat := range chats {
		ids = append(ids, string(chat.ChatID))
		selected[chat] = true
		if chat.SourceEpoch == "" {
			chat.SourceEpoch = "summary"
		}
		chat.SourceID = kbwire.SourceID("chat:" + string(chat.ChatID))
		selected[chat] = true
	}
	candidates, err := store.KBRetainPurgeCandidates(ctx, a.grant.consumer, ids)
	if err != nil {
		return nil, err
	}
	docs := make([]memoryRetainSourceRef, 0, len(candidates))
	for _, c := range candidates {
		if selected[c.RetainPurgeChat] {
			docs = append(docs, retainSourceCoordinate(c.StreamID, c.SourceID, c.SourceEpoch, c.Day, c.Revision))
		}
	}
	return docs, nil
}

func (a archiveMemoryPurge) runDocuments(ctx context.Context, t assistantwire.PurgeTombstone, docs []memoryRetainSourceRef, readback bool) (int, int, error) {
	ps, b := a.manager.sources, a.grant.binding
	hp := ps.lookup(b.Extension)
	if !memoryRuntimeEpoch(hp, a.grant.epoch) {
		return 0, 0, ErrSourceChanged
	}
	caller, gen, _, err := ps.tracker.processCaller(hp, b.Extension, ctx)
	if err != nil {
		return 0, 0, err
	}
	current := func() bool {
		return !a.manager.member() && ps.tracker.EngineConfig() == a.grant.config && ps.memorySourceCurrent(b.Extension, hp, a.grant.epoch, gen)
	}
	// Bound each RPC independently so an installed engine can resume pending work.
	ctx = host.WithCallTimeout(ctx, 30*time.Second)
	rpc := fencedMemoryCaller{caller, current}
	for n, doc := range docs {
		op := "forget-" + retainIdentity(string(t.ID), doc.ID, doc.Segment)
		req := ext.MemoryForgetParams{Space: "main", Contribution: b.Contribution, ContractVersion: ContractVersion, OwnerID: string(b.OwnerID), SpaceID: "main", DatasetID: b.Dataset, PurgeID: op, Source: doc, Scope: memoryRetainScope{Kind: "global", ID: "main"}, Visibility: kbwire.RetainArchiveVisibility, Readback: readback}
		var raw json.RawMessage
		if err := rpc.Call(ctx, ext.MemoryForgetMethod, req, &raw); err != nil {
			return len(docs), len(docs) - n, err
		}
		var result ext.MemoryForgetResult
		if len(raw) > memoryrpc.MaxResponseBytes || memoryrpc.DecodeObject(raw, &result) != nil || result.ID != op || result.Remaining == nil || *result.Remaining < 0 {
			return len(docs), len(docs) - n, ErrMemoryResponseInvalid
		}
		if *result.Remaining != 0 {
			return len(docs), len(docs) - n, nil
		}
	}
	if !current() {
		return 0, 0, ErrSourceChanged
	}
	return len(docs), 0, nil
}

// resolvePurgeEngine only admits the granted archive writer for its exact live
// installation and dataset. Legacy memory_sources has no receipt or readback.
func (h *Service) ResolvePurgeEngine(target assistantwire.PurgeTarget) memorypurge.Engine {
	grant, ok := h.retainGrant()
	if !ok || grant.target != target {
		return nil
	}
	return archiveMemoryPurge{manager: h, grant: grant}
}
