//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// claudeRewindTestNode sets up an offline Claude assistant whose transcript lives under the node's assistant project folder and whose record.View.Cwd is the real assistant directory (so isAssistantSession recognizes it without a live process or restart); fakeClaudeHomeBash runs under zsh when installed and the production bash fallback on CI.
func claudeRewindTestNode(t *testing.T, lines *roundLines, failRound bool) (n *Node, argv, input string) {
	t.Helper()
	dir := t.TempDir()
	argv, input = filepath.Join(dir, "argv"), filepath.Join(dir, "input")
	refuse := ""
	if failRound {
		refuse = "case \" $* \" in *' --resume-session-at '*) echo '" + roundRefusal + "'; " +
			"echo 'No message found with message.uuid of: x' >&2; exit 1;; esac\n"
	}
	fakeClaudeHomeBash(t, "printf '%s\\n' \"$@\" >> "+argv+"\necho ---- >> "+argv+"\n"+refuse+
		"first=1\nwhile IFS= read -r line; do\n  printf '%s\\n' \"$line\" >> "+input+"\n"+
		"  if [ $first = 1 ]; then echo '{\"type\":\"system\",\"subtype\":\"init\"}'; first=0; fi\ndone\nsleep 30\n")
	n = kindTestNode(t)
	withFakeHub(t, n)
	asstDir := identity.AssistantDir(n.home)
	if err := os.MkdirAll(asstDir, 0o700); err != nil {
		t.Fatal(err)
	}
	lines.write(t, filepath.Join(n.home, ".claude", "projects", n.assistantProject(), roundConversation+".jsonl"))
	recordtest.Put(n.state, roundConversation, recordtest.Row{Launcher: "claude", Cwd: asstDir, OriginKnown: true})
	t.Cleanup(n.stopAllAssistants)
	return n, argv, input
}

func rewindAssistantTranscript(version string) *roundLines {
	l := &roundLines{version: version}
	l.user("u1", "", "first question").
		reply("a1", "u1", "end_turn").
		turnEnd("t1", "a1").
		user("u2", "t1", "second question").
		reply("a2", "u2", "end_turn").
		turnEnd("t2", "a2").
		user("u3", "t2", "third question").
		reply("a3", "u3", "end_turn").
		turnEnd("t3", "a3")
	return l
}

func rewindRPCErrorCode(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("expected *rpc.Error, got %T: %v", err, err)
	}
	return re.Code
}

func TestClaudeAssistantRewindByTargetItemIDUsesResumeSessionAt(t *testing.T) {
	n, argv, _ := claudeRewindTestNode(t, rewindAssistantTranscript("2.1.322"), false)
	n.claudeV.set("2.1.322")
	// Start a live process and make it settled idle.
	if _, err := n.admitAssistant(context.Background(), assistantMessage{id: roundConversation, text: "fourth question"}); err != nil {
		t.Fatal(err)
	}
	before := idleRound(n)
	if before == nil || !before.Alive() {
		t.Fatal("expected live idle assistant process before rewind")
	}
	f, err := n.file(roundConversation)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _ = f.RefreshSpan()
	histBefore := f.End().History
	res, err := n.rewind(context.Background(), roundConversation, rewindOpts{
		TargetItemID:    "u2#0",
		ExpectedHistory: histBefore,
		Restore:         RestoreConversation,
		Reason:          proto.RewindReasonEdit,
	})
	if err != nil {
		t.Fatalf("rewind failed: %v", err)
	}
	if res["prompt"] != "second question" || res["code_restored"] != false || res["first_message"] != false || res["anchor_uuid"] != "a1" {
		t.Fatalf("unexpected rewind result: %+v", res)
	}
	if roundProc(n) != nil || !before.Stopped() {
		t.Fatalf("expected idle process to be detached and stopped on rewind (proc=%v stopped=%v)", roundProc(n) != nil, before.Stopped())
	}
	waitFor(t, "idle process to exit on rewind", func() bool { return !before.Alive() })
	// Verify state persisted pending rewind anchor and cut UUID.
	st, ok := recordtest.Get(n.state, roundConversation)
	if !ok || st.PendingRewindAnchor != "a1" || st.PendingRewindCutUUID != "u2" || st.PendingRewindReset {
		t.Fatalf("unexpected persisted rewind state: %+v", st)
	}
	// Verify u2 and u3 are hidden immediately.
	items, _, span := f.Page(0, 100)
	if span.History == histBefore {
		t.Fatalf("expected history token to advance, stayed %q", span.History)
	}
	for _, it := range items {
		if strings.HasPrefix(it.ID, "u2#") || strings.HasPrefix(it.ID, "u3#") {
			t.Fatalf("truncated item %s still visible after rewind", it.ID)
		}
	}
	// Next user message must resume with --resume-session-at a1 (and NOT as a supervision round).
	if _, err := n.admitAssistant(context.Background(), assistantMessage{id: roundConversation, text: "edited second question"}); err != nil {
		t.Fatalf("post-rewind send failed: %v", err)
	}
	starts := roundStarts(t, argv)
	if len(starts) < 2 {
		t.Fatalf("expected at least 2 starts, got %d", len(starts))
	}
	rewindStart := starts[len(starts)-1]
	if got := argAfter(rewindStart, "--resume"); got != roundConversation {
		t.Fatalf("expected --resume %s, got %q (args=%v)", roundConversation, got, rewindStart)
	}
	if got := argAfter(rewindStart, "--resume-session-at"); got != "a1" {
		t.Fatalf("expected --resume-session-at a1, got %q (args=%v)", got, rewindStart)
	}
	// Pending rewind state must be cleared once the replacement turn starts.
	st, _ = recordtest.Get(n.state, roundConversation)
	if st.PendingRewindAnchor != "" || st.PendingRewindCutUUID != "" || st.PendingRewindReset {
		t.Fatalf("expected pending rewind state cleared after send, got %+v", st)
	}
	n.mu.Lock()
	after := n.processes.Session(roundConversation)
	n.mu.Unlock()
	if after == nil || after.StartedWith().Round || after.StartedWith().ToolSet != "" {
		t.Fatalf("post-rewind process must be a normal full-tool conversation, got round=%v toolSet=%q", after != nil && after.StartedWith().Round, after.StartedWith().ToolSet)
	}
}

