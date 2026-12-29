package peer_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
)

func receiptQueueLine(operation, content string) string {
	line, _ := json.Marshal(map[string]any{"type": "queue-operation", "operation": operation, "content": content})
	return string(line) + "\n"
}

func receiptWriteFile(path string, lines ...string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	for _, line := range lines {
		if _, err := f.WriteString(line); err != nil {
			return err
		}
	}
	return nil
}

func receiptTranscript(t *testing.T, initial ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := receiptWriteFile(path, initial...); err != nil {
		t.Fatal(err)
	}
	return path
}

func receiptAppend(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := receiptWriteFile(path, lines...); err != nil {
		t.Fatal(err)
	}
}

func TestObservePluginTranscriptFileQueueState(t *testing.T) {
	direct := `{"type":"user","origin":{"kind":"plugin","name":"persona","asUser":true},"message":{"content":"needle now"}}` + "\n"
	notUser := `{"type":"user","origin":{"kind":"plugin","name":"persona","asUser":false},"message":{"content":"needle now"}}` + "\n"
	quotedMarker := `{"type":"user","origin":{"kind":"human"},"message":{"content":"queue-operation needle"}}` + "\n"
	queuedCommand := `{"type":"attachment","attachment":{"type":"queued_command","prompt":"needle now"}}` + "\n"
	toolResult := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool-1","content":"done"}]}}` + "\n"
	toolImage := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aW1n"}}]}]}}` + "\n"
	userImage := `{"type":"user","message":{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aW1n"}}]}}` + "\n"
	metaUser := `{"type":"user","isMeta":true,"message":{"role":"user","content":"needle now"}}` + "\n"
	sidechainUser := `{"type":"user","isSidechain":true,"message":{"role":"user","content":"needle now"}}` + "\n"
	for _, tc := range []struct {
		name                                  string
		initial, after                        []string
		candidate, seen, alive, started, dupe bool
	}{
		{name: "live enqueue", after: []string{receiptQueueLine("enqueue", "needle now")}, candidate: true, seen: true, alive: true},
		{name: "direct plugin prompt", after: []string{direct}, seen: true},
		{name: "not an owner prompt", after: []string{notUser}},
		{name: "quoted queue marker", after: []string{quotedMarker}},
		{name: "unrelated uppercase record", after: []string{receiptQueueLine("enqueue", "UNRELATED 123")}},
		{name: "shared prefix is not ownership", after: []string{receiptQueueLine("enqueue", "needle now but different")}, seen: true},
		{name: "consumed by dequeue", after: []string{receiptQueueLine("enqueue", "needle now"), receiptQueueLine("dequeue", "")}, candidate: true, seen: true},
		{name: "older item consumed first", initial: []string{receiptQueueLine("enqueue", "OLDER")}, after: []string{receiptQueueLine("enqueue", "needle now"), receiptQueueLine("dequeue", "")}, candidate: true, seen: true, alive: true},
		{name: "same text is ambiguous", after: []string{receiptQueueLine("enqueue", "needle now"), receiptQueueLine("enqueue", "needle now")}, candidate: true, seen: true, alive: true, dupe: true},
		{name: "user starts after enqueue", after: []string{receiptQueueLine("enqueue", "needle now"), direct}, candidate: true, seen: true, alive: true, started: true},
		{name: "queued command starts after enqueue", after: []string{receiptQueueLine("enqueue", "needle now"), queuedCommand}, candidate: true, seen: true, alive: true, started: true},
		{name: "tool result does not start a turn", after: []string{receiptQueueLine("enqueue", "needle now"), toolResult}, candidate: true, seen: true, alive: true},
		{name: "tool image without an id does not start a turn", after: []string{receiptQueueLine("enqueue", "needle now"), toolImage}, candidate: true, seen: true, alive: true},
		{name: "direct user image starts a turn", after: []string{receiptQueueLine("enqueue", "needle now"), userImage}, candidate: true, seen: true, alive: true, started: true},
		{name: "meta user does not start a turn", after: []string{receiptQueueLine("enqueue", "needle now"), metaUser}, candidate: true, seen: true, alive: true},
		{name: "sidechain user does not start a turn", after: []string{receiptQueueLine("enqueue", "needle now"), sidechainUser}, candidate: true, seen: true, alive: true},
		{name: "non object records do not become operations", after: []string{`["queue-operation","enqueue","needle now"]` + "\n", `null` + "\n", receiptQueueLine("enqueue", "needle now")}, candidate: true, seen: true, alive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := receiptTranscript(t, tc.initial...)
			anchor := peer.NewTranscriptAnchor(path)
			receiptAppend(t, path, tc.after...)
			got := peer.ObservePluginTranscriptFile(anchor, "needle now")
			if got.Candidate != tc.candidate || got.Seen != tc.seen || got.Alive != tc.alive || got.Started != tc.started || got.Duplicate != tc.dupe {
				t.Fatalf("observation = %+v", got)
			}
			if !got.Consistent || !got.SameFile {
				t.Fatalf("file and queue checks = %+v", got)
			}
		})
	}
}

