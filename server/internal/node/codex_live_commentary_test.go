//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/rpc"
)

type capturedDelta struct {
	SessionID string `json:"session_id"`
	Text      string `json:"text"`
	ItemID    string `json:"item_id"`
}

func captureNodeDeltas(t *testing.T, n *Node) (count func() int, all func() []capturedDelta, last func() capturedDelta) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	peer := rpc.New("n", n2hW)
	n.peer = peer
	hub := rpc.New("h", h2nW)
	var mu sync.Mutex
	var deltas []capturedDelta
	hub.OnEvent = func(event string, params json.RawMessage) {
		if event != "session.delta" {
			return
		}
		var d capturedDelta
		if json.Unmarshal(params, &d) == nil {
			mu.Lock()
			deltas = append(deltas, d)
			mu.Unlock()
		}
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = peer.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = n2hW.Close(); _ = h2nW.Close() })
	count = func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(deltas)
	}
	all = func() []capturedDelta {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(deltas)
	}
	last = func() capturedDelta {
		mu.Lock()
		defer mu.Unlock()
		if len(deltas) == 0 {
			return capturedDelta{}
		}
		return deltas[len(deltas)-1]
	}
	return count, all, last
}

func TestCodexRemoteCommentaryClearedOnToolStartAndAllowsIdenticalFollowUp(t *testing.T) {
	n := remoteTestNode(t)
	deltaCount, allDeltas, lastDelta := captureNodeDeltas(t, n)
	home := t.TempDir()
	writeRollout(t, home, remoteRaw, t.TempDir(), time.Now(), time.Now(),
		`{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"`+remoteRaw+`","cwd":"/work"}}`,
		event("task_started"),
	)
	rollout := rolloutPath(home, remoteRaw)
	publicID := n.registerCodex(home, remoteRaw, rollout)
	c := &codexRemote{n: n, ready: true, threads: map[string]remoteThread{
		remoteRaw: {id: remoteRaw, publicID: publicID, files: map[string][]string{}},
	}}
	t.Cleanup(c.refreshWG.Wait)

	send := func(method string, params map[string]any) {
		t.Helper()
		params["threadId"] = remoteRaw
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		c.message(agentexec.CodexMessage{Method: method, Params: agentexec.CodexPayload(raw)})
	}

	const commentary = "Checking the logs and running the test suite."
	send("turn/started", map[string]any{"turn": map[string]any{"id": "turn-1", "status": "inProgress"}})
	send("item/started", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "m1", "type": "agentMessage"}})
	send("item/agentMessage/delta", map[string]any{"turnId": "turn-1", "itemId": "m1", "delta": "Checking the logs"})

	// Pre-completion assertions: liveStreaming is active, item_id is m1, and watchFor replays with item_id.
	if th := threadOf(c, remoteRaw); !th.liveStreaming || th.partial != "Checking the logs" || th.liveItemID != "m1" {
		t.Fatalf("pre-completion state = %+v", th)
	}
	if text, itemID := n.execution().Output().DeltaWithItem(publicID); text != "Checking the logs" || itemID != "m1" {
		t.Fatalf("pre-completion DeltaWithItem = (%q, %q), want (%q, %q)", text, itemID, "Checking the logs", "m1")
	}
	waitFor(t, "pre-completion streaming delta with item_id", func() bool {
		d := lastDelta()
		return d.Text == "Checking the logs" && d.ItemID == "m1"
	})

	// Complete commentary message m1.
	send("item/completed", map[string]any{"turnId": "turn-1", "item": map[string]any{
		"id": "m1", "type": "agentMessage", "phase": "commentary", "text": commentary,
	}})
	if th := threadOf(c, remoteRaw); th.liveStreaming || th.partial != commentary || th.liveItemID != "m1" {
		t.Fatalf("post-completion state = %+v", th)
	}
	if text, itemID := n.execution().Output().DeltaWithItem(publicID); text != commentary || itemID != "m1" {
		t.Fatalf("post-completion DeltaWithItem = (%q, %q), want (%q, %q)", text, itemID, commentary, "m1")
	}
	waitFor(t, "commentary completion delta sent with item_id", func() bool {
		d := lastDelta()
		return d.Text == commentary && d.ItemID == "m1"
	})

	beforeTool := deltaCount()
	// Tool #1 starts: completed commentary must be cleared from t.partial, Output.RememberDelta, and hub subscribers.
	send("item/started", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "cmd-1", "type": "commandExecution"}})
	if th := threadOf(c, remoteRaw); th.partial != "" || th.liveItemID != "" || th.buffer != nil || th.liveStreaming {
		t.Fatalf("stale commentary survived commandExecution item/started: %+v", th)
	}
	if text, itemID := n.execution().Output().DeltaWithItem(publicID); text != "" || itemID != "" {
		t.Fatalf("DeltaWithItem still populated after tool start: (%q, %q)", text, itemID)
	}
	waitFor(t, "empty delta clears live slot on tool start", func() bool {
		d := lastDelta()
		return deltaCount() > beforeTool && d.Text == "" && d.ItemID == ""
	})

	afterClear := deltaCount()
	// Consecutive tool calls (#1 complete, #2 fileChange, #3 mcpToolCall) keep live text empty without re-emitting.
	send("item/completed", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "cmd-1", "type": "commandExecution"}})
	send("item/started", map[string]any{"turnId": "turn-1", "item": map[string]any{
		"id": "fc-2", "type": "fileChange", "changes": []map[string]string{{"path": "/work/a.go"}},
	}})
	send("item/completed", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "fc-2", "type": "fileChange"}})
	send("item/started", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "mcp-3", "type": "mcpToolCall"}})
	send("item/completed", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "mcp-3", "type": "mcpToolCall"}})

	if text, itemID := n.execution().Output().DeltaWithItem(publicID); text != "" || itemID != "" {
		t.Fatalf("DeltaWithItem non-empty during multi-tool sequence: (%q, %q)", text, itemID)
	}

	// A new subscriber watching the running session must not receive the stale commentary replay.
	if err := n.watch(publicID, 0); err != nil {
		t.Fatalf("watch: %v", err)
	}
	t.Cleanup(func() { n.unwatch(publicID) })

	// A genuinely new agentMessage (m2) after the tools with the exact same text must stream with item_id "m2".
	// Flush the RPC pipe via item/started (which emits "") and verify no stale commentary preceded it.
	send("item/started", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "m2", "type": "agentMessage"}})
	waitFor(t, "follow-up item/started flushed pipe", func() bool { return deltaCount() > afterClear })
	between := allDeltas()[afterClear:]
	if len(between) != 1 || between[0].Text != "" || between[0].ItemID != "" {
		t.Fatalf("unexpected delta(s) emitted during multi-tool run / new watch: %+v", between)
	}

	beforeFollowUp := deltaCount()
	send("item/agentMessage/delta", map[string]any{"turnId": "turn-1", "itemId": "m2", "delta": commentary})
	send("item/completed", map[string]any{"turnId": "turn-1", "item": map[string]any{
		"id": "m2", "type": "agentMessage", "phase": "final_answer", "text": commentary,
	}})
	if text, itemID := n.execution().Output().DeltaWithItem(publicID); text != commentary || itemID != "m2" {
		t.Fatalf("DeltaWithItem after identical follow-up = (%q, %q), want (%q, %q)", text, itemID, commentary, "m2")
	}
	waitFor(t, "identical follow-up delta emitted with new item_id", func() bool {
		d := lastDelta()
		return deltaCount() > beforeFollowUp && d.Text == commentary && d.ItemID == "m2"
	})

	// Plan items must never emit an item_id.
	beforePlan := deltaCount()
	send("item/started", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "plan-1", "type": "plan"}})
	send("item/completed", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "plan-1", "type": "plan", "text": "Step A"}})
	waitFor(t, "plan completion emitted without item_id", func() bool {
		d := lastDelta()
		return deltaCount() > beforePlan && d.Text == "Step A" && d.ItemID == ""
	})
	if text, itemID := n.execution().Output().DeltaWithItem(publicID); text != "Step A" || itemID != "" {
		t.Fatalf("plan DeltaWithItem = (%q, %q), want (%q, %q)", text, itemID, "Step A", "")
	}

	beforeDone := deltaCount()
	send("turn/completed", map[string]any{"turn": map[string]any{"id": "turn-1", "status": "completed"}})
	if th := threadOf(c, remoteRaw); th.partial != "" || th.liveItemID != "" || th.liveStreaming {
		t.Fatalf("state after turn/completed = %+v", th)
	}
	waitFor(t, "turn/completed clears final live delta", func() bool {
		d := lastDelta()
		return deltaCount() > beforeDone && d.Text == "" && d.ItemID == ""
	})
}

