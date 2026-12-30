package doctor

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// CodexInventory is the live Codex connection facts the assistant inventory observation needs.
type CodexInventory interface {
	Inventory() (thread, turn string, asks int, closed bool)
}

// CodexThreadObserver reads the Codex threads without resuming or joining them.
type CodexThreadObserver interface {
	ObserveUpdateThreads(context.Context) (UpdateCodexObservation, error)
}

// CodexThreadObserverFunc adapts a node-package observation function.
type CodexThreadObserverFunc func(context.Context) (UpdateCodexObservation, error)

func (f CodexThreadObserverFunc) ObserveUpdateThreads(ctx context.Context) (UpdateCodexObservation, error) {
	return f(ctx)
}

// ObserveAssistantInventory verifies that the live assistant thread is the owned main thread and projects its activity.
func ObserveAssistantInventory(ctx context.Context, key string, codex CodexInventory,
	activity func() (busy, compacting bool), alive func() bool, observer CodexThreadObserver) (
	[]nodeclient.UpdateActivity, string, error) {
	id, _, _, closed := codex.Inventory()
	if id == "" || closed {
		return nil, "", errors.New("assistant app-server is starting or disconnected")
	}
	observation, err := observer.ObserveUpdateThreads(ctx)
	if err != nil {
		return nil, "", err
	}
	found := false
	for _, row := range observation.Threads {
		found = found || row.ID == id
	}
	if !found {
		return nil, "", errors.New("owned main thread is absent from its live app-server inventory")
	}
	nowID, turn, pending, ended := codex.Inventory()
	if nowID != id || ended || !alive() {
		return nil, "", errors.New("owned assistant source changed during read")
	}
	busy, compacting := activity()
	rows := []nodeclient.UpdateActivity{}
	for _, row := range observation.Threads {
		item := UpdateCodexActivity(key, row, observation.Revision)
		if row.ID == id {
			item.PendingInteractions += pending
			item.Compacting = compacting
			if busy || turn != "" {
				item.Status = proto.StatusWorking
			}
		}
		rows = append(rows, item)
	}
	revision := UpdateDigest(rows)
	if revision == "" {
		return nil, "", errors.New("owned assistant revision unavailable")
	}
	return rows, revision, nil
}