func TestClaudeAssistantRewindPersistsAcrossNodeRestart(t *testing.T) {
	n1, argv, _ := claudeRewindTestNode(t, rewindAssistantTranscript("2.1.322"), false)
	n1.claudeV.set("2.1.322")
	if _, err := n1.rewind(context.Background(), roundConversation, rewindOpts{
		TargetItemID: "u2#0",
		Restore:      RestoreConversation,
	}); err != nil {
		t.Fatalf("rewind failed: %v", err)
	}
	// Snapshot persisted session record and construct a fresh Node (simulating process restart).
	persisted, ok := recordtest.Get(n1.state, roundConversation)
	if !ok {
		t.Fatal("missing state after rewind")
	}
	n2 := kindTestNode(t)
	n2.home = n1.home
	n2.claudeV.set("2.1.322")
	recordtest.Put(n2.state, roundConversation, persisted)
	t.Cleanup(n2.stopAllAssistants)
	// Cold file read on restarted node must still hide u2..u3.
	f2, err := n2.file(roundConversation)
	if err != nil {
		t.Fatal(err)
	}
	items, _, _ := f2.Page(0, 100)
	for _, it := range items {
		if strings.HasPrefix(it.ID, "u2#") || strings.HasPrefix(it.ID, "u3#") {
			t.Fatalf("restarted node resurrected truncated item %s", it.ID)
		}
	}
	// Next send on the restarted node must still pass --resume-session-at a1.
	if _, err := n2.admitAssistant(context.Background(), assistantMessage{id: roundConversation, text: "after restart edit"}); err != nil {
		t.Fatalf("send after restart failed: %v", err)
	}
	starts := roundStarts(t, argv)
	last := starts[len(starts)-1]
	if got := argAfter(last, "--resume-session-at"); got != "a1" {
		t.Fatalf("expected restarted node to pass --resume-session-at a1, got %q (args=%v)", got, last)
	}
}

func TestClaudeAssistantRewindRejectsBeforeCompactWithHumanMessage(t *testing.T) {
	l := &roundLines{version: "2.1.322"}
	l.user("u1", "", "early pre-compact question").
		reply("a1", "u1", "end_turn").
		turnEnd("t1", "a1").
		add(map[string]any{
			"type": "system", "subtype": "compact_boundary", "uuid": "cb1",
			"parentUuid": nil, "logicalParentUuid": "t1",
			"compactMetadata": map[string]any{"trigger": "auto", "preTokens": 300000},
		}).
		add(map[string]any{
			"type": "user", "uuid": "cs1", "parentUuid": "cb1", "isCompactSummary": true,
			"message": map[string]any{"role": "user", "content": "Compacted summary"},
		}).
		user("u2", "cs1", "post-compact question").
		reply("a2", "u2", "end_turn")

	n, _, _ := claudeRewindTestNode(t, l, false)
	n.claudeV.set("2.1.322")
	// Start idle process to confirm a refused before-compact rewind does not kill it.
	if _, err := n.admitAssistant(context.Background(), assistantMessage{id: roundConversation, text: "another turn"}); err != nil {
		t.Fatal(err)
	}
	live := idleRound(n)
	_, err := n.rewind(context.Background(), roundConversation, rewindOpts{
		TargetItemID: "u1#0",
		Restore:      RestoreConversation,
	})
	if code := rewindRPCErrorCode(t, err); code != proto.CodeRewindBeforeCompact {
		t.Fatalf("expected %s, got %q (%v)", proto.CodeRewindBeforeCompact, code, err)
	}
	if !live.Alive() {
		t.Fatal("refused before-compact rewind must not stop the live process")
	}
	// Verify localized plain-language reason in en, zh-Hans, and ja.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		body := apierr.LocalizedBody(http.StatusConflict, proto.CodeRewindBeforeCompact, err, lang)
		msg, _ := body["error"].(string)
		if msg == "" || strings.Contains(msg, "compact_boundary") || strings.Contains(msg, "parentUuid") {
			t.Fatalf("lang %s: non-human error message %q", lang, msg)
		}
	}
	// Verify session.items marks pre-compaction items with before_compact=true and post-compaction items false.
	itemsRaw, _ := json.Marshal(map[string]any{"session_id": roundConversation, "limit": 50})
	itemsOut, err := n.handle(context.Background(), "session.items", itemsRaw)
	if err != nil {
		t.Fatalf("session.items failed: %v", err)
	}
	for _, it := range itemsOut.(map[string]any)["items"].([]proto.Item) {
		switch {
		case strings.HasPrefix(it.ID, "u1#") || strings.HasPrefix(it.ID, "a1#"):
			if !it.BeforeCompact {
				t.Fatalf("expected before_compact=true on %s", it.ID)
			}
		case strings.HasPrefix(it.ID, "u2#") || strings.HasPrefix(it.ID, "a2#"):
			if it.BeforeCompact {
				t.Fatalf("expected before_compact=false on %s", it.ID)
			}
		}
	}

	// Rewinding to u2 (after compact_boundary) succeeds with anchor cs1.
	res, err := n.rewind(context.Background(), roundConversation, rewindOpts{
		TargetItemID: "u2#0",
		Restore:      RestoreConversation,
	})
	if err != nil {
		t.Fatalf("expected post-compact u2 rewind to succeed, got %v", err)
	}
	if res["anchor_uuid"] != "cs1" {
		t.Fatalf("expected anchor cs1, got %+v", res)
	}
}