func TestObservePeerTranscriptFileRequiresCompleteBody(t *testing.T) {
	for _, tc := range []struct {
		name, actual string
		candidate    bool
	}{
		{name: "complete owner body", actual: "needle now", candidate: true},
		{name: "shared prefix only", actual: "needle now but different"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire, err := peer.Message("session", tc.actual)
			if err != nil {
				t.Fatal(err)
			}
			var message struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			}
			if err := json.Unmarshal(wire, &message); err != nil {
				t.Fatal(err)
			}
			path := receiptTranscript(t)
			anchor := peer.NewTranscriptAnchor(path)
			receiptAppend(t, path, receiptQueueLine("enqueue", message.Message.Content))
			got := peer.ObservePeerTranscriptFile(anchor, "needle now")
			if got.Candidate != tc.candidate || !got.Seen {
				t.Fatalf("peer observation = %+v", got)
			}
		})
	}
}

func TestObservePluginTranscriptFileRejectsReplacementAndShrink(t *testing.T) {
	t.Run("replacement", func(t *testing.T) {
		path := receiptTranscript(t, receiptQueueLine("enqueue", "OLDER"))
		anchor := peer.NewTranscriptAnchor(path)
		replacement := filepath.Join(filepath.Dir(path), "replacement.jsonl")
		if err := receiptWriteFile(replacement, receiptQueueLine("enqueue", "needle now")); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement, path); err != nil {
			t.Fatal(err)
		}
		got := peer.ObservePluginTranscriptFile(anchor, "needle now")
		if !got.Candidate || !got.Seen || !got.Alive || !got.Consistent || got.SameFile {
			t.Fatalf("replacement observation = %+v", got)
		}
	})

	t.Run("shrink", func(t *testing.T) {
		path := receiptTranscript(t, receiptQueueLine("enqueue", "a long record written before the send"))
		anchor := peer.NewTranscriptAnchor(path)
		if err := os.Truncate(path, 0); err != nil {
			t.Fatal(err)
		}
		receiptAppend(t, path, receiptQueueLine("enqueue", "needle now"))
		got := peer.ObservePluginTranscriptFile(anchor, "needle now")
		if !got.Candidate || !got.Seen || !got.Alive || !got.Consistent || got.SameFile {
			t.Fatalf("shrink observation = %+v", got)
		}
	})
}

func TestObservePluginTranscriptFileConcurrentAppend(t *testing.T) {
	path := receiptTranscript(t, receiptQueueLine("enqueue", "OLDER"))
	anchor := peer.NewTranscriptAnchor(path)
	ctx, cancel := context.WithCancel(context.Background())
	wrote := make(chan struct{})
	release := make(chan struct{})
	errs := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := receiptWriteFile(path, receiptQueueLine("enqueue", "needle now")); err != nil {
			errs <- err
			return
		}
		close(wrote)
		select {
		case <-release:
		case <-ctx.Done():
			return
		}
		if err := receiptWriteFile(path, `{"type":"user","origin":{"kind":"plugin","name":"persona","asUser":true},"message":{"content":"needle now"}}`+"\n"); err != nil {
			errs <- err
		}
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("append worker did not stop")
		}
	})
	select {
	case <-wrote:
	case <-time.After(2 * time.Second):
		t.Fatal("enqueue was not written")
	}
	before := peer.ObservePluginTranscriptFile(anchor, "needle now")
	if !before.Alive || before.Started {
		t.Fatalf("between enqueue and start = %+v", before)
	}
	close(release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("append worker did not finish")
	}
	select {
	case err := <-errs:
		t.Fatalf("append worker: %v", err)
	default:
	}
	after := peer.ObservePluginTranscriptFile(anchor, "needle now")
	if !after.Started {
		t.Fatalf("after the user record = %+v", after)
	}
	cancel()
}

