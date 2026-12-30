package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/nodekit"
)

func TestPortMoveThenSend(t *testing.T) {
	for _, lost := range []string{"", "turn/steer"} {
		t.Run("lost="+lost, func(t *testing.T) {
			w := &pendingQueue{codexWire: *pairWire(), lost: lost}
			call := func(ctx context.Context, m string, p json.RawMessage, out any) error {
				if m == "thread/queue/delete" && strings.Contains(string(p), "id-a") {
					return context.DeadlineExceeded
				}
				return w.rpc(ctx, m, p, out)
			}
			if refusalCode(w.editPair(t, call, 1, 0)) != "queue_edit_in_doubt" {
				t.Fatal("setup")
			}
			w.refreshPair(t, w.denyDeletes)
			if before := ListedCodexQueueTexts(w.entries); !slices.Equal(before, []string{"A", "B", "A"}) || len(w.recovery.moves) != 1 {
				t.Fatalf("before=%v", before)
			}
			err := CodexSendNow(t.Context(), w.rpc, w)
			if lost != "" {
				wantPendingDelivery(t, err)
			} else if err != nil {
				t.Fatal(err)
			}
			w.refreshPair(t, w.rpc)
			left := ListedCodexQueueTexts(w.entries)
			want := []string{"B"}
			if lost != "" {
				want = append(want, "A")
				wantPendingDelivery(t, CodexSendNow(t.Context(), w.rpc, w))
				if !w.unknown || w.pending != "again-2" || !codexQueueHasID(w.entries, w.pending) {
					t.Fatalf("pending=%q left=%v", w.pending, w.entries)
				}
			}
			if !slices.Equal(left, want) || !slices.Equal(w.steers, []string{"A"}) || len(w.recovery.moves) != 0 {
				t.Fatalf("steered=%v left=%v pending=%q pairs=%d", w.steers, left, w.pending, len(w.recovery.moves))
			}
		})
	}
}

// The two rows share a payload but have independent submission IDs.
func unresolvedSendQueue(target uint8) *pendingQueue {
	w := &pendingQueue{codexWire: *pairWire()}
	copy := NewCodexQueueEntry("copy-a", "replacement", w.entries[0].Inputs())
	w.entries = append(w.entries, copy)
	w.recovery.Track(&QueueMove{thread: "thread", original: "id-a", copyID: "copy-a", client: "replacement", target: target})
	return w
}

func TestCodexSendNowMoveCopyHead(t *testing.T) {
	for _, target := range []uint8{removeOriginal, removeCopy, rollbackMove} {
		w := unresolvedSendQueue(target)
		w.entries[0], w.entries[2] = w.entries[2], w.entries[0]
		if err := CodexSendNow(t.Context(), w.rpc, w); err != nil {
			t.Fatal(err)
		}
		w.refreshPair(t, w.rpc)
		if !slices.Equal(w.steers, []string{"A"}) || !slices.Equal(wireTags(w.entries), []string{"b"}) || len(w.recovery.moves) != 0 {
			t.Fatalf("target=%d steers=%v left=%v", target, w.steers, w.entries)
		}
	}
}

func TestCodexSendNowMoveRejected(t *testing.T) {
	for _, target := range []uint8{removeOriginal, removeCopy} {
		w := unresolvedSendQueue(target)
		rejected := &nodekit.CodexError{Message: "turn ended"}
		call := func(ctx context.Context, m string, p json.RawMessage, out any) error {
			if m == "turn/steer" {
				return rejected
			}
			return w.rpc(ctx, m, p, out)
		}
		if err := CodexSendNow(t.Context(), call, w); err != rejected {
			t.Fatal(err)
		}
		w.refreshPair(t, w.rpc)
		want := "ab"
		if target == removeOriginal {
			want = "ba"
		}
		if strings.Join(wireTags(w.entries), "") != want || w.pending != "" || len(w.recovery.moves) != 0 {
			t.Fatalf("pending=%s left=%v", w.pending, w.entries)
		}
	}
}

func TestCodexSendNowUnrelatedMove(t *testing.T) {
	w := unresolvedSendQueue(removeOriginal)
	w.entries = append([]CodexQueueEntry{wireEntry("c", "A")}, w.entries...)
	if err := CodexSendNow(t.Context(), w.rpc, w); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.steers, []string{"A"}) || strings.Join(wireTags(w.entries), "") != "aba" || len(w.recovery.moves) != 1 || len(w.writes) != 1 {
		t.Fatalf("steers=%v left=%v writes=%v", w.steers, w.entries, w.writes)
	}
}

func TestCodexSendNowMoveCleanupUnconfirmed(t *testing.T) {
	for _, lost := range []string{"delete", "read", "consumed"} {
		w := unresolvedSendQueue(removeOriginal)
		call := func(ctx context.Context, m string, p json.RawMessage, out any) error {
			if m == "thread/queue/delete" && lost == "delete" {
				return context.DeadlineExceeded
			}
			if m == "thread/queue/list" && len(w.writes) > 0 {
				if lost == "read" {
					return context.DeadlineExceeded
				}
				w.entries = w.entries[:1]
			}
			return w.rpc(ctx, m, p, out)
		}
		if err := CodexSendNow(t.Context(), call, w); refusalCode(err) != "queue_edit_in_doubt" || len(w.steers) != 0 {
			t.Fatalf("%s: err=%v steers=%v", lost, err, w.steers)
		}
		w.refreshPair(t, w.rpc)
		want := "ba"
		if lost == "consumed" {
			want = "b"
		}
		if strings.Join(wireTags(w.entries), "") != want {
			t.Fatalf("%s: left=%v", lost, w.entries)
		}
	}
}

func TestCodexSendNowMoveLostFinalDelete(t *testing.T) {
	w := unresolvedSendQueue(removeOriginal)
	call := func(ctx context.Context, m string, p json.RawMessage, out any) error {
		if m == "thread/queue/delete" && strings.Contains(string(p), "copy-a") {
			return context.DeadlineExceeded
		}
		return w.rpc(ctx, m, p, out)
	}
	wantPendingDelivery(t, CodexSendNow(t.Context(), call, w))
	w.refreshPair(t, w.rpc)
	if w.pending != "copy-a" || w.unknown || !codexQueueHasID(w.entries, w.pending) {
		t.Fatalf("pending=%s left=%v", w.pending, w.entries)
	}
	if err := CodexSendNow(t.Context(), w.rpc, w); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.steers, []string{"A"}) || strings.Join(wireTags(w.entries), "") != "b" || w.pending != "" {
		t.Fatalf("steers=%v pending=%s left=%v", w.steers, w.pending, w.entries)
	}
}