func TestCodexRemoteLiveClearAndInterleavedTurnItemValidation(t *testing.T) {
	n := remoteTestNode(t)
	_, _, lastDelta := captureNodeDeltas(t, n)
	c := &codexRemote{n: n, ready: true, threads: map[string]remoteThread{
		remoteRaw: {id: remoteRaw, publicID: remoteRaw, turn: "turn-2", ended: "turn-1", files: map[string][]string{}},
	}}
	t.Cleanup(c.refreshWG.Wait)

	send := func(method string, params map[string]any) {
		t.Helper()
		params["threadId"] = remoteRaw
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		c.message(agentexec.CodexMessage{Method: method, Params: agentexec.CodexPayload(raw)})
	}

	// 1. Reasoning started after a completed commentary clears the stale commentary.
	send("item/completed", map[string]any{"turnId": "turn-2", "item": map[string]any{
		"id": "m1", "type": "agentMessage", "phase": "commentary", "text": "Step one.",
	}})
	waitFor(t, "commentary emitted", func() bool { d := lastDelta(); return d.Text == "Step one." && d.ItemID == "m1" })
	send("item/started", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "r1", "type": "reasoning"}})
	if th := threadOf(c, remoteRaw); th.partial != "" || th.liveItemID != "" {
		t.Fatalf("reasoning item/started left stale partial: %+v", th)
	}
	waitFor(t, "reasoning item/started emitted clear", func() bool { return lastDelta().Text == "" })

	// 2. Actively streaming agentMessage (m2) must NOT be clobbered by interleaved non-message
	// item/started, item/completed, subAgentActivity, stale itemId, or stale turnId events.
	send("item/started", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "m2", "type": "agentMessage"}})
	send("item/agentMessage/delta", map[string]any{"turnId": "turn-2", "itemId": "m2", "delta": "Actively streaming"})
	send("item/started", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "cmd-interleaved", "type": "commandExecution"}})
	send("item/started", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "sub-1", "type": "subAgentActivity"}})
	send("item/completed", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "bg-1", "type": "commandExecution"}})
	send("item/agentMessage/delta", map[string]any{"turnId": "turn-2", "itemId": "m1", "delta": "STALE_DELTA"})
	send("item/completed", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "m1", "type": "agentMessage", "text": "STALE_COMPLETED"}})
	send("item/started", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "m-old", "type": "agentMessage"}})
	send("item/completed", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "m-old", "type": "agentMessage", "text": "OLD_TURN"}})
	if th := threadOf(c, remoteRaw); !th.liveStreaming || th.partial != "Actively streaming" || th.liveItemID != "m2" || th.buffer == nil {
		t.Fatalf("active stream clobbered by interleaved/stale events: %+v", th)
	}

	// 3. After m2 completes, a stale-turn tool start must not clear it, while an active-turn tool
	// item/completed (with missed item/started) safely clears it.
	send("item/completed", map[string]any{"turnId": "turn-2", "item": map[string]any{
		"id": "m2", "type": "agentMessage", "phase": "commentary", "text": "Actively streaming done.",
	}})
	waitFor(t, "completed commentary emitted", func() bool { d := lastDelta(); return d.Text == "Actively streaming done." && d.ItemID == "m2" })

	send("item/started", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "cmd-old-turn", "type": "commandExecution"}})
	if th := threadOf(c, remoteRaw); th.partial != "Actively streaming done." || th.liveItemID != "m2" {
		t.Fatalf("stale-turn tool start cleared active-turn commentary: %+v", th)
	}

	send("item/completed", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "cmd-missed", "type": "commandExecution"}})
	if th := threadOf(c, remoteRaw); th.partial != "" || th.liveItemID != "" {
		t.Fatalf("missed-start tool completion left stale partial: %+v", th)
	}
	if text, itemID := n.execution().Output().DeltaWithItem(remoteRaw); text != "" || itemID != "" {
		t.Fatalf("missed-start tool completion left stale DeltaWithItem: (%q, %q)", text, itemID)
	}
	waitFor(t, "missed-start tool completion emitted clear", func() bool { return lastDelta().Text == "" })

	// 4. Late delta for already-completed & cleared m2 must NOT resurrect m2.
	send("item/agentMessage/delta", map[string]any{"turnId": "turn-2", "itemId": "m2", "delta": "RESURRECT"})
	if th := threadOf(c, remoteRaw); th.partial != "" || th.liveItemID != "" {
		t.Fatalf("late delta resurrected completed item m2: %+v", th)
	}

	// 5. Same-turn late tool completion for a tool started BEFORE a completed final_answer (or commentary)
	// must NOT clear that completed message.
	send("item/started", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "cmd-before-final", "type": "commandExecution"}})
	send("item/completed", map[string]any{"turnId": "turn-2", "item": map[string]any{
		"id": "m-final", "type": "agentMessage", "phase": "final_answer", "text": "Done.",
	}})
	waitFor(t, "final_answer emitted", func() bool { d := lastDelta(); return d.Text == "Done." && d.ItemID == "m-final" })
	send("item/completed", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "cmd-before-final", "type": "commandExecution"}})
	send("item/started", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "cmd-after-final", "type": "commandExecution"}})
	if th := threadOf(c, remoteRaw); th.partial != "Done." || th.liveItemID != "m-final" || th.livePhase != "final_answer" {
		t.Fatalf("same-turn tool event cleared final_answer: %+v", th)
	}
	if text, itemID := n.execution().Output().DeltaWithItem(remoteRaw); text != "Done." || itemID != "m-final" {
		t.Fatalf("DeltaWithItem lost final_answer after late tool event: (%q, %q)", text, itemID)
	}

	// 6. Interleaved agentMessage delta must NOT corrupt an actively streaming plan.
	send("item/started", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "plan-1", "type": "plan"}})
	send("item/plan/delta", map[string]any{"turnId": "turn-2", "itemId": "plan-1", "delta": "Plan step"})
	send("item/agentMessage/delta", map[string]any{"turnId": "turn-2", "itemId": "m-interleaved", "delta": "WRONG"})
	if th := threadOf(c, remoteRaw); th.partial != "Plan step" || th.liveItemID != "" || th.liveKind != "plan" {
		t.Fatalf("agentMessage delta corrupted active plan stream: %+v", th)
	}
}

