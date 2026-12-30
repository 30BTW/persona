package assistant_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/rpc"
)

// heldRows is one conversation's list as the node stores it. change runs one write: it reports the list and whether to store it.
type heldRows func(change func(held []assistantwire.RewindHeld) ([]assistantwire.RewindHeld, bool))

func (rows heldRows) NextHeld(string) (m assistantwire.RewindHeld, ok bool) {
	rows(func(held []assistantwire.RewindHeld) (_ []assistantwire.RewindHeld, named bool) {
		held, named = record.NameHeld(held, uuid.NewString)
		m, ok = record.NextHeld(held)
		return held, named
	})
	return m, ok
}

func (rows heldRows) HeldMessages(string) (all []assistantwire.RewindHeld) {
	rows(func(held []assistantwire.RewindHeld) ([]assistantwire.RewindHeld, bool) {
		all = held
		return held, false
	})
	return all
}

func (rows heldRows) FailedHeld(_ string, id assistantwire.RewindHeldID, started time.Time, reason string, final bool) (over bool) {
	rows(func(held []assistantwire.RewindHeld) (_ []assistantwire.RewindHeld, changed bool) {
		held, changed, over = record.FailHeld(held, id, started, time.Now(), reason, final)
		return held, changed
	})
	return over
}

func (rows heldRows) DropHeld(_ string, id assistantwire.RewindHeldID) {
	rows(func(held []assistantwire.RewindHeld) ([]assistantwire.RewindHeld, bool) {
		return record.DropHeld(held, id)
	})
}

// The write that first added a held message failed, so the manager's list does not have it. Until the list has it as given up,
// nothing goes by that: no message behind it goes in, and the manager is not asked to list it.
func TestAGivenUpMessageMissingFromTheStoreIsNotStored(t *testing.T) {
	ours, its := net.Pipe()
	node, manager := rpc.New("node", ours), rpc.New("manager", its)
	held := []assistantwire.RewindHeld{{ID: "a", Text: "refused"}, {ID: "b", Text: "behind"}}
	var saved atomic.Value // what the store has of them
	saved.Store([]assistantwire.RewindHeld{{ID: "earlier", Text: "refused before", Refused: "gone"}})
	var listed atomic.Int32
	manager.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == assistantwire.NodeHeldRefused {
			listed.Add(1)
			return struct{}{}, nil
		}
		return map[string]any{"sessions": map[string]any{"conversation": map[string]any{"rewind_held": saved.Load()}}}, nil
	}
	go func() { _ = node.Serve(t.Context(), ours) }()
	go func() { _ = manager.Serve(t.Context(), its) }()
	t.Cleanup(func() { _, _ = ours.Close(), its.Close() })

	var in []string
	rows := heldRows(func(change func([]assistantwire.RewindHeld) ([]assistantwire.RewindHeld, bool)) {
		held, _ = change(held)
	})
	try := func() error {
		// A node does not wait for GiveBackHeld.
		return errors.Join(assistant.SendHeld(t.Context(), rows, node, "conversation", func(_ context.Context, m assistantwire.RewindHeld) error {
			if m.ID == "a" {
				return &rpc.Error{Code: "file_unavailable", Message: "the file is gone"}
			}
			in = append(in, m.Text)
			return nil
		}), assistant.GiveBackHeld(t.Context(), rows, node, "conversation"))
	}
	if err := try(); err == nil || len(in) != 0 || listed.Load() != 0 {
		t.Fatalf("not stored: %v, went in %v, listed %d", err, in, listed.Load())
	}
	saved.Store(slices.Clone(held)) // the write came again
	if err := try(); err != nil || len(in) != 1 || listed.Load() != 1 || len(held) != 0 {
		t.Fatalf("stored: %v, went in %v, listed %d, held %+v", err, in, listed.Load(), held)
	}
}

// The manager keeps a newer message for later by what the refusal says.
func TestAMessageBehindAHeldOneIsRefusedAsBusy(t *testing.T) {
	_, err := assistant.BeginBehindHeld(nil, func() error { return errors.New("one is left") }, nil, i18n.Default)
	var refused *rpc.Error
	if !errors.As(err, &refused) || refused.Code != assistantwire.CodeConversationBusy || string(refused.Data) != `{"delivered":"none","reason":"turn","retryable":true}` {
		t.Fatalf("refused with %+v", refused)
	}
}