func TestClaudeAssistantRewindFirstMessageResetsSession(t *testing.T) {
	l := &roundLines{version: "2.1.322"}
	l.user("u1", "", "first message only").
		reply("a1", "u1", "end_turn").
		turnEnd("t1", "a1")

	n, argv, _ := claudeRewindTestNode(t, l, false)
	n.claudeV.set("2.1.322")

	res, err := n.rewind(context.Background(), roundConversation, rewindOpts{
		TargetItemID: "u1#0",
		Restore:      RestoreConversation,
		Reason:       proto.RewindReasonEdit,
	})
	if err != nil {
		t.Fatalf("first-message rewind failed: %v", err)
	}
	if res["first_message"] != true || res["anchor_uuid"] != "" {
		t.Fatalf("expected first_message=true and empty anchor, got %+v", res)
	}
	st, _ := recordtest.Get(n.state, roundConversation)
	if !st.PendingRewindReset || st.PendingRewindCutUUID != "u1" || st.PendingRewindAnchor != "" {
		t.Fatalf("unexpected first-message pending state: %+v", st)
	}

	f, err := n.file(roundConversation)
	if err != nil {
		t.Fatal(err)
	}
	if items, _, _ := f.Page(0, 100); len(items) != 0 {
		t.Fatalf("expected 0 items after rewinding first message, got %d", len(items))
	}

	// Next user message must start fresh with --session-id (no --resume and no --resume-session-at).
	if _, err := n.admitAssistant(context.Background(), assistantMessage{id: roundConversation, text: "brand new first message"}); err != nil {
		t.Fatalf("send after first-message rewind failed: %v", err)
	}
	starts := roundStarts(t, argv)
	last := starts[len(starts)-1]
	if got := argAfter(last, "--session-id"); got != roundConversation {
		t.Fatalf("expected --session-id %s, got %q (args=%v)", roundConversation, got, last)
	}
	if hasArg(last, "--resume") || hasArg(last, "--resume-session-at") {
		t.Fatalf("first-message reset must not pass --resume flags: %v", last)
	}
	st, _ = recordtest.Get(n.state, roundConversation)
	if st.PendingRewindReset || st.PendingRewindCutUUID != "" {
		t.Fatalf("expected pending rewind cleared after fresh start, got %+v", st)
	}
}

func TestClaudeAssistantRewindDowngradesTUISingleTurn(t *testing.T) {
	exec := modelExecution{Interactive: true}
	if wanted, _ := tuiWanted(exec, false, false, spawnRound{anchor: "a1", rewind: true}, proto.ModeDefault); wanted {
		t.Fatal("tuiWanted must be false during pending rewind (--resume-session-at is print-only)")
	}
	if wanted, _ := tuiWanted(exec, false, false, spawnRound{}, proto.ModeDefault); !wanted {
		t.Fatal("tuiWanted should recover to interactive mode once pending rewind is cleared")
	}
}

func TestClaudeAssistantRewindAnchorFailureFailsClosed(t *testing.T) {
	// failRound=true makes fake Claude emit roundRefusal and exit 1 on any --resume-session-at.
	n, argv, _ := claudeRewindTestNode(t, rewindAssistantTranscript("2.1.322"), true)
	n.claudeV.set("2.1.322")

	if _, err := n.rewind(context.Background(), roundConversation, rewindOpts{
		TargetItemID: "u2#0",
		Restore:      RestoreConversation,
	}); err != nil {
		t.Fatalf("rewind failed: %v", err)
	}

	_, err := n.admitAssistant(context.Background(), assistantMessage{id: roundConversation, text: "must fail closed"})
	if code := rewindRPCErrorCode(t, err); code != rewindFailed {
		t.Fatalf("expected fail-closed %s, got %q (%v)", rewindFailed, code, err)
	}
	starts := roundStarts(t, argv)
	if len(starts) != 1 {
		t.Fatalf("fail-closed anchor rejection must NOT retry with plain --resume; got %d starts: %v", len(starts), starts)
	}
	st, _ := recordtest.Get(n.state, roundConversation)
	if st.PendingRewindAnchor != "a1" || st.PendingRewindCutUUID != "u2" {
		t.Fatalf("pending rewind state must stay intact after fail-closed refusal: %+v", st)
	}
}

