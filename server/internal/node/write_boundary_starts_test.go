package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

func readWriteBoundaryStartsRecord(t *testing.T, dir string) map[string]writeBoundaryStart {
	t.Helper()
	info, err := os.Stat(writeBoundaryStartsPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	if osproc.PosixFileMode && info.Mode().Perm() != 0o600 {
		t.Fatalf("record mode %v, want 0600", info.Mode().Perm())
	}
	starts, ok := readWriteBoundaryStarts(dir)
	if !ok {
		t.Fatal("the record cannot be read back")
	}
	return starts
}

// A conversation's new process started as the main conversation with the write boundary is recorded in the node's
// directory, with its boundary and without writable directories. An Inbox turn, a start that is not the main
// conversation's, and a main start without a policy to go by leave the record as it is; a main start with the boundary
// off under a fetched policy and the manager's word in a cold start forget it. A recorded start is recorded again once
// it is an hour old.
func TestWriteBoundaryStartsRecorded(t *testing.T) {
	n, _ := runtimeNode(t)
	enforced := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, WritableRoots: []string{"/srv/notes"}}
	recorded := func() (writeBoundaryStart, bool) {
		start, ok := readWriteBoundaryStartsRecord(t, n.dir)["conv"]
		return start, ok
	}
	n.recordWriteBoundaryStart("conv", true, false, enforced)
	if got, ok := recorded(); !ok || got.WriteBoundary.Mode != proto.AssistantWriteEnforce || len(got.WriteBoundary.WritableRoots) != 0 {
		t.Fatalf("recorded %+v (%v), want the enforced boundary without its directories", got, ok)
	}
	n.recordWriteBoundaryStart("conv", true, true, proto.AssistantWriteBoundary{}) // an Inbox turn
	if _, ok := recorded(); !ok {
		t.Fatal("an Inbox turn dropped the entry")
	}
	n.recordWriteBoundaryStart("conv", false, false, proto.AssistantWriteBoundary{}) // a start that is not the main one's
	if _, ok := recorded(); !ok {
		t.Fatal("a start that is not the main conversation's dropped the entry")
	}
	n.recordWriteBoundaryStart("conv", true, false, enforced)
	n.recordWriteBoundaryStart("conv", true, false, proto.AssistantWriteBoundary{}) // no policy to go by
	if _, ok := recorded(); !ok {
		t.Fatal("a main start without a policy dropped the entry: no policy is not the boundary off")
	}
	n.mu.Lock()
	n.larkCfgAt = time.Now() // a policy fetched, with the boundary off
	n.mu.Unlock()
	n.recordWriteBoundaryStart("conv", true, false, proto.AssistantWriteBoundary{}) // a main start, boundary off
	if _, ok := recorded(); ok {
		t.Fatal("a main start with the boundary off kept the entry")
	}
	n.recordWriteBoundaryStart("conv", true, false, enforced)
	n.forgetWriteLaunchKept("conv") // a cold start: the manager says it is not the main conversation
	if _, ok := recorded(); ok {
		t.Fatal("the manager's word that it is not the main conversation kept the entry")
	}

	n.recordWriteBoundaryStart("conv", true, false, enforced)
	writeStartsRecords.Lock()
	old := writeStartsRecords.byDir[n.dir]["conv"]
	old.StartedAt = old.StartedAt.Add(-2 * writeBoundaryStartRefresh)
	writeStartsRecords.byDir[n.dir]["conv"] = old
	writeStartsRecords.Unlock()
	n.recordWriteBoundaryStart("conv", true, false, enforced)
	if got, _ := recorded(); time.Since(got.StartedAt) > time.Minute {
		t.Fatalf("a start with the same boundary did not refresh an old entry: %v", got.StartedAt)
	}
}