func TestPluginTranscriptCursorIncrementalRounds(t *testing.T) {
	path := receiptTranscript(t, receiptQueueLine("enqueue", "OLDER"))
	anchor := peer.NewTranscriptAnchor(path)
	cursor := peer.NewPluginTranscriptCursor("needle now")
	initial := cursor.Observe(anchor)
	if initial.Seen || !initial.Consistent || !initial.SameFile {
		t.Fatalf("baseline = %+v", initial)
	}
	line := receiptQueueLine("enqueue", "needle now")
	receiptAppend(t, path, line[:len(line)-1])
	if got := cursor.Observe(anchor); got.Seen {
		t.Fatalf("partial record was delivered: %+v", got)
	}
	receiptAppend(t, path, "\n")
	live := cursor.Observe(anchor)
	if !live.Candidate || !live.Seen || !live.Alive || live.Started || !live.Consistent || !live.SameFile {
		t.Fatalf("completed append = %+v", live)
	}
	receiptAppend(t, path, `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool-1","content":"done"}]}}`+"\n")
	if got := cursor.Observe(anchor); !got.Alive || got.Started {
		t.Fatalf("tool result round = %+v", got)
	}
	receiptAppend(t, path, receiptQueueLine("dequeue", ""))
	if got := cursor.Observe(anchor); !got.Alive {
		t.Fatalf("older queue item was not consumed first: %+v", got)
	}
	receiptAppend(t, path, receiptQueueLine("dequeue", ""))
	if got := cursor.Observe(anchor); got.Alive || !got.Consistent {
		t.Fatalf("candidate consumption = %+v", got)
	}
}

func TestPluginTranscriptCursorRebuildsAfterFileChanges(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, path string)
	}{
		{name: "shrink", prepare: func(t *testing.T, path string) {
			if err := os.Truncate(path, 0); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "replacement", prepare: func(t *testing.T, path string) {
			replacement := filepath.Join(filepath.Dir(path), "replacement.jsonl")
			if err := receiptWriteFile(replacement); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(replacement, path); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := receiptTranscript(t, receiptQueueLine("enqueue", "OLDER"))
			anchor := peer.NewTranscriptAnchor(path)
			cursor := peer.NewPluginTranscriptCursor("needle now")
			if got := cursor.Observe(anchor); !got.Consistent || !got.SameFile {
				t.Fatalf("baseline = %+v", got)
			}
			tc.prepare(t, path)
			empty := cursor.Observe(anchor)
			if empty.Seen || empty.Candidate || !empty.Consistent || empty.SameFile {
				t.Fatalf("reset read = %+v", empty)
			}
			receiptAppend(t, path, receiptQueueLine("enqueue", "needle now"), receiptQueueLine("dequeue", ""))
			got := cursor.Observe(anchor)
			if !got.Candidate || !got.Seen || got.Alive || !got.Consistent || got.SameFile {
				t.Fatalf("rebuilt observation = %+v", got)
			}
		})
	}
}

func TestPluginTranscriptCursorFollowsNewPath(t *testing.T) {
	oldPath := receiptTranscript(t, receiptQueueLine("enqueue", "OLDER"))
	anchor := peer.NewTranscriptAnchor(oldPath)
	cursor := peer.NewPluginTranscriptCursor("needle now")
	if got := cursor.Observe(anchor); !got.Consistent || !got.SameFile {
		t.Fatalf("old path baseline = %+v", got)
	}
	newPath := receiptTranscript(t, `{"type":"user","origin":{"kind":"plugin","name":"persona","asUser":true},"message":{"content":"needle now"}}`+"\n")
	anchor.Path = newPath
	got := cursor.Observe(anchor)
	if !got.Seen || got.Candidate || got.SameFile || !got.Consistent {
		t.Fatalf("new path observation = %+v", got)
	}
}