func TestClaudeAssistantRewindBusyQueuedMismatchSupervisionAndVersion(t *testing.T) {
	l := rewindAssistantTranscript("2.1.322")
	supText := prompts.RenderSupervise(prompts.Supervise{
		Level: "info", Leader: true, Background: true, Fresh: true,
		Entries: []prompts.SuperviseEntry{{ID: "t1", Title: "Check", Kind: "idle"}},
	})
	l.user("sup1", "a1", supText).reply("sup1a", "sup1", "end_turn")

	n, _, _ := claudeRewindTestNode(t, l, false)
	n.claudeV.set("2.1.322")

	// A supervision round can be rewound to, but not edited: only the owner's own messages are.
	_, err := n.rewind(context.Background(), roundConversation, rewindOpts{TargetItemID: "sup1#0", Restore: RestoreConversation, Reason: proto.RewindReasonEdit})
	if code := rewindRPCErrorCode(t, err); code != rewindUnsupported || !strings.Contains(err.Error(), "Only your own messages") {
		t.Fatalf("expected %s for supervision round, got %q (%v)", rewindUnsupported, code, err)
	}

	// Expected history mismatch is rejected with rewind_mismatch.
	_, err = n.rewind(context.Background(), roundConversation, rewindOpts{TargetItemID: "u2#0", ExpectedHistory: "stale.history.token", Restore: RestoreConversation})
	if code := rewindRPCErrorCode(t, err); code != rewindMismatch {
		t.Fatalf("expected %s for stale history, got %q (%v)", rewindMismatch, code, err)
	}

	// Busy process is rejected with rewind_busy.
	busyProc := testProcAt(agentexec.ProcessStart{ID: roundConversation, Agent: "claude", Stdin: &stdinBuf{}, Born: time.Now()}, agentexec.ProcessRun{ClaudeVersion: "2.1.322", Busy: true}, modelExecution{})
	n.mu.Lock()
	n.processes.Register(roundConversation, "", busyProc)
	n.mu.Unlock()
	_, err = n.rewind(context.Background(), roundConversation, rewindOpts{TargetItemID: "u2#0", Restore: RestoreConversation})
	if code := rewindRPCErrorCode(t, err); code != rewindBusy {
		t.Fatalf("expected %s for busy process, got %q (%v)", rewindBusy, code, err)
	}

	// Queued input on idle process is rejected with rewind_busy.
	busyProc.ReleaseTurn()
	holdsInput(t, busyProc, true, agentexec.ProcessInput{Text: "queued follow-up"})
	_, err = n.rewind(context.Background(), roundConversation, rewindOpts{TargetItemID: "u2#0", Restore: RestoreConversation})
	if code := rewindRPCErrorCode(t, err); code != rewindBusy {
		t.Fatalf("expected %s for queued input, got %q (%v)", rewindBusy, code, err)
	}
	n.mu.Lock()
	n.processes.Forget(roundConversation, "", n.processes.Session(roundConversation))
	n.mu.Unlock()

	// code_and_conversation is rejected for assistant conversations.
	_, err = n.rewind(context.Background(), roundConversation, rewindOpts{TargetItemID: "u2#0", Restore: RestoreCodeAndConv})
	if code := rewindRPCErrorCode(t, err); code != rewindUnsupported || !strings.Contains(err.Error(), "conversation-only rewind") {
		t.Fatalf("expected %s for code_and_conversation, got %q (%v)", rewindUnsupported, code, err)
	}

	// Retired segment is rejected with rewind_retired_segment; SegmentRetired is owned by state.update (a whole write preserves the existing flag).
	recordtest.Edit(n.state, roundConversation, func(st *recordtest.Row) bool {
		st.SegmentRetired = true
		return true
	})
	_, err = n.rewind(context.Background(), roundConversation, rewindOpts{TargetItemID: "u2#0", Restore: RestoreConversation})
	if code := rewindRPCErrorCode(t, err); code != proto.CodeRewindRetiredSegment {
		t.Fatalf("expected %s for retired segment, got %q (%v)", proto.CodeRewindRetiredSegment, code, err)
	}
	recordtest.Edit(n.state, roundConversation, func(st *recordtest.Row) bool {
		st.SegmentRetired = false
		return true
	})

	// Guest conversation is rejected with rewind_unsupported.
	st, _ := recordtest.Get(n.state, roundConversation)
	st.Guest = []string{"kb_search"}
	recordtest.Put(n.state, roundConversation, st)
	_, err = n.rewind(context.Background(), roundConversation, rewindOpts{TargetItemID: "u2#0", Restore: RestoreConversation})
	if code := rewindRPCErrorCode(t, err); code != rewindUnsupported || !strings.Contains(err.Error(), "Guest conversations") {
		t.Fatalf("expected %s for guest conversation, got %q (%v)", rewindUnsupported, code, err)
	}
	st.Guest = nil
	recordtest.Put(n.state, roundConversation, st)

	// Older Claude Code (< 2.1.322) is rejected with rewind_unsupported, by the transcript's version or, without one, by
	// the installed one: 2.1.322 was read long ago, so a current version is waited for before anything is saved.
	withClaudeVersion(t, "2.1.300")
	for _, inTranscript := range []string{"2.1.300", ""} {
		nOld, _, _ := claudeRewindTestNode(t, rewindAssistantTranscript(inTranscript), false)
		synctest.Test(t, func(*testing.T) { nOld.claudeV.set("2.1.322") }) // in the year 2000
		_, err = nOld.rewind(context.Background(), roundConversation, rewindOpts{TargetItemID: "u2#0", Restore: RestoreConversation})
		if code := rewindRPCErrorCode(t, err); code != rewindUnsupported || !strings.Contains(err.Error(), "2.1.322") {
			t.Fatalf("expected %s for old Claude version, got %q (%v)", rewindUnsupported, code, err)
		}
		if st, _ := recordtest.Get(nOld.state, roundConversation); st.PendingRewindAnchor != "" || st.PendingRewindCutUUID != "" {
			t.Fatalf("a refused rewind was saved: %+v", st)
		}
	}
}