// A start that fails keeps the evidence: under a current policy with the boundary on, what is kept for a protected
// conversation is brought up to date rather than forgotten. A resident hand-over's kept boundary goes first over the
// one the new Node read from the record.
func TestWriteBoundaryStartsKeptEvidence(t *testing.T) {
	n, hub := runtimeNode(t)
	hub.mu.Lock()
	hub.answer = func(method string, _ json.RawMessage) (any, error, bool) {
		if method == "assistant.lark" {
			return proto.AssistantLark{WriteBoundary: proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}}, nil, true
		}
		return nil, nil, false
	}
	hub.mu.Unlock()
	n.mu.Lock()
	n.writeLaunchKept = map[string]proto.AssistantWriteBoundary{"conv": {Mode: proto.AssistantWriteConfirm}}
	n.mu.Unlock()
	n.launchWritePolicy(context.Background(), "conv", modelExecution{IsMain: true}) // and then the start fails
	n.mu.Lock()
	got, ok := n.writeLaunchKept["conv"]
	n.mu.Unlock()
	if !ok || got.Mode != proto.AssistantWriteEnforce {
		t.Fatalf("after a start under the current policy, kept %+v (%v), want it brought up to date", got, ok)
	}

	after, _ := runtimeNode(t)
	raw, _ := json.Marshal(writeBoundaryStartsRecord{Conversations: map[string]writeBoundaryStart{
		"conv": {WriteBoundary: proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, WritableRoots: []string{"/srv/notes"}}, StartedAt: time.Now()},
	}})
	if err := os.WriteFile(writeBoundaryStartsPath(after.dir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	after.loadWriteBoundaryStarts()
	after.mu.Lock()
	loaded := after.writeLaunchKept["conv"]
	after.mu.Unlock()
	if len(loaded.WritableRoots) != 0 {
		t.Fatalf("the record granted directories: %+v", loaded)
	}
	sandboxed := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, OSSandbox: true}
	k := newAssistantKeeper()
	k.mu.Lock()
	k.writeLaunchKept = map[string]proto.AssistantWriteBoundary{"conv": sandboxed}
	k.mu.Unlock()
	k.adopt(after)
	after.mu.Lock()
	adopted := after.writeLaunchKept["conv"]
	after.mu.Unlock()
	if !adopted.Equal(sandboxed) {
		t.Fatalf("after the hand-over kept %+v, want the connection's own %+v", adopted, sandboxed)
	}
}

// After the node starts afresh, a conversation it started protected is still known as such while the manager cannot
// answer: its replacement starts with the boundary it had, and lost-task recovery and a cold compaction start it as
// the main conversation. One not in the record starts as before.
func TestWriteBoundaryStartsAfterARestart(t *testing.T) {
	n, hub := runtimeNode(t)
	hub.mu.Lock()
	hub.answer = func(method string, _ json.RawMessage) (any, error, bool) {
		if method == "assistant.lark" || method == "assistant.model" {
			return nil, errors.New("the manager cannot answer now"), true
		}
		return nil, nil, false
	}
	hub.mu.Unlock()
	confined := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, OSSandbox: true}
	raw, _ := json.Marshal(writeBoundaryStartsRecord{Conversations: map[string]writeBoundaryStart{"conv": {WriteBoundary: confined, StartedAt: time.Now()}}})
	if err := os.WriteFile(writeBoundaryStartsPath(n.dir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	n.loadWriteBoundaryStarts() // a new Node
	for _, id := range []string{"conv", "other"} {
		n.state.put(id, sessionState{Origin: "", OriginKnown: true}) // the main mark lost, as after a reconnect
	}
	ctx := context.Background()
	main := modelExecution{IsMain: true}
	if got := n.launchWritePolicy(ctx, "conv", main); !got.Equal(confined) {
		t.Fatalf("the replacement starts with %+v, want %+v", got, confined)
	}
	if !n.startsAsMain("conv", false, modelExecution{}, false) {
		t.Fatal("a cold compaction does not start the protected conversation as the main one")
	}
	_, execution, err := n.recoveryExecution(ctx, "conv")
	if err != nil || !execution.IsMain {
		t.Fatalf("lost-task recovery starts it with main=%v (%v), want the main conversation", execution.IsMain, err)
	}
	_, execution, err = n.recoveryExecution(ctx, "other")
	if err != nil || execution.IsMain {
		t.Fatalf("a conversation not in the record recovers with main=%v (%v), want as before", execution.IsMain, err)
	}
	if got := n.launchWritePolicy(ctx, "other", main); !got.IsZero() {
		t.Fatalf("a conversation not in the record starts with %+v", got)
	}
}

// A record that cannot be read names no conversation and is replaced at once by a clean, empty one; the record keeps
// the most recently started conversations only.
func TestWriteBoundaryStartsUnreadableAndBounded(t *testing.T) {
	n, _ := runtimeNode(t)
	if err := os.WriteFile(writeBoundaryStartsPath(n.dir), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.loadWriteBoundaryStarts()
	if n.hasWriteLaunchKept("conv") {
		t.Fatal("an unreadable record named a conversation")
	}
	if starts := readWriteBoundaryStartsRecord(t, n.dir); starts == nil || len(starts) != 0 {
		t.Fatalf("the damaged record was left as it was: %v", starts)
	}
	enforced := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}
	for i := range writeBoundaryStartsLimit + 6 {
		n.noteWriteBoundaryStart(fmt.Sprintf("conv-%02d", i), enforced)
	}
	starts := readWriteBoundaryStartsRecord(t, n.dir)
	if len(starts) != writeBoundaryStartsLimit {
		t.Fatalf("the record keeps %d conversations, want %d", len(starts), writeBoundaryStartsLimit)
	}
	if _, ok := starts[fmt.Sprintf("conv-%02d", writeBoundaryStartsLimit+5)]; !ok {
		t.Fatal("the most recent start was dropped")
	}
}