func TestCodexAssistantCommentaryClearedOnToolStartSnapshotAndInterleavedEvents(t *testing.T) {
	n := codexTestNode(t)
	deltaCount, allDeltas, lastDelta := captureNodeDeltas(t, n)
	cwd := t.TempDir()
	p, _, f := newFakeCodexOn(t, n, cwd, agentexec.CodexLink{Thread: testThread, Turn: "turn-1"}, func(s *procNow) { s.ID = testThread })

	const partialChunk = "Checking assistant logs"
	const commentary = "Checking assistant logs before running commands."
	f.push(map[string]any{"method": "turn/started", "params": map[string]any{"threadId": testThread, "turn": map[string]any{"id": "turn-1"}}})
	f.push(map[string]any{"method": "item/started", "params": map[string]any{"threadId": testThread, "turnId": "turn-1", "item": map[string]any{"id": "m1", "type": "agentMessage"}}})
	f.push(map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"threadId": testThread, "turnId": "turn-1", "itemId": "m1", "delta": partialChunk}})
	waitFor(t, "pre-completion assistant delta with item_id", func() bool {
		text, itemID := n.execution().Output().DeltaWithItem(p.ID())
		d := lastDelta()
		return text == partialChunk && itemID == "m1" && d.Text == partialChunk && d.ItemID == "m1"
	})

	// Interleaved tool start / completion, stale item delta, and wrong-turn events must NOT clobber actively streaming m1.
	f.push(map[string]any{"method": "item/started", "params": map[string]any{"threadId": testThread, "turnId": "turn-1", "item": map[string]any{"id": "cmd-interleaved", "type": "commandExecution"}}})
	f.push(map[string]any{"method": "item/completed", "params": map[string]any{"threadId": testThread, "turnId": "turn-1", "item": map[string]any{"id": "cmd-interleaved", "type": "commandExecution"}}})
	f.push(map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"threadId": testThread, "turnId": "turn-1", "itemId": "m0", "delta": "STALE"}})
	f.push(map[string]any{"method": "item/started", "params": map[string]any{"threadId": testThread, "turnId": "turn-old", "item": map[string]any{"id": "m-old", "type": "agentMessage"}}})

	// Complete m1 with a fuller final snapshot: reconnect snapshot (nowOf(p).Partial) must update to commentary, not remain partialChunk.
	f.push(map[string]any{"method": "item/completed", "params": map[string]any{"threadId": testThread, "turnId": "turn-1", "item": map[string]any{
		"id": "m1", "type": "agentMessage", "phase": "commentary", "text": commentary,
	}}})
	waitFor(t, "assistant commentary completed snapshot updated", func() bool {
		text, itemID := n.execution().Output().DeltaWithItem(p.ID())
		d := lastDelta()
		return nowOf(p).Partial == commentary && text == commentary && itemID == "m1" && d.Text == commentary && d.ItemID == "m1"
	})

	beforeTool := deltaCount()
	f.push(map[string]any{"method": "item/started", "params": map[string]any{"threadId": testThread, "turnId": "turn-1", "item": map[string]any{"id": "cmd-1", "type": "commandExecution"}}})
	waitFor(t, "assistant commentary cleared on tool start", func() bool {
		text, itemID := n.execution().Output().DeltaWithItem(p.ID())
		d := lastDelta()
		return nowOf(p).Partial == "" && text == "" && itemID == "" && deltaCount() > beforeTool && d.Text == "" && d.ItemID == ""
	})

	// Non-delta commentary followed by a tool item/completed with missed item/started must also clear cleanly.
	const shortNote = "Running next check."
	f.push(map[string]any{"method": "item/completed", "params": map[string]any{"threadId": testThread, "turnId": "turn-1", "item": map[string]any{
		"id": "m2", "type": "agentMessage", "phase": "commentary", "text": shortNote,
	}}})
	waitFor(t, "non-delta commentary emitted with item_id", func() bool {
		text, itemID := n.execution().Output().DeltaWithItem(p.ID())
		return nowOf(p).Partial == shortNote && text == shortNote && itemID == "m2"
	})
	beforeMissedStartTool := deltaCount()
	f.push(map[string]any{"method": "item/completed", "params": map[string]any{"threadId": testThread, "turnId": "turn-1", "item": map[string]any{
		"id": "cmd-missed", "type": "commandExecution",
	}}})
	waitFor(t, "non-delta commentary cleared on missed-start tool completion", func() bool {
		text, itemID := n.execution().Output().DeltaWithItem(p.ID())
		d := lastDelta()
		return nowOf(p).Partial == "" && text == "" && itemID == "" && deltaCount() > beforeMissedStartTool && d.Text == "" && d.ItemID == ""
	})

	// A genuinely new follow-up message (m3) with identical text streams with item_id "m3".
	beforeFollowUp := deltaCount()
	f.push(map[string]any{"method": "item/started", "params": map[string]any{"threadId": testThread, "turnId": "turn-1", "item": map[string]any{"id": "m3", "type": "agentMessage"}}})
	f.push(map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"threadId": testThread, "turnId": "turn-1", "itemId": "m3", "delta": commentary}})
	f.push(map[string]any{"method": "item/completed", "params": map[string]any{"threadId": testThread, "turnId": "turn-1", "item": map[string]any{
		"id": "m3", "type": "agentMessage", "phase": "final_answer", "text": commentary,
	}}})
	waitFor(t, "identical follow-up emitted with m3", func() bool {
		text, itemID := n.execution().Output().DeltaWithItem(p.ID())
		d := lastDelta()
		return text == commentary && itemID == "m3" && deltaCount() > beforeFollowUp && d.Text == commentary && d.ItemID == "m3"
	})

	// Same-turn late completion of a tool started before a completed final_answer must NOT clear final_answer.
	f.push(map[string]any{"method": "item/started", "params": map[string]any{"threadId": testThread, "turnId": "turn-1", "item": map[string]any{"id": "cmd-early", "type": "commandExecution"}}})
	f.push(map[string]any{"method": "item/completed", "params": map[string]any{"threadId": testThread, "turnId": "turn-1", "item": map[string]any{
		"id": "m4", "type": "agentMessage", "phase": "final_answer", "text": "All done.",
	}}})
	waitFor(t, "assistant final_answer emitted", func() bool {
		text, itemID := n.execution().Output().DeltaWithItem(p.ID())
		return text == "All done." && itemID == "m4"
	})
	afterFinal := deltaCount()
	f.push(map[string]any{"method": "item/completed", "params": map[string]any{"threadId": testThread, "turnId": "turn-1", "item": map[string]any{"id": "cmd-early", "type": "commandExecution"}}})
	// Late delta for already-completed m1 must not resurrect it or overwrite m4.
	f.push(map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"threadId": testThread, "turnId": "turn-1", "itemId": "m1", "delta": "LATE"}})
	// Tool started after final_answer must not clear final_answer either.
	f.push(map[string]any{"method": "item/started", "params": map[string]any{"threadId": testThread, "turnId": "turn-1", "item": map[string]any{"id": "cmd-after-final", "type": "commandExecution"}}})
	// Flush via turn/completed and verify ONLY the single turn/completed clear followed m4.
	f.push(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": testThread, "turn": map[string]any{"id": "turn-1", "status": "completed"}}})
	waitFor(t, "assistant turn/completed clears final_answer", func() bool {
		text, itemID := n.execution().Output().DeltaWithItem(p.ID())
		return text == "" && itemID == "" && deltaCount() > afterFinal
	})
	if tail := allDeltas()[afterFinal:]; len(tail) != 1 || tail[0].Text != "" || tail[0].ItemID != "" {
		t.Fatalf("unexpected delta(s) between final_answer and turn/completed: %+v", tail)
	}
}