func TestClaudeAssistantCapabilitiesAdvertiseRewindAndEditInPlace(t *testing.T) {
	n, _, _ := claudeRewindTestNode(t, rewindAssistantTranscript("2.1.322"), false)
	n.claudeV.set("2.1.322")

	s := proto.Session{SessionID: roundConversation, Cwd: identity.AssistantDir(n.home)}
	n.decorateIn(&s, nil)
	if s.Capabilities == nil || !s.Capabilities.Send || s.Capabilities.Rewind == nil || !*s.Capabilities.Rewind ||
		s.Capabilities.RewindCode == nil || *s.Capabilities.RewindCode || !s.Capabilities.EditInPlace {
		t.Fatalf("expected rewind=true rewind_code=false edit_in_place=true, got %+v", s.Capabilities)
	}

	// Older Claude advertises rewind=false.
	n.claudeV.set("2.1.300")
	sOld := proto.Session{SessionID: roundConversation, Cwd: identity.AssistantDir(n.home)}
	n.decorateIn(&sOld, nil)
	if sOld.Capabilities == nil || sOld.Capabilities.Rewind == nil || *sOld.Capabilities.Rewind || sOld.Capabilities.EditInPlace {
		t.Fatalf("expected rewind=false for old Claude, got %+v", sOld.Capabilities)
	}
}

func TestNodeSessionBranchesAndSubtreeRPC(t *testing.T) {
	l := rewindAssistantTranscript("2.1.322")
	l.user("u2_new", "a1", "revised second question").reply("a2_new", "u2_new", "end_turn")
	n, _, _ := claudeRewindTestNode(t, l, false)

	raw, _ := json.Marshal(map[string]any{"session_id": roundConversation})
	out, err := n.handle(context.Background(), "session.branches", raw)
	if err != nil {
		t.Fatalf("session.branches failed: %v", err)
	}
	res := out.(map[string]any)
	branches := res["branches"].([]proto.BranchPoint)
	if len(branches) != 1 || branches[0].RootUUID != "u2" || branches[0].SupersededUUID != "u2_new" {
		t.Fatalf("unexpected branches: %+v", branches)
	}

	subRaw, _ := json.Marshal(map[string]any{"session_id": roundConversation, "root_uuid": "u2"})
	subOut, err := n.handle(context.Background(), "session.branch_subtree", subRaw)
	if err != nil {
		t.Fatalf("session.branch_subtree failed: %v", err)
	}
	subItems := subOut.(map[string]any)["items"].([]proto.Item)
	if len(subItems) == 0 || !strings.HasPrefix(subItems[0].ID, "u2#") {
		t.Fatalf("unexpected branch subtree items: %+v", subItems)
	}
}