func TestObserveTranscriptFileReadError(t *testing.T) {
	anchor := peer.NewTranscriptAnchor(filepath.Join(t.TempDir(), "missing.jsonl"))
	got := peer.ObservePeerTranscriptFile(anchor, "needle")
	if got.Seen || got.Consistent || got.SameFile {
		t.Fatalf("missing transcript = %+v", got)
	}
}

func TestObserveTranscriptFileAttributesOlderAbsorption(t *testing.T) {
	olderQueuedCmd := `{"type":"attachment","attachment":{"type":"queued_command","commandMode":"prompt","prompt":"OLDER A"}}` + "\n"
	olderUser := `{"type":"user","origin":{"kind":"human"},"message":{"role":"user","content":"OLDER A"}}` + "\n"
	candidateQueuedCmd := `{"type":"attachment","attachment":{"type":"queued_command","commandMode":"prompt","prompt":"needle now"}}` + "\n"
	candidateUser := `{"type":"user","origin":{"kind":"plugin","name":"persona","asUser":true},"message":{"role":"user","content":"needle now"}}` + "\n"
	taskNotification := `{"type":"attachment","attachment":{"type":"queued_command","commandMode":"task-notification","prompt":"<task-notification><summary>done</summary></task-notification>"}}` + "\n"

	for _, tc := range []struct {
		name           string
		initial, after []string
		wantAlive      bool
		wantStarted    bool
	}{
		{
			name:        "older queued_command before dequeue keeps candidate live",
			initial:     []string{receiptQueueLine("enqueue", "OLDER A")},
			after:       []string{receiptQueueLine("enqueue", "needle now"), olderQueuedCmd},
			wantAlive:   true,
			wantStarted: false,
		},
		{
			name:        "older queued_command after dequeue keeps candidate live",
			initial:     []string{receiptQueueLine("enqueue", "OLDER A")},
			after:       []string{receiptQueueLine("enqueue", "needle now"), receiptQueueLine("dequeue", ""), olderQueuedCmd},
			wantAlive:   true,
			wantStarted: false,
		},
		{
			name:        "older user turn keeps candidate live",
			initial:     []string{receiptQueueLine("enqueue", "OLDER A")},
			after:       []string{receiptQueueLine("enqueue", "needle now"), receiptQueueLine("dequeue", ""), olderUser},
			wantAlive:   true,
			wantStarted: false,
		},
		{
			name:        "task notification queued_command does not start candidate",
			after:       []string{receiptQueueLine("enqueue", "needle now"), taskNotification},
			wantAlive:   true,
			wantStarted: false,
		},
		{
			name:        "candidate queued_command after older absorption marks candidate started",
			initial:     []string{receiptQueueLine("enqueue", "OLDER A")},
			after:       []string{receiptQueueLine("enqueue", "needle now"), receiptQueueLine("dequeue", ""), olderQueuedCmd, candidateQueuedCmd},
			wantAlive:   true,
			wantStarted: true,
		},
		{
			name:        "candidate user turn after older absorption marks candidate started",
			initial:     []string{receiptQueueLine("enqueue", "OLDER A")},
			after:       []string{receiptQueueLine("enqueue", "needle now"), receiptQueueLine("dequeue", ""), olderQueuedCmd, candidateUser},
			wantAlive:   true,
			wantStarted: true,
		},
		{
			name:        "unattributed second older queued_command fails closed",
			initial:     []string{receiptQueueLine("enqueue", "OLDER A")},
			after:       []string{receiptQueueLine("enqueue", "needle now"), receiptQueueLine("dequeue", ""), olderQueuedCmd, olderQueuedCmd},
			wantAlive:   true,
			wantStarted: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := receiptTranscript(t, tc.initial...)
			anchor := peer.NewTranscriptAnchor(path)
			receiptAppend(t, path, tc.after...)
			got := peer.ObservePluginTranscriptFile(anchor, "needle now")
			if !got.Candidate || !got.Seen || !got.Consistent || !got.SameFile || got.Duplicate {
				t.Fatalf("unexpected metadata: %+v", got)
			}
			if got.Alive != tc.wantAlive || got.Started != tc.wantStarted {
				t.Fatalf("alive=%v started=%v, want alive=%v started=%v (%+v)", got.Alive, got.Started, tc.wantAlive, tc.wantStarted, got)
			}
		})
	}
}