func TestClaudeAssistantOfflineListStateRewindAndResend(t *testing.T) {
	n, argv, _ := claudeRewindTestNode(t, rewindAssistantTranscript("2.1.322"), false)
	n.claudeV.set("2.1.322")
	n.setKept([]string{roundConversation}) // as the hub keeps the main/direction assistant conversations listed at rest

	// Idle/at-rest Claude assistant (no live process-directory entry) is listed from disk as StatusOffline while still advertising send, rewind and edit_in_place (#22457).
	if roundProc(n) != nil {
		t.Fatal("expected no live assistant process before rewind")
	}
	listed := byID(listSessions(t, n))
	row, ok := listed[roundConversation]
	if !ok {
		t.Fatalf("offline assistant conversation %s not listed; got keys=%v", roundConversation, listed)
	}
	if row.Status != proto.StatusOffline {
		t.Fatalf("expected at-rest assistant status %q, got %q", proto.StatusOffline, row.Status)
	}
	if row.Capabilities == nil || !row.Capabilities.Send || row.Capabilities.Rewind == nil || !*row.Capabilities.Rewind ||
		row.Capabilities.RewindCode == nil || *row.Capabilities.RewindCode || !row.Capabilities.EditInPlace {
		t.Fatalf("expected offline assistant rewind=true rewind_code=false edit_in_place=true, got %+v", row.Capabilities)
	}

	// Rewind succeeds while offline without requiring a running process.
	res, err := n.rewind(context.Background(), roundConversation, rewindOpts{
		TargetItemID: "u2#0",
		Restore:      RestoreConversation,
		Reason:       proto.RewindReasonEdit,
	})
	if err != nil {
		t.Fatalf("offline assistant rewind failed: %v", err)
	}
	if res["prompt"] != "second question" || res["anchor_uuid"] != "a1" || res["code_restored"] != false {
		t.Fatalf("unexpected offline rewind result: %+v", res)
	}

	// Follow-up send (Phase 2 of in-place edit) spawns a fresh Claude turn resuming at anchor a1.
	if _, err := n.admitAssistant(context.Background(), assistantMessage{id: roundConversation, text: "edited while offline"}); err != nil {
		t.Fatalf("post-rewind send on offline assistant failed: %v", err)
	}
	starts := roundStarts(t, argv)
	if len(starts) != 1 {
		t.Fatalf("expected 1 fresh Claude spawn after offline rewind, got %d (%v)", len(starts), starts)
	}
	if got := argAfter(starts[0], "--resume"); got != roundConversation {
		t.Fatalf("expected --resume %s, got %q (args=%v)", roundConversation, got, starts[0])
	}
	if got := argAfter(starts[0], "--resume-session-at"); got != "a1" {
		t.Fatalf("expected --resume-session-at a1, got %q (args=%v)", got, starts[0])
	}
}

func TestRuntimeRewindRejectsActiveCompaction(t *testing.T) {
	for _, tc := range []struct {
		name      string
		assistant bool
		silent    bool
	}{
		{name: "assistant silent compaction", assistant: true, silent: true},
		{name: "assistant explicit compaction", assistant: true, silent: false},
		{name: "non-assistant explicit compaction", assistant: false, silent: false},
		{name: "non-assistant silent compaction", assistant: false, silent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, hub := runtimeNode(t)
			assistantHub(hub)

			hello := assistantRuntimeHello()
			hello["runtime"], hello["agent"], hello["launcher"] = agyRuntimeID, agyAgent, agyAgent
			caps := hello["caps"].(map[string]any)
			caps["rewind"] = true
			host := dialRuntime(t, n, hello)

			const sid = "agy-11111111-2222-4333-8444-555555555599"
			cwd := filepath.Join(n.home, "work")
			if tc.assistant {
				cwd = identity.AssistantDir(n.home)
				recordtest.Put(n.state, sid, recordtest.Row{Launcher: agyAgent, Cwd: cwd, RuntimeAssistant: true})
			} else {
				recordtest.Put(n.state, sid, recordtest.Row{Launcher: agyAgent, Cwd: cwd})
			}

			host.mu.Lock()
			host.answer = func(method string, _ json.RawMessage) (any, error) {
				if method == "session.rewind" {
					return map[string]any{"prompt": "hello", "restore": RestoreConversation, "code_restored": false, "input_cleared": true}, nil
				}
				return map[string]any{"ok": true}, nil
			}
			host.mu.Unlock()

			_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{
				"session_id": sid,
				"agent":      agyAgent,
				"launcher":   agyAgent,
				"cwd":        cwd,
				"status":     proto.StatusIdle,
				"capabilities": map[string]any{
					"send":   true,
					"rewind": true,
				},
			}}})
			var conn *runtimeConn
			waitFor(t, "runtime session listed", func() bool {
				_, c, ok := n.runtimes.rowOf(sid)
				if ok && c != nil {
					conn = c
					return true
				}
				return false
			})

			compaction, err := n.startRuntimeCompactionLocked(context.Background(), conn, sid, tc.assistant, tc.silent, false)
			if err != nil {
				t.Fatalf("startRuntimeCompactionLocked: %v", err)
			}

			opts := rewindOpts{Prompt: "hello", Occurrence: 1, Restore: RestoreConversation}
			if _, err := n.rewind(context.Background(), sid, opts); err == nil {
				t.Fatalf("expected rewind_busy while compaction is active (silent=%v, assistant=%v), got nil", tc.silent, tc.assistant)
			} else {
				var re *rpc.Error
				if !errors.As(err, &re) || re.Code != rewindBusy {
					t.Fatalf("rewind err = %v, want rpc code %q", err, rewindBusy)
				}
			}
			if calls := host.got("session.rewind"); len(calls) != 0 {
				t.Fatalf("session.rewind called %d times during active compaction, want 0", len(calls))
			}

			// Once compaction settles, rewind is allowed again.
			n.runtimes.settleCompaction(conn, sid, "")
			<-compaction.done
			if _, err := n.rewind(context.Background(), sid, opts); err != nil {
				t.Fatalf("rewind after compaction settled failed: %v", err)
			}
			if calls := host.got("session.rewind"); len(calls) != 1 {
				t.Fatalf("session.rewind calls after settle = %d, want 1", len(calls))
			}
		})
	}
}

func TestAssistantRewindCapabilitiesHideNonRewindableInboxAndRuntimeRows(t *testing.T) {
	t.Run("claude inbox assistant hides rewind and edit_in_place", func(t *testing.T) {
		n, _, _ := claudeRewindTestNode(t, rewindAssistantTranscript("2.1.322"), false)
		n.claudeV.set("2.1.322")
		recordtest.Put(n.state, roundConversation, recordtest.Row{
			Cwd:    identity.AssistantDir(n.home),
			Origin: originInbox,
		})

		s := proto.Session{SessionID: roundConversation, Cwd: identity.AssistantDir(n.home)}
		n.decorateIn(&s, nil)
		if s.Capabilities == nil || s.Capabilities.Rewind == nil || *s.Capabilities.Rewind ||
			s.Capabilities.RewindCode == nil || *s.Capabilities.RewindCode || s.Capabilities.EditInPlace {
			t.Fatalf("expected claude inbox assistant rewind=false rewind_code=false edit_in_place=false, got %+v", s.Capabilities)
		}
	})

	t.Run("codex inbox assistant hides rewind and edit_in_place", func(t *testing.T) {
		n := codexTestNode(t)
		asstDir := identity.AssistantDir(n.home)
		const codexInboxID = "01999999-aaaa-7bbb-8ccc-dddddddddddd"
		recordtest.Put(n.state, codexInboxID, recordtest.Row{
			Cwd:      asstDir,
			Launcher: "codex",
			Origin:   originInbox,
		})

		s := proto.Session{SessionID: codexInboxID, Agent: "codex", Cwd: asstDir}
		n.decorateIn(&s, nil)
		if s.Capabilities == nil || s.Capabilities.Rewind == nil || *s.Capabilities.Rewind ||
			s.Capabilities.RewindCode == nil || *s.Capabilities.RewindCode || s.Capabilities.EditInPlace {
			t.Fatalf("expected codex inbox assistant rewind=false rewind_code=false edit_in_place=false, got %+v", s.Capabilities)
		}
	})

	t.Run("runtime rows narrow rewind capabilities without mutating shared pointers", func(t *testing.T) {
		n, hub := runtimeNode(t)
		assistantHub(hub)

		hello := assistantRuntimeHello()
		hello["runtime"], hello["agent"], hello["launcher"] = agyRuntimeID, agyAgent, agyAgent
		caps := hello["caps"].(map[string]any)
		caps["rewind"] = true
		host := dialRuntime(t, n, hello)

		asstDir := identity.AssistantDir(n.home)
		workDir := filepath.Join(n.home, "work")
		const (
			normalAsstID   = "agy-11111111-1111-4111-8111-111111111101"
			inboxAsstID    = "agy-11111111-1111-4111-8111-111111111102"
			guestAsstID    = "agy-11111111-1111-4111-8111-111111111103"
			retiredAsstID  = "agy-11111111-1111-4111-8111-111111111104"
			archivedAsstID = "agy-11111111-1111-4111-8111-111111111105"
			normalWorkID   = "agy-11111111-1111-4111-8111-111111111106"
			guestWorkID    = "agy-11111111-1111-4111-8111-111111111107"
		)
		recordtest.Put(n.state, normalAsstID, recordtest.Row{Launcher: agyAgent, Cwd: asstDir, RuntimeAssistant: true})
		recordtest.Put(n.state, inboxAsstID, recordtest.Row{Launcher: agyAgent, Cwd: asstDir, RuntimeAssistant: true, Origin: originInbox})
		recordtest.Put(n.state, guestAsstID, recordtest.Row{Launcher: agyAgent, Cwd: asstDir, RuntimeAssistant: true, GuestKind: "guest"})
		recordtest.Put(n.state, retiredAsstID, recordtest.Row{Launcher: agyAgent, Cwd: asstDir, RuntimeAssistant: true, SegmentRetired: true})
		recordtest.Put(n.state, archivedAsstID, recordtest.Row{Launcher: agyAgent, Cwd: asstDir, RuntimeAssistant: true})
		recordtest.Put(n.state, normalWorkID, recordtest.Row{Launcher: agyAgent, Cwd: workDir})
		recordtest.Put(n.state, guestWorkID, recordtest.Row{Launcher: agyAgent, Cwd: workDir, GuestKind: "guest"})

		row := func(id, cwd string, archived bool) map[string]any {
			return map[string]any{
				"session_id": id,
				"agent":      agyAgent,
				"launcher":   agyAgent,
				"cwd":        cwd,
				"status":     proto.StatusIdle,
				"archived":   archived,
				"capabilities": map[string]any{
					"send":        true,
					"rewind":      true,
					"rewind_code": true,
				},
			}
		}
		_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
			row(normalAsstID, asstDir, false),
			row(inboxAsstID, asstDir, false),
			row(guestAsstID, asstDir, false),
			row(retiredAsstID, asstDir, false),
			row(archivedAsstID, asstDir, true),
			row(normalWorkID, workDir, false),
			row(guestWorkID, workDir, false),
		}})
		waitFor(t, "all runtime sessions listed", func() bool {
			_, _, ok := n.runtimes.rowOf(guestWorkID)
			return ok
		})

		listed := byID(listSessions(t, n))
		assertCaps := func(id string, wantRewind, wantCode, wantEdit bool) {
			t.Helper()
			s, ok := listed[id]
			if !ok {
				t.Fatalf("missing session %s in list", id)
			}
			c := s.Capabilities
			if c == nil || c.Rewind == nil || *c.Rewind != wantRewind ||
				c.RewindCode == nil || *c.RewindCode != wantCode || c.EditInPlace != wantEdit {
				t.Fatalf("session %s caps = %+v, want rewind=%v rewind_code=%v edit_in_place=%v", id, c, wantRewind, wantCode, wantEdit)
			}
		}

		assertCaps(normalAsstID, true, false, true)
		assertCaps(inboxAsstID, false, false, false)
		assertCaps(guestAsstID, false, false, false)
		assertCaps(retiredAsstID, false, false, false)
		assertCaps(archivedAsstID, false, false, false)
		assertCaps(normalWorkID, true, true, true)
		assertCaps(guestWorkID, false, false, false)
	})
}