func TestObservePeerTranscriptFileAttributesOlderPeerAbsorption(t *testing.T) {
	peerContent := func(text string) string {
		t.Helper()
		wire, err := peer.Message("session", text)
		if err != nil {
			t.Fatal(err)
		}
		var msg struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal(wire, &msg); err != nil {
			t.Fatal(err)
		}
		return msg.Message.Content
	}
	olderEnvelope := peerContent("older peer message")
	candidateEnvelope := peerContent("needle now")
	olderAbsorb := `{"type":"attachment","attachment":{"type":"queued_command","commandMode":"prompt","origin":{"kind":"peer","name":"Persona","body":"older peer message"},"prompt":"older peer message"}}` + "\n"
	candidateAbsorb := `{"type":"attachment","attachment":{"type":"queued_command","commandMode":"prompt","origin":{"kind":"peer","name":"Persona","body":"needle now"},"prompt":"needle now"}}` + "\n"

	path := receiptTranscript(t, receiptQueueLine("enqueue", olderEnvelope))
	anchor := peer.NewTranscriptAnchor(path)
	receiptAppend(t, path, receiptQueueLine("enqueue", candidateEnvelope), receiptQueueLine("dequeue", ""), olderAbsorb)

	got := peer.ObservePeerTranscriptFile(anchor, "needle now")
	if !got.Candidate || !got.Seen || !got.Alive || got.Started || !got.Consistent || !got.SameFile {
		t.Fatalf("older peer absorption should keep candidate live: %+v", got)
	}

	receiptAppend(t, path, candidateAbsorb)
	got = peer.ObservePeerTranscriptFile(anchor, "needle now")
	if !got.Started {
		t.Fatalf("candidate peer absorption should mark candidate started: %+v", got)
	}
}