func TestRewindAnyPointIsClaudeOnly(t *testing.T) {
	n, _, _ := claudeRewindTestNode(t, rewindAssistantTranscript("2.1.353"), false)
	n.claudeV.set("2.1.353")
	st, _ := n.state.Get(roundConversation)
	for _, tc := range []struct {
		agent    string
		archived bool
		want     bool
	}{{"claude", false, true}, {"codex", false, false}, {"claude", true, false}} {
		s := proto.Session{SessionID: roundConversation, Agent: tc.agent, Archived: tc.archived, Cwd: st.Cwd(), Assistant: true}
		n.assistantRewindCaps(&s, st, nil)
		if s.Capabilities == nil || s.Capabilities.RewindAnyPoint != tc.want {
			t.Fatalf("%+v: %+v", tc, s.Capabilities)
		}
	}
}

// cancelsEverything is the input of a Claude Code that answers every cancel with yes, and never exits.
type cancelsEverything struct{ p *nodeassistant.Process }

func (c *cancelsEverything) Close() error { return nil }
func (c *cancelsEverything) Write(b []byte) (int, error) {
	var r agentexec.ControlResponse
	if json.Unmarshal(b, &r) == nil && r.RequestID != "" {
		go c.p.ControlResponse(agentexec.ControlResponse{RequestID: agentexec.ControlRequestID(r.RequestID), Subtype: "success", Response: agentexec.ControlPayload(json.RawMessage(`{"cancelled":true}`))})
	}
	return len(b), nil
}

// A process that does not exit in time could still write and answer: nothing is rewound, it stays the conversation's process, and
// the messages already taken back from it are kept.
func TestRewindRefusesWhenTheTurnDoesNotStop(t *testing.T) {
	grace, kill := keeperStopGrace, keeperKillWait
	keeperStopGrace, keeperKillWait = 20*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { keeperStopGrace, keeperKillWait = grace, kill })
	n, _, input := claudeRewindTestNode(t, rewindAssistantTranscript("2.1.353"), false)
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = osproc.GroupAttr()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	st, _ := recordtest.Get(n.state, roundConversation)
	in := &cancelsEverything{}
	p := testProcAt(agentexec.ProcessStart{ID: roundConversation, Agent: "claude", Launcher: "claude", Cwd: st.Cwd, Cmd: cmd, Stdin: in}, agentexec.ProcessRun{ClaudeVersion: "2.1.353", Busy: true, Lifecycle: true}, modelExecution{})
	in.p = p
	exitWatched(p)
	holdsInput(t, p, true, agentexec.ProcessInput{Text: "KEPT"})
	n.publishSession(p)
	_, err := n.rewind(context.Background(), roundConversation, rewindOpts{TargetItemID: "u2#0", Restore: RestoreConversation, Reason: proto.RewindReasonRewind, Stop: true})
	if re, ok := errors.AsType[*rpc.Error](err); !ok || re.Code != rewindBusy || !strings.Contains(string(re.Data), `"reason":"not_stopped"`) {
		t.Fatalf("refused with %+v", err)
	}
	st, _ = recordtest.Get(n.state, roundConversation)
	if n.processes.Session(roundConversation) != p || st.PendingRewindCutUUID != "" || len(st.RewindCuts) != 0 || st.PendingRewindAnchor != "" || len(st.RewindHeld) != 1 {
		t.Fatalf("something was rewound or lost: %+v", st)
	}
	_ = cmd.Wait()
	exits(p)
	waitFor(t, "the message taken back to go in", func() bool { b, _ := os.ReadFile(input); return strings.Contains(string(b), "KEPT") })
}