func TestObserveTranscriptFileBoundedLargeHistoryNoFullReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large.jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	// Put an old enqueue at byte 0 followed by 4 MiB of multi-MB image lines.
	if _, err := f.WriteString(receiptQueueLine("enqueue", "ancient item")); err != nil {
		f.Close()
		t.Fatal(err)
	}
	blob := strings.Repeat("B", 1<<20)
	bigLine := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool-big","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + blob + `"}}]}]}}` + "\n"
	for range 4 {
		if _, err := f.WriteString(bigLine); err != nil {
			f.Close()
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	anchor := peer.NewTranscriptAnchor(path)
	receiptAppend(t, path, receiptQueueLine("enqueue", "needle now"))

	// Measure heap bytes allocated per cold observation; full replay allocates > 8 MiB.
	const runs = 5
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range runs {
		got := peer.ObservePluginTranscriptFile(anchor, "needle now")
		if !got.Candidate || !got.Seen || !got.Alive || got.Started || !got.Consistent || !got.SameFile {
			t.Fatalf("observation = %+v", got)
		}
	}
	runtime.ReadMemStats(&after)
	bytesPerRun := (after.TotalAlloc - before.TotalAlloc) / runs
	if bytesPerRun > 256<<10 {
		t.Fatalf("cold observation over 4 MiB history allocated %d bytes/run, expected bounded scan (<= %d)", bytesPerRun, 256<<10)
	}
}

func TestObserveTranscriptFileContextCancellationFailClosed(t *testing.T) {
	path := receiptTranscript(t, receiptQueueLine("enqueue", "OLDER"))
	anchor := peer.NewTranscriptAnchor(path)
	receiptAppend(t, path, receiptQueueLine("enqueue", "needle now"))

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	obs := peer.ObservePluginTranscriptFileContext(cancelled, anchor, "needle now")
	if obs.Consistent || obs.Checkpoint() != nil {
		t.Fatalf("cancelled observation must fail closed: %+v", obs)
	}

	// A cancelled poll on a reused cursor must fail closed without poisoning a later live poll.
	cursor := peer.NewPluginTranscriptCursor("needle now")
	gotCancelled := cursor.ObserveContext(cancelled, anchor)
	if gotCancelled.Consistent || gotCancelled.Checkpoint() != nil {
		t.Fatalf("cancelled cursor poll must fail closed: %+v", gotCancelled)
	}
	gotLive := cursor.ObserveContext(context.Background(), anchor)
	if !gotLive.Candidate || !gotLive.Seen || !gotLive.Alive || gotLive.Started || !gotLive.Consistent || !gotLive.SameFile || gotLive.Checkpoint() == nil {
		t.Fatalf("live poll after cancelled poll = %+v", gotLive)
	}
}

func TestObserveTranscriptFileCheckpointReuseAndRejection(t *testing.T) {
	path := receiptTranscript(t, receiptQueueLine("enqueue", "OLDER"))
	anchor1 := peer.NewTranscriptAnchor(path)
	receiptAppend(t, path, receiptQueueLine("enqueue", "first"))
	obs1 := peer.ObservePluginTranscriptFile(anchor1, "first")
	cp := obs1.Checkpoint()
	if cp == nil {
		t.Fatalf("expected checkpoint from consistent observation: %+v", obs1)
	}

	// Reusing checkpoint across sends preserves earlier queue slots (OLDER + first).
	anchor2 := peer.NewTranscriptAnchor(path)
	anchor2.Checkpoint = cp
	receiptAppend(t, path, receiptQueueLine("enqueue", "second"), receiptQueueLine("dequeue", ""), receiptQueueLine("dequeue", ""))
	obs2 := peer.ObservePluginTranscriptFile(anchor2, "second")
	if !obs2.Candidate || !obs2.Alive || obs2.Started || !obs2.Consistent || !obs2.SameFile {
		t.Fatalf("checkpointed second observation = %+v", obs2)
	}

	// A checkpoint from a different file must not leak old queue slots into another transcript.
	other := receiptTranscript(t)
	otherAnchor := peer.NewTranscriptAnchor(other)
	otherAnchor.Checkpoint = cp
	receiptAppend(t, other, receiptQueueLine("enqueue", "second"), receiptQueueLine("dequeue", ""))
	otherObs := peer.ObservePluginTranscriptFile(otherAnchor, "second")
	if !otherObs.Candidate || otherObs.Alive || !otherObs.Consistent || !otherObs.SameFile {
		t.Fatalf("foreign checkpoint leaked queue state: %+v", otherObs)
	}
}

func TestObserveTranscriptFileAttributesSourceUUIDAndFoldedDrafts(t *testing.T) {
	olderEnq := `{"type":"queue-operation","uuid":"q-older","operation":"enqueue","content":"[Pasted text #1 +5 lines]"}` + "\n"
	candEnq := `{"type":"queue-operation","uuid":"q-cand","operation":"enqueue","content":"needle now"}` + "\n"
	olderAbsorb := `{"type":"attachment","attachment":{"type":"queued_command","commandMode":"prompt","source_uuid":"q-older","prompt":"expanded text for older paste"}}` + "\n"
	candAbsorb := `{"type":"attachment","attachment":{"type":"queued_command","commandMode":"prompt","source_uuid":"q-cand","prompt":"needle now"}}` + "\n"

	path := receiptTranscript(t, olderEnq)
	anchor := peer.NewTranscriptAnchor(path)
	receiptAppend(t, path, candEnq, receiptQueueLine("dequeue", ""), olderAbsorb)

	got := peer.ObservePluginTranscriptFile(anchor, "needle now")
	if !got.Candidate || !got.Alive || got.Started || !got.Consistent || !got.SameFile {
		t.Fatalf("older source_uuid absorption should keep candidate live: %+v", got)
	}

	receiptAppend(t, path, candAbsorb)
	got = peer.ObservePluginTranscriptFile(anchor, "needle now")
	if !got.Started {
		t.Fatalf("candidate source_uuid absorption should mark candidate started: %+v", got)
	}

	// Folded candidate whose expanded text does not match any older entry still fails closed.
	foldedPath := receiptTranscript(t, receiptQueueLine("enqueue", "OLDER"))
	foldedAnchor := peer.NewTranscriptAnchor(foldedPath)
	receiptAppend(t, foldedPath,
		receiptQueueLine("enqueue", "[Pasted text #7 +2 lines]"),
		`{"type":"attachment","attachment":{"type":"queued_command","commandMode":"prompt","prompt":"expanded folded candidate text"}}`+"\n",
	)
	foldedObs := peer.ObservePluginTranscriptFile(foldedAnchor, "[Pasted text #7 +2 lines]")
	if !foldedObs.Candidate || !foldedObs.Started {
		t.Fatalf("unattributed expanded folded candidate must fail closed as started: %+v", foldedObs)
	}
}
