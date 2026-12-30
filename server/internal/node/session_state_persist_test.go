//go:build !node_shard || node_session

package node

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// An older record whose persistence is blocked must not reach the durable store after a newer launcher switch. Every
// writer releases state.mu around the callback so reads can proceed, while the persistence sequence keeps the switch
// from committing and writing ahead of the older callback.
func TestStatePersistenceSerializesOlderWritesBeforeSwitches(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000867"
	started := time.Now().UTC()
	older := sessionState{Launcher: "older-launcher", Model: "older-model", Cwd: "/older", Pane: "older-pane",
		StartedAt: started, ModelRecovery: &proto.ModelRecovery{From: "configured-model", To: "recovery-model"}}
	newer := sessionState{Launcher: "newer-launcher", Model: "newer-model", Cwd: "/newer", Pane: "newer-pane",
		StartedAt: started.Add(time.Minute)}
	tests := []struct {
		name       string
		writeOlder func(*stateFile)
	}{
		{name: "put", writeOlder: func(s *stateFile) { s.put(id, older) }},
		{name: "update", writeOlder: func(s *stateFile) {
			s.update(id, func(v *sessionState) bool { v.AppMode = "older-mode"; return true })
		}},
		{name: "adoptSwitch", writeOlder: func(s *stateFile) { s.adoptSwitch(id, switchHandoff{record: older}) }},
		{name: "undoLaunchSwitch", writeOlder: func(s *stateFile) { s.undoLaunchSwitch(id, launchRestoreOf(older), true, "") }},
		{name: "setUltracode", writeOlder: func(s *stateFile) {
			s.setUltracode(id, ultracodeRecord{Since: started, Value: ultraBool(true), At: started})
		}},
		{name: "bindPane", writeOlder: func(s *stateFile) {
			s.recordBinding(id, older.Pane, func(record func(time.Time)) string {
				record(started)
				return "initial-pane"
			})
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newState()
			initial := older
			initial.Launcher, initial.Model, initial.Cwd, initial.Pane = "initial-launcher", "initial-model", "/initial", "initial-pane"
			s.Sessions[id] = initial

			oldStarted := make(chan struct{})
			releaseOld := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(releaseOld) })
			defer unblock()
			var mu sync.Mutex
			var callbacks atomic.Int32
			var durable []sessionState
			s.persist = func(_ string, v sessionState) {
				if callbacks.Add(1) == 1 {
					close(oldStarted)
					<-releaseOld
				}
				mu.Lock()
				durable = append(durable, v)
				mu.Unlock()
			}

			oldDone := make(chan struct{})
			go func() { tc.writeOlder(s); close(oldDone) }()
			awaitState(t, oldStarted, "the older write did not reach persistence")
			secondCalling := make(chan struct{})
			secondDone := make(chan struct{})
			go func() {
				close(secondCalling)
				s.adoptSwitch(id, switchHandoff{record: newer})
				close(secondDone)
			}()
			<-secondCalling
			select {
			case <-secondDone: // the unordered implementation commits and persists the switch here
			case <-time.After(200 * time.Millisecond): // a serialized switch waits for the older callback
			}

			readDone := make(chan struct{})
			go func() { s.get(id); close(readDone) }()
			awaitState(t, readDone, "a state read blocked behind the older persistence callback")
			unblock()
			awaitState(t, oldDone, "the older write did not finish")
			awaitState(t, secondDone, "the switch write did not finish")

			memory, _ := s.get(id)
			requireLaunchState(t, "memory", memory, newer)
			if memory.ModelRecovery == nil || memory.ModelRecovery.To != "recovery-model" {
				t.Fatalf("the switch lost model recovery: %+v", memory.ModelRecovery)
			}
			if len(durable) != 2 { // both writers are done
				t.Fatalf("persistence callback count = %d, want 2", len(durable))
			}
			last := durable[1]
			requireLaunchState(t, "durable", last, memory)
			reloaded := newState()
			reloaded.merge(map[string]sessionState{id: last})
			restored, _ := reloaded.get(id)
			requireLaunchState(t, "reloaded", restored, memory)
		})
	}
}

func awaitState(t *testing.T, done <-chan struct{}, failure string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal(failure)
	}
}

// The persistence callback runs after the node and record locks are released but while the persistence lock is held:
// a second operation waiting for the node lock enters and already sees the new row, and the callback itself can take
// the node and record locks but not the persistence lock.
func TestBindingAndScanCommitBeforeUnlock(t *testing.T) {
	check := func(n *Node, id, pane string) func() {
		done := make(chan struct{})
		return func() {
			defer close(done)
			if !n.mu.TryLock() {
				t.Error("node lock still held while persisting")
				return
			}
			n.mu.Unlock()
			if !n.state.mu.TryLock() {
				t.Error("record lock still held while persisting")
				return
			}
			n.state.mu.Unlock()
			if n.state.persistMu.TryLock() {
				n.state.persistMu.Unlock()
				t.Error("persistence lock was released before the callback finished")
			}
			read := make(chan struct{})
			go func() {
				n.mu.Lock()
				defer n.mu.Unlock()
				st, ok := n.state.get(id)
				if !ok || st.Pane != pane {
					t.Errorf("node-lock reader saw %+v ok=%v, want pane %q", st, ok, pane)
				}
				close(read)
			}()
			awaitState(t, read, "a second node-lock operation did not enter during persistence")
		}
	}
	t.Run("binding", func(t *testing.T) {
		n, _ := testNode(t)
		n.state.put(sidA, sessionState{Launcher: "claude", Pane: "old:pane", StartedAt: time.Now().Add(-time.Hour)})
		var once sync.Once
		checked := make(chan struct{})
		n.state.persist = func(id string, _ sessionState) {
			if id != sidA {
				return
			}
			once.Do(func() {
				check(n, sidA, "w1:p1")()
				close(checked)
			})
		}
		n.bindPaneSeen("w1:p1", sidA, time.Now)
		awaitState(t, checked, "binding did not persist")
	})
	t.Run("scan commit", func(t *testing.T) {
		now := time.Now()
		n, _, found, a := cursorStartScanNode(t, cursorTaskStart(now))
		var once sync.Once
		checked := make(chan struct{})
		n.state.persist = func(id string, _ sessionState) {
			if id != found {
				return
			}
			once.Do(func() {
				check(n, found, cursorPane)()
				close(checked)
			})
		}
		after := cursorJudgeCommit(t, n, map[string]host.Agent{found: a})
		for _, fn := range after {
			fn()
		}
		awaitState(t, checked, "scan handover did not persist")
	})
}

func requireLaunchState(t *testing.T, where string, got, want sessionState) {
	t.Helper()
	if got.Launcher != want.Launcher || got.Model != want.Model || got.Cwd != want.Cwd || got.Pane != want.Pane {
		t.Fatalf("%s launch state = {%q %q %q %q}, want {%q %q %q %q}", where,
			got.Launcher, got.Model, got.Cwd, got.Pane, want.Launcher, want.Model, want.Cwd, want.Pane)
	}
}

type stateRPCBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *stateRPCBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

// statePuts decodes the records of the state.put notifications written so far.
func (b *stateRPCBuffer) statePuts(t *testing.T) (puts []sessionState) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	for line := range bytes.Lines(b.b.Bytes()) {
		var event struct {
			Event  string
			Params struct{ State sessionState }
		}
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatalf("decode RPC line: %v", err)
		}
		if event.Event == "state.put" {
			puts = append(puts, event.Params.State)
		}
	}
	return puts
}

// This uses the production Node.persistState and rpc.Peer.Notify path. The old record is still being JSON-encoded
// when the smaller switch record reaches the writer semaphore; the semaphore alone does not restore mutation order.
func TestStatePersistenceOrdersActualRPCNotifications(t *testing.T) {
	wire := new(stateRPCBuffer)
	n := &Node{state: newState()}
	n.peer = rpc.New("n", wire)
	n.state.persist = n.persistState
	const id = "00000000-0000-4000-8000-000000000001"
	n.state.Sessions[id] = sessionState{Launcher: "initial", Cwd: "/tmp", StartedAt: time.Now()}
	old := sessionState{Launcher: "claude", Model: "claude-sonnet-5-5", Cwd: "/tmp", StartedAt: time.Now(),
		PendingHandoff: &recordwire.Handoff{Text: strings.Repeat("handoff", 4<<20)}}
	oldDone := make(chan struct{})
	go func() {
		n.state.put(id, old)
		close(oldDone)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		current, _ := n.state.get(id)
		if current.Launcher == "claude" {
			break // put committed its old snapshot and released state.mu
		}
		if time.Now().After(deadline) {
			t.Fatal("the older put did not commit its in-memory snapshot")
		}
		runtime.Gosched()
	}
	n.state.adoptSwitch(id, switchHandoff{record: sessionState{Launcher: "codex", Model: "gpt-5.3-codex", Cwd: "/private/tmp",
		StartedAt: old.StartedAt.Add(time.Minute)}})
	<-oldDone
	current, _ := n.state.get(id)
	if current.Launcher != "codex" {
		t.Fatalf("in-memory launcher = %q, want codex", current.Launcher)
	}
	puts := wire.statePuts(t)
	if len(puts) != 2 {
		t.Fatalf("state.put count = %d, want 2", len(puts))
	}
	if puts[1].Launcher != current.Launcher {
		t.Fatalf("wire leaves durable launcher %q; memory has %q", puts[1].Launcher, current.Launcher)
	}
}

// TestClaudeResumeKeepsInterveningChanges covers the three interleavings of a resumed Claude start with a pick or an
// ultracode dismissal written meanwhile, in one table with a shared fixture. One row goes through the real Claude start
// entry and blocks inside host tab creation; the others drive the record lock and the blocked persistence commit. The
// field/identity rules themselves are tested in sessionexec/record.
func TestClaudeResumeKeepsInterveningChanges(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000031"
	at := startPlace{pane: "w1:p1"}
	base := time.Unix(100, 0).UTC()
	pick := func(add time.Duration, model string) *recordwire.QueuedModel {
		return &recordwire.QueuedModel{QueuedModel: proto.QueuedModel{Model: model, At: base.Add(add)}}
	}
	seedRow := func(n *Node, model *recordwire.QueuedModel) {
		n.state.Sessions[id] = sessionState{Launcher: "claude", Cwd: "/w", StartedAt: base, DispatchReadonly: true, PendingModel: model}
	}
	// persistRow checks the start write equals the in-memory row at commit time and captures it.
	persistRow := func(s *stateFile, captured *sessionState) {
		s.persist = func(wantID string, v sessionState) {
			if wantID != id {
				return
			}
			if cur, ok := s.get(wantID); !ok || !reflect.DeepEqual(v, cur) {
				t.Errorf("the start write %+v differs from the in-memory row %+v", v, cur)
			}
			*captured = v
		}
	}
	startClaude := func(n *Node, p *resumePick) bool {
		return n.state.startClaude(t.Context(), id, func(string) string { return id }, at,
			"claude", "/w", modelExecution{Model: "claude"}, claudeStartFacts{readonly: true, resume: p})
	}
	bookWith := func(n *Node, model *recordwire.QueuedModel) *switchShare {
		sh := n.switches()
		sh.mu.Lock()
		if sh.queuedModels == nil {
			sh.queuedModels = map[string]*recordwire.QueuedModel{}
		}
		if model != nil {
			sh.queuedModels[id] = model
		}
		sh.mu.Unlock()
		return sh
	}

	tests := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"duringNewTab/realEntry", func(t *testing.T) {
			// The real Claude start entry blocks inside the host's tab creation while the selection is changed and the
			// ultracode prompt dismissed; the pre-tab capture must win on release.
			n, f, home := herdrNode(t)
			if err := n.writeClaudeConfig(); err != nil {
				t.Fatal(err)
			}
			withLoginShellConfigDir(t, "", true)
			withShellLaunchers(t)
			cwd := mkdir(t, filepath.Join(home, "proj"))
			writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour),
				`{"type":"user","cwd":"`+cwd+`","message":{"role":"user","content":"hi"},"uuid":"u1"}`)
			f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
			f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"foreground_processes": []any{}}})
			s := n.state
			s.Sessions[sidA] = sessionState{Launcher: "claude", Cwd: cwd, StartedAt: base,
				PendingModel: pick(time.Second, "opus"), DispatchReadonly: true}
			f.reply("workspace.list", map[string]any{"workspaces": []any{}})
			entered := make(chan struct{})
			release := make(chan struct{})
			var enterOnce sync.Once
			f.handle("workspace.create", func(map[string]any) any {
				enterOnce.Do(func() { close(entered) })
				<-release
				return map[string]any{
					"workspace": map[string]any{"workspace_id": "w7"},
					"tab":       map[string]any{"tab_id": "w7:t1"},
					"root_pane": map[string]any{"pane_id": "w7:p1"},
				}
			})
			var mu sync.Mutex
			released := false
			written := make(chan sessionState, 1)
			var firstOnce sync.Once
			s.persist = func(wantID string, v sessionState) {
				if wantID != sidA {
					return
				}
				mu.Lock()
				open := released
				mu.Unlock()
				if !open {
					return
				}
				firstOnce.Do(func() {
					if cur, ok := s.get(wantID); !ok || !reflect.DeepEqual(v, cur) {
						t.Errorf("the start write %+v differs from the in-memory row %+v", v, cur)
					}
					written <- v
				})
			}
			startCtx, cancelStart := context.WithCancel(t.Context())
			defer cancelStart()
			reqDone := make(chan error, 1)
			go func() {
				launch, err := n.launcherFor(n.startKind(startCtx))
				if err != nil {
					reqDone <- err
					return
				}
				_, err = n.claudeOwner("claude").Start(&claudeStartRequest{
					Ctx: startCtx, Cwd: cwd, Launcher: "claude", Resume: sidA,
					ResumeWithTranscript: true, Launch: launch,
					Execution: modelExecution{Model: "claude"},
				})
				reqDone <- err
			}()
			select {
			case <-entered:
			case err := <-reqDone:
				t.Fatalf("the start returned before tab creation: %v", err)
			case <-time.After(5 * time.Second):
				select {
				case err := <-reqDone:
					t.Fatalf("the start did not reach tab creation: %v", err)
				default:
					t.Fatal("the start did not reach tab creation")
				}
			}
			b := pick(2*time.Second, "opus")
			if !s.queueModel(sidA, b) {
				t.Fatal("queue replacement failed")
			}
			if !s.setUltracode(sidA, ultracodeRecord{Since: base, Value: ultraBool(true), LostDismissed: true}) {
				t.Fatal("ultracode dismiss failed")
			}
			mu.Lock()
			released = true
			mu.Unlock()
			close(release)
			var row sessionState
			select {
			case row = <-written:
			case <-time.After(10 * time.Second):
				t.Fatal("the start did not write its record after tab creation")
			}
			cancelStart()
			select {
			case err := <-reqDone:
				if err != nil {
					t.Logf("the start ended after the record write: %v", err)
				}
			case <-time.After(5 * time.Second):
				// The start may still be in shell readiness against the fake host; the record write under test is done.
			}
			if row.PendingModel != b || row.PendingModel.Error != "" {
				t.Fatalf("the newer instance was failed or replaced: %+v", row.PendingModel)
			}
			if row.Ultracode == nil || !row.Ultracode.LostDismissed || row.Ultracode.LostAt != nil {
				t.Fatalf("the dismissed prompt was revived: %+v", row.Ultracode)
			}
			if !row.DispatchReadonly {
				t.Fatal("the read-only permission was weakened")
			}
		}},
		{"waitingForRecordWrite/replaced", func(t *testing.T) {
			n, _ := testNode(t)
			a := pick(time.Second, "opus")
			sh := bookWith(n, a)
			p := n.resumeSelection(id, modelPickCredential{})
			b := pick(2*time.Second, "opus")
			sh.mu.Lock()
			sh.queuedModels[id] = b // book changes before the record lock is taken
			sh.mu.Unlock()
			var sent sessionState
			persistRow(n.state, &sent)
			clear := startClaude(n, p)
			got, ok := n.state.get(id)
			if !ok {
				t.Fatal("the memory pick start created no row")
			}
			if got.PendingModel != nil {
				t.Fatalf("the stored pick was written: %+v", got.PendingModel)
			}
			sh.mu.Lock()
			mem := sh.queuedModels[id]
			sh.mu.Unlock()
			if mem != b || mem.Error != "" {
				t.Fatalf("the shared book kept %p, want the newer pointer %p", mem, b)
			}
			if clear {
				n.finishResumePick(id, a)
			}
		}},
		{"waitingForRecordWrite/cancelled", func(t *testing.T) {
			n, _ := testNode(t)
			sh := bookWith(n, pick(time.Second, "opus"))
			p := n.resumeSelection(id, modelPickCredential{})
			sh.mu.Lock()
			delete(sh.queuedModels, id) // book changes before the record lock is taken
			sh.mu.Unlock()
			var sent sessionState
			persistRow(n.state, &sent)
			startClaude(n, p)
			got, ok := n.state.get(id)
			if !ok || got.PendingModel != nil {
				t.Fatalf("cancellation not inherited: ok=%v model=%+v", ok, got.PendingModel)
			}
			sh.mu.Lock()
			mem := sh.queuedModels[id]
			sh.mu.Unlock()
			if mem != nil {
				t.Fatalf("the cancelled memory pick stayed: %+v", mem)
			}
		}},
		{"waitingForRecordWrite/unchanged", func(t *testing.T) {
			n, _ := testNode(t)
			a := pick(time.Second, "opus")
			sh := bookWith(n, a)
			p := n.resumeSelection(id, modelPickCredential{})
			var sent sessionState
			persistRow(n.state, &sent)
			clear := startClaude(n, p)
			got, ok := n.state.get(id)
			if !ok || got.PendingModel == nil || got.PendingModel.Error == "" {
				t.Fatalf("the captured memory pick was not failed: ok=%v %+v", ok, got.PendingModel)
			}
			if !clear {
				t.Fatal("the committed failed pick should report as clearable")
			}
			n.finishResumePick(id, a)
			sh.mu.Lock()
			left := sh.queuedModels[id]
			sh.mu.Unlock()
			if left != nil {
				t.Fatal("the settled memory pick was not removed")
			}
		}},
		{"afterRecordCommit", func(t *testing.T) {
			n, _ := testNode(t)
			a := pick(time.Second, "opus")
			seedRow(n, a)
			p := n.resumeSelection(id, modelPickCredential{pick: a})
			committed := make(chan struct{})
			release := make(chan struct{})
			var sent sessionState
			n.state.persist = func(_ string, v sessionState) {
				sent = v
				close(committed)
				<-release
			}
			done := make(chan bool, 1)
			go func() { done <- startClaude(n, p) }()
			<-committed
			other, _ := testNode(t)
			other.share.Store(n.switches())
			sh := n.switches()
			b := pick(2*time.Second, "opus")
			other.putQueuedModel(id, b) // the other connection writes through the shared switch book
			sh.mu.Lock()
			if sh.modelRetries == nil {
				sh.modelRetries = map[string]queuedModelRetry{}
			}
			sh.modelRetries[id] = queuedModelRetry{at: b.At, status: proto.StatusIdle}
			sh.mu.Unlock()
			close(release)
			clear := <-done
			if sent.PendingModel == nil || sent.PendingModel.Error == "" || sent.PendingModel.Model != "opus" {
				t.Fatalf("the commit write did not carry only the captured failed pick: %+v", sent.PendingModel)
			}
			if cur, ok := n.state.get(id); !ok || !reflect.DeepEqual(sent, cur) {
				t.Fatalf("the commit write %+v differs from the in-memory row %+v", sent, cur)
			}
			if !clear {
				t.Fatal("the committed failed pick should report as clearable")
			}
			n.finishResumePick(id, a) // late cleanup must leave the newer instance and its retry
			if sh.queuedModels[id] != b {
				t.Fatalf("the newer memory pick was removed: %+v", sh.queuedModels[id])
			}
			if retry, ok := sh.modelRetries[id]; !ok || retry.at != b.At {
				t.Fatalf("the newer retry was removed: %+v", sh.modelRetries[id])
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, tc.run)
	}
}

// Restrictions that arrive before the session has a record, or with a switch, are in what the hub is sent.
func TestStatePersistenceSendsPendingRestrictions(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000002"
	row := sessionState{Launcher: "claude", Cwd: "/tmp", StartedAt: time.Now().UTC()}
	pending := &proto.BoundaryConstraints{NoGitPushMerge: true}
	switched, both := row, &proto.BoundaryConstraints{NoGitPushMerge: true, NoOutwardSend: true}
	switched.BoundaryConstraints = &proto.BoundaryConstraints{NoOutwardSend: true}
	for name, tc := range map[string]struct {
		write func(*stateFile)
		want  *proto.BoundaryConstraints
	}{
		"put":               {func(s *stateFile) { s.put(id, row) }, pending},
		"put back":          {func(s *stateFile) { s.undoEngineSwitch(id, switchHandoff{record: row}, true, nil) }, pending},
		"restore":           {func(s *stateFile) { s.Sessions[id] = row; s.undoLaunchSwitch(id, launchRestoreOf(row), true, "") }, pending},
		"create":            {func(s *stateFile) { s.updateOrCreate(id, row, func(*sessionState) bool { return true }) }, pending},
		"load":              {func(s *stateFile) { s.merge(map[string]sessionState{id: row}) }, pending},
		"load over record":  {func(s *stateFile) { s.Sessions[id] = row; s.merge(map[string]sessionState{id: row}) }, pending},
		"switch, no record": {func(s *stateFile) { s.adoptSwitch(id, switchHandoff{record: row}) }, pending},
		"switch":            {func(s *stateFile) { s.put(id, row); s.adoptSwitch(id, switchHandoff{record: switched}) }, both},
		"switch without":    {func(s *stateFile) { s.put(id, row); s.adoptSwitch(id, switchHandoff{record: row}) }, pending},
		"revoke":            {func(s *stateFile) { s.RevokeGuest(id, guestMeeting, "") }, pending},
		"delete":            {func(s *stateFile) { s.reserveGuestRoom(id, "room"); s.abandonStart(id) }, pending},
	} {
		t.Run(name, func(t *testing.T) {
			wire, n := new(stateRPCBuffer), &Node{state: newState()}
			n.peer, n.state.persist = rpc.New("n", wire), n.persistState
			n.state.setBoundaryConstraints(id, pending)
			n.state.setContentTaint(id, &proto.ContentTaint{SourceClass: proto.TaintSourceWeb}, false)
			tc.write(n.state)
			puts := wire.statePuts(t)
			if len(puts) == 0 {
				t.Fatal("nothing was sent to the hub")
			}
			sent := puts[len(puts)-1]
			if !sent.BoundaryConstraints.Equal(tc.want) || !sent.ContentTaint.Active() {
				t.Errorf("sent boundary %+v, taint %+v; want %+v and the web taint", sent.BoundaryConstraints, sent.ContentTaint, tc.want)
			}
			if bc, ct := n.state.boundaryConstraints(id), n.state.contentTaint(id); !bc.Equal(tc.want) || !ct.Active() {
				t.Errorf("memory boundary %+v, taint %+v; want %+v and the web taint", bc, ct, tc.want)
			}
			if stored, ok := n.state.get(id); ok {
				got, _ := json.Marshal(sent)
				if want, _ := json.Marshal(stored); !bytes.Equal(got, want) {
					t.Errorf("sent %s\nstored %s", got, want)
				}
			}
		})
	}
}

// A load writes back the records that something was pending for and no other, and a pending clear takes the hub's taint off.
func TestStateLoadWritesBackOnlyWhatWasPending(t *testing.T) {
	taint := &proto.ContentTaint{SourceClass: proto.TaintSourceWeb}
	row := sessionState{Launcher: "claude", Cwd: "/tmp", ContentTaint: taint}
	for _, had := range []bool{false, true} {
		s, sent := newState(), map[string]sessionState{}
		s.persist = func(id string, v sessionState) { sent[id] = v }
		s.setContentTaint("cleared", nil, true)
		s.setBoundaryConstraints("bounded", &proto.BoundaryConstraints{NoFileWrites: true})
		if had {
			s.Sessions["cleared"], s.Sessions["bounded"], s.Sessions["plain"] = row, row, row
		}
		s.merge(map[string]sessionState{"cleared": row, "bounded": row, "plain": row})
		cleared, bounded := sent["cleared"], sent["bounded"]
		if len(sent) != 2 || cleared.ContentTaint != nil || !bounded.ContentTaint.Active() || !bounded.BoundaryConstraints.Equal(&proto.BoundaryConstraints{NoFileWrites: true}) {
			t.Errorf("with a record %v: sent %+v", had, sent)
		}
		if s.contentTaint("cleared") != nil || !s.contentTaint("plain").Active() {
			t.Errorf("with a record %v: the clear reached the wrong record", had)
		}
	}
}

// No write, by whatever path, loosens what a record already restricts (storeLocked); only revoking or deleting the
// session ends that. A put, a load, a switch and its rollback also keep the rules they combine two records by.
func TestStatePersistenceNeverLoosensRestrictions(t *testing.T) {
	boundaries := []*proto.BoundaryConstraints{nil, {NoGitPushMerge: true}, {NoOutwardSend: true, DeniedTools: []string{"bash"}}, {NoFileWrites: true},
		{WritableRoots: []string{"/w"}}, {WritableRoots: []string{"/w/a"}, DeniedTools: []string{"edit"}}, {WritableRoots: []string{"/x"}}}
	rows := rapid.Custom(func(t *rapid.T) sessionState {
		v := sessionState{Launcher: "claude", Cwd: "/w", DispatchReadonly: rapid.Bool().Draw(t, "readonly"), RemoteAgent: rapid.Bool().Draw(t, "remote"),
			Visitor: rapid.Bool().Draw(t, "visitor"), BoundaryConstraints: rapid.SampledFrom(boundaries).Draw(t, "boundary"),
			EnforceReadonlyRuntime: rapid.SampledFrom([]string{"", "r1", "r2"}).Draw(t, "runtime"),
			Guest:                  rapid.SampledFrom([][]string{nil, {}, {"a"}, {"a", "b"}}).Draw(t, "guest"),
			GuestKind:              rapid.SampledFrom([]string{"", "revoked", "guest", guestMeeting}).Draw(t, "kind")}
		v.EnforceReadonlyOSSandbox = v.EnforceReadonlyRuntime != "" && rapid.Bool().Draw(t, "sandbox")
		return v
	})
	startOf := func(v sessionState) acceptedStart {
		return acceptedStart{launcher: "agy", remote: v.RemoteAgent, dispatch: v.DispatchReadonly, runtime: v.EnforceReadonlyRuntime, sandbox: v.EnforceReadonlyOSSandbox}
	}
	writes := map[string]func(s *stateFile, id, other string, v sessionState){
		"load": func(s *stateFile, id, _ string, v sessionState) { s.merge(map[string]sessionState{id: v}) },
		"put":  func(s *stateFile, id, _ string, v sessionState) { s.put(id, v) },
		"put back": func(s *stateFile, id, _ string, v sessionState) {
			s.undoEngineSwitch(id, switchHandoff{record: v}, v.Visitor, nil)
		},
		"start": func(s *stateFile, id, _ string, v sessionState) { s.acceptStart(id, startOf(v), "", "") },
		"agy start": func(s *stateFile, id, _ string, v sessionState) {
			s.acceptAgyStart(id, startOf(v), "", false, false, modelhttp.Source{}, v.Visitor)
		},
		"agy resume": func(s *stateFile, id, _ string, v sessionState) {
			s.acceptAgyResume(id, startOf(v), modelhttp.Source{})
		},
		"assistant": func(s *stateFile, id, _ string, v sessionState) {
			s.acceptReadonlyAssistant(id, startOf(v), true, "", false)
		},
		"claim":     func(s *stateFile, id, _ string, _ sessionState) { s.claimVisitorThread(id, "/w", "codex") },
		"boundary":  func(s *stateFile, id, _ string, v sessionState) { s.setBoundaryConstraints(id, v.BoundaryConstraints) },
		"ultracode": func(s *stateFile, id, _ string, _ sessionState) { s.setUltracode(id, ultracodeRecord{}) },
		"adopt":     func(s *stateFile, id, _ string, v sessionState) { s.adoptSwitch(id, switchHandoff{record: v}) },
		"restore":   func(s *stateFile, id, _ string, v sessionState) { s.undoLaunchSwitch(id, launchRestoreOf(v), true, "") },
		"restore no past": func(s *stateFile, id, _ string, v sessionState) {
			s.undoLaunchSwitch(id, launchRestoreOf(v), false, "claude")
		},
		"promote": func(s *stateFile, id, other string, _ sessionState) {
			var book panes.PaneBook
			grants, w := new(Node).paneGrants(), panes.NewWait(other, "w1:p1", "", time.Time{}, false, "")
			book.AddWait(grants, w, "")
			s.promoteWait(w, id, func(promote func(*panes.PaneBook, panes.GrantStore, time.Time)) {
				promote(&book, grants, time.Now())
			})
		},
		"scan": func(s *stateFile, id, other string, v sessionState) {
			s.Sessions["start"] = v
			s.transferPaneStart(id, "w1:p1", "start", true, time.Now, testPlacement(other, "", time.Time{}), other)
		},
		"revoke": func(s *stateFile, id, _ string, v sessionState) { s.RevokeGuest(id, v.GuestKind, "") },
		"delete": func(s *stateFile, id, _ string, _ sessionState) { s.abandonStart(id) },
	}
	rapid.Check(t, func(t *rapid.T) {
		s, sent := newState(), map[string]sessionState{}
		s.persist = func(id string, v sessionState) { sent[id] = v }
		for range rapid.IntRange(1, 25).Draw(t, "steps") {
			ids := rapid.Permutation([]string{"a", "b"}).Draw(t, "ids")
			op, v := rapid.SampledFrom(slices.Sorted(maps.Keys(writes))).Draw(t, "op"), rows.Draw(t, "row")
			before := map[string]sessionState{}
			for _, id := range ids {
				old, _ := s.get(id)
				old.BoundaryConstraints = s.boundaryConstraints(id) // also what is pending for no record yet
				before[id] = old
			}
			_, had := s.get(ids[0])
			_, revoked := s.revokedGuestKind(ids[0])
			clear(sent)
			writes[op](s, ids[0], ids[1], v)
			for _, id := range ids {
				now, ok := s.get(id)
				if !ok {
					if before[id].Launcher != "" && op != "revoke" && op != "delete" {
						t.Fatalf("%s dropped the record of %s", op, id)
					}
					continue
				}
				if loose := loosened(before[id], now); len(loose) > 0 {
					t.Fatalf("%s of %+v loosened %v of %s: %+v, was %+v", op, v, loose, id, now, before[id])
				}
				if out, wrote := sent[id]; wrote && !reflect.DeepEqual(restrictionsOf(out), restrictionsOf(now)) {
					t.Fatalf("%s sent %v, stored %v", op, restrictionsOf(out), restrictionsOf(now))
				}
			}
			if now, _ := s.get(ids[0]); had && !revoked && slices.Contains([]string{"put", "load", "adopt", "restore"}, op) {
				if want := combinedRestrictions(op, before[ids[0]], v); !reflect.DeepEqual(restrictionsOf(now), restrictionsOf(want)) {
					t.Fatalf("%s of %+v over %+v: %v, want %v", op, v, before[ids[0]], restrictionsOf(now), restrictionsOf(want))
				}
			}
		}
	})
}

func restrictionsOf(v sessionState) []any {
	return []any{v.DispatchReadonly, v.EnforceReadonlyRuntime, v.EnforceReadonlyOSSandbox, v.BoundaryConstraints, v.RemoteAgent, v.Visitor, v.Guest, v.GuestKind}
}

// loosened names the restrictions of old that v no longer holds.
func loosened(old, v sessionState) (fields []string) {
	for field, loose := range map[string]bool{
		"DispatchReadonly":         old.DispatchReadonly && !v.DispatchReadonly,
		"EnforceReadonlyRuntime":   old.EnforceReadonlyRuntime != "" && v.EnforceReadonlyRuntime != old.EnforceReadonlyRuntime,
		"EnforceReadonlyOSSandbox": old.EnforceReadonlyRuntime != "" && !old.EnforceReadonlyOSSandbox && v.EnforceReadonlyOSSandbox,
		"BoundaryConstraints":      !proto.MergeBoundaryConstraints(old.BoundaryConstraints, v.BoundaryConstraints).Equal(v.BoundaryConstraints),
		"RemoteAgent":              old.RemoteAgent && !v.RemoteAgent,
		"Visitor":                  old.Visitor && !v.Visitor,
		"Guest":                    old.Guest != nil && (v.Guest == nil || len(old.Guest) == 0 && len(v.Guest) > 0),
		"GuestKind":                old.GuestKind != "" && v.GuestKind == "" || record.SpecificGuestKind(old.GuestKind) != "" && record.SpecificGuestKind(v.GuestKind) == "",
	} {
		if loose {
			fields = append(fields, field)
		}
	}
	return fields
}

// combinedRestrictions is what op makes of the record cur and the other one, v.
func combinedRestrictions(op string, cur, v sessionState) sessionState {
	cur.DispatchReadonly = cur.DispatchReadonly || v.DispatchReadonly
	cur.BoundaryConstraints = proto.MergeBoundaryConstraints(cur.BoundaryConstraints, v.BoundaryConstraints)
	if cur.EnforceReadonlyRuntime == "" {
		cur.EnforceReadonlyRuntime, cur.EnforceReadonlyOSSandbox = v.EnforceReadonlyRuntime, v.EnforceReadonlyOSSandbox
	} else if v.EnforceReadonlyRuntime == cur.EnforceReadonlyRuntime {
		cur.EnforceReadonlyOSSandbox = cur.EnforceReadonlyOSSandbox && v.EnforceReadonlyOSSandbox
	}
	cur.RemoteAgent, cur.Visitor = cur.RemoteAgent || op != "restore" && v.RemoteAgent, cur.Visitor || op != "restore" && v.Visitor
	if op == "adopt" || op == "restore" {
		return cur // the switch's own guest marks are not taken
	}
	cur.GuestKind = cmp.Or(record.SpecificGuestKind(cur.GuestKind, v.GuestKind), cur.GuestKind, v.GuestKind)
	if op == "load" && v.Guest != nil && len(v.Guest) == 0 {
		cur.Guest, cur.GuestKind = v.Guest, cmp.Or(record.SpecificGuestKind(cur.GuestKind), "revoked")
	} else if cur.Guest == nil {
		cur.Guest = v.Guest
	}
	return cur
}

// What a session's record says of the pane it left stays when another one takes it over: the list, a resume and a block
// go by it. The list's interrupted, the resume's host and its mode are in their own tests.
func TestARecordKeepsThePaneItsSessionLeft(t *testing.T) {
	n, _, home := herdrNode(t)
	pane := herdr.QualifyID("work", "w1:p1")
	n.state.put(sidA, sessionState{Launcher: "claude", Cwd: home, RuntimeAssistant: true})
	n.state.put(sidB, sessionState{Launcher: "claude", Cwd: home})
	n.bindPaneSeen(pane, sidA, time.Now) // the user took the assistant's conversation into a terminal
	n.state.update(sidA, func(v *sessionState) bool { v.PersonaTab = true; return true })
	n.bindPaneSeen(pane, sidB, time.Now)
	n.updatePersonaTabOnSessionMove(t.Context(), n.hosts.Get(host.Herdr).(*herdrHost), pane, sidA, sidB)
	if st, _ := n.state.get(sidB); !st.PersonaTab {
		t.Error("the tab's mark did not go on to the session that has it now")
	}
	n.herdrBlocked.SetNames([]string{"work"})
	if !n.herdrSessionIDBlocked(sidA) || n.isAssistantSession(sidA) {
		t.Errorf("blocked %v, an assistant's %v", n.herdrSessionIDBlocked(sidA), n.isAssistantSession(sidA))
	}
}

// However binds cross, a bound session's record names its pane, the hub was sent that record last and a restart from what
// it was sent restores the same bindings. A bind that changes nothing writes nothing.
// A scan writes later, by then out of date maybe; a start record it hands over keeps all that it restricts.
func TestRestartRestoresTheBindings(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n, now, sent := &Node{state: newState()}, time.Unix(1e9, 0), map[string]sessionState{}
		clock := func() time.Time { now = now.Add(time.Second); return now } // read while the binding is made or looked at
		type write struct {
			pane, id string
			do       func()
		}
		var late []write
		handed, sessions := map[string]sessionState{}, []string{sidA, sidB, sidC, "cursor-cli-" + sidA} // the last has no record
		for i, id := range []string{sidA, sidB, sidC} {
			n.state.Sessions[id] = sessionState{Launcher: "claude", StartedAt: now.Add(-time.Duration(i) * time.Minute)}
		}
		for step := range rapid.IntRange(1, 15).Draw(t, "steps") {
			n.state.persist = func(id string, v sessionState) { sent[id] = v }
			var both sync.WaitGroup
			for range 2 {
				pane, id := rapid.SampledFrom([]string{"w1:p1", "w1:p2"}).Draw(t, "pane"), rapid.SampledFrom(sessions).Draw(t, "session")
				switch op := rapid.SampledFrom([]string{"bind", "scan", "scan a start", "write"}).Draw(t, "op"); {
				case op == "bind":
					both.Go(func() { n.bindPaneSeen(pane, id, clock) })
				case op == "write" && len(late) > 0:
					i := rapid.IntRange(0, len(late)-1).Draw(t, "which")
					both.Go(late[i].do)
					late = slices.Delete(late, i, i+1)
				case op != "write":
					both.Wait() // what it finds is of now
					n.panes.ReleaseIf(n.paneGrants(), n.panes.View().PaneOf(id, ""), id)
					start := ""
					matchedAtScan := false
					if op == "scan a start" {
						old, st := fmt.Sprintf("pi-%d", step), sessionState{Launcher: "pi", Pane: pane, StartedAt: clock(), DispatchReadonly: rapid.Bool().Draw(t, "readonly"),
							BoundaryConstraints: rapid.SampledFrom([]*proto.BoundaryConstraints{nil, {NoOutwardSend: true}, {NoGitPushMerge: true}}).Draw(t, "boundary")}
						n.state.put(old, st)
						relabelPane(n, pane, old)
						start = old
						matchedAtScan = st.Pane == pane
						st.keepRestrictions(handed[id])
						handed[id] = st
					}
					left := relabelPane(n, pane, id)
					late = append(late, write{pane, id, func() {
						if start == "" || !n.state.transferPaneStart(id, pane, start, matchedAtScan, clock, n.observePlacement, left) {
							n.state.recordPaneMove(id, pane, clock, n.observePlacement, left)
						}
					}})
				}
			}
			both.Wait()
			hub := newState()
			hub.merge(sent)
			n.state.persist = func(id string, _ sessionState) { t.Fatalf("wrote %s for a binding that did not change", id) }
			waits := func(pane, id string) bool {
				return slices.ContainsFunc(late, func(w write) bool { return w.pane == pane || w.id == id })
			}
			for id, st := range handed {
				if lost := loosened(st, sent[id]); len(lost) > 0 && !waits("", id) {
					t.Fatalf("%s lost %v of the starts it took over", id, lost)
				}
			}
			for pane, id := range maps.Collect(n.panes.View().All()) {
				if v, recorded := n.state.get(id); !recorded || waits(pane, id) {
					continue // nothing to restore it from, or a scan has not written yet
				} else if v.Pane != pane || !reflect.DeepEqual(sent[id], v) || hub.panes()[pane] != id {
					t.Fatalf("%s runs %s: recorded in %q, sent %q, restored %s", pane, id, v.Pane, sent[id].Pane, hub.panes()[pane])
				}
				n.bindPaneSeen(pane, id, time.Now)
			}
		}
	})
}

// Wherever the scan that names a start's session falls among what the start writes, also at the same moment, the session has
// all that the start and its own record before restrict, in memory and as the hub was sent it last.
func TestStartWritesFollowTheScan(t *testing.T) {
	limits := []*proto.BoundaryConstraints{nil, {NoOutwardSend: true}, {NoGitPushMerge: true}, {NoFileWrites: true, NoOutwardSend: true}}
	taints := []*proto.ContentTaint{nil, {SourceClass: proto.TaintSourceWeb}}
	rapid.Check(t, func(t *rapid.T) {
		const pane, fallback, real = "w1:p2", "omp-w1-p2", sidA
		sent := map[string]sessionState{}
		n := &Node{state: newState()}
		n.state.persist = func(id string, v sessionState) { sent[id] = v }
		row := func(name string) sessionState {
			return sessionState{Launcher: name, Pane: pane, StartedAt: time.Unix(1e9, 0), DispatchReadonly: rapid.Bool().Draw(t, name+" readonly"),
				Visitor: rapid.Bool().Draw(t, name+" visitor"), BoundaryConstraints: rapid.SampledFrom(limits).Draw(t, name+" limits")}
		}
		var want []sessionState
		if rapid.Bool().Draw(t, "known") {
			known := row("known")
			n.state.put(real, known)
			want = append(want, known)
		}
		start, visitor, limit, taint := row("omp"), rapid.Bool().Draw(t, "marked"), rapid.SampledFrom(limits).Draw(t, "limits"), rapid.SampledFrom(taints).Draw(t, "taint")
		want = append(want, start, sessionState{Visitor: visitor, BoundaryConstraints: limit})
		var late func()
		scan := func() {
			n.mu.Lock()
			defer n.mu.Unlock()
			left := n.panes.View().Session(pane)
			plan := seedPlan(n, map[string]host.Agent{real: {PaneID: pane}}, map[string]bool{}).WithRelabel(pane, real).WithAlias(fallback, panes.NewAlias(real, pane))
			n.panes.CommitScan(seedGrants{n.paneGrants()}, plan)
			late = func() { n.state.transferPaneStart(real, pane, fallback, false, time.Now, n.observePlacement, left) }
		}
		asked := &proto.Session{SessionID: fallback}
		writes := []func(){
			func() {
				n.state.startTerminal(t.Context(), fallback, n.resolveAlias, startPlace{pane: pane}, start, nil)
			},
			func() {
				_ = n.noteUnisolatedVisitorStart(map[string]bool{}, visitor, &proto.Session{SessionID: fallback}, nil, "omp")
			},
			func() { n.applySessionContentTaint(fallback, taint, false) },
			func() { n.applySessionBoundaryConstraints(fallback, limit) },
			func() { n.state.identifyStart(asked, n.resolveAlias, "op") },
			func() { n.state.confirmCreation(asked, n.resolveAlias, "creation", "incarnation", "todo_1") },
			func() { n.state.attachParent(asked, n.resolveAlias, sidB, "", "dispatch") },
		}
		at, written := rapid.IntRange(0, len(writes)-1).Draw(t, "scan at"), rapid.IntRange(0, len(writes)).Draw(t, "written after")
		for i, write := range writes {
			var both sync.WaitGroup
			if i == at {
				both.Go(scan)
			}
			both.Go(write)
			both.Wait()
			if late != nil && written <= i {
				late()
				late = nil
			}
		}
		if late != nil {
			late()
		}
		got, _ := n.state.get(real)
		for _, w := range want {
			if lost := loosened(w, got); len(lost) > 0 {
				t.Fatalf("lost %v of %+v", lost, w)
			}
		}
		if got.StartOpID != "op" || got.CreationID != "creation" || got.TodoCreationID != "todo_1" || got.ParentSessionID != sidB {
			t.Fatalf("lost who asked for the start: %+v", got)
		}
		if got.Launcher != "omp" || taint.Active() && !got.ContentTaint.Active() || !reflect.DeepEqual(got, sent[real]) {
			t.Fatalf("recorded %+v, sent %+v", got, sent[real])
		}
	})
}

// A scan that names the session of a start's pane, and hands over the record of a placeholder, can do so right after the
// start has looked the id up. The placeholder does not get the pane back: a restart could bind the pane to it again.
func TestAStartsRecordDoesNotBringThePlaceholderBack(t *testing.T) {
	const pane, fallback = "w1:p2", "omp-w1-p2"
	s, moved := newState(), make(chan bool, 1)
	s.put(fallback, sessionState{Launcher: "omp", Pane: pane})
	move := func() {
		moved <- s.transferPaneStart(sidA, pane, fallback, true, time.Now, testPlacement(sidA, pane, time.Now()), fallback)
	}
	s.startTerminal(t.Context(), fallback, func(id string) string {
		if s.persistMu.TryLock() { // the scan can write before the start does
			s.persistMu.Unlock()
			move()
		} else {
			go move()
		}
		return id
	}, startPlace{pane: pane, adopted: true}, sessionState{Launcher: "omp", DispatchReadonly: true}, nil)
	handed := <-moved
	if st, _ := s.get(sidA); !handed || s.Sessions[fallback].Pane != "" || s.panes()[pane] != sidA || !st.DispatchReadonly {
		t.Fatalf("handed over %v; %s keeps %q, restored as %s, readonly %v", handed, fallback, s.Sessions[fallback].Pane, s.panes()[pane], st.DispatchReadonly)
	}
}

// Two records can name one pane. After a restart it is the session's that was bound there last, whichever started later. A
// session not up yet, or one of the node's own processes, was not seen to run in the pane.
func TestRestartRestoresTheLastBinding(t *testing.T) {
	n, now := &Node{state: newState()}, time.Now()
	n.state.Sessions[sidA] = sessionState{Pane: "w1:p1", StartedAt: now.Add(-2 * time.Hour), RanAt: now.Add(-time.Minute).Unix()}
	n.state.Sessions[sidB] = sessionState{Pane: "w1:p1", StartedAt: now.Add(-3 * time.Hour), RanAt: now.Add(-time.Hour).Unix()}
	n.state.Sessions[sidC] = sessionState{}
	n.bindPaneSeen("w1:p1", sidC, func() time.Time { return time.Time{} })
	n.processes.Register(sidC, "", testProc(agentexec.ProcessStart{ID: sidC}))
	n.state.recordPaneMove(sidC, "w1:p1", time.Now, n.observePlacement)
	if n.bindPaneSeen("w1:p2", sidC, time.Now); n.state.Sessions[sidC].RanAt != 0 {
		t.Fatalf("recorded as run at %d", n.state.Sessions[sidC].RanAt)
	}
	for _, id := range []string{sidB, sidA} {
		n.bindPaneSeen("w1:p1", id, time.Now)
		for range 20 { // a map's order
			if got := n.state.panes()["w1:p1"]; got != id {
				t.Fatalf("restored %s, want %s, bound last", got, id)
			}
		}
	}
}

// The second pane is bound while the first bind is not through yet: the record names the second, as the node does.
func TestBindsOfOneSessionAreRecordedInTheirOrder(t *testing.T) {
	f := newOrcaCloseFixture(t)
	n := f.n
	n.state.put(sidB, sessionState{Launcher: "claude", Cwd: f.cwd})
	f.h.mu.Lock() // the bind stops here, at the old session's Orca mark
	first := make(chan struct{})
	go func() { n.bindPaneSeen(f.owner.Pane, sidB, time.Now); close(first) }()
	waitFor(t, "the first binding", func() bool { n.mu.Lock(); defer n.mu.Unlock(); return n.panes.View().Session(f.owner.Pane) == sidB })
	n.bindPaneSeen("w1:p9", sidB, time.Now)
	f.h.mu.Unlock()
	<-first
	if st, _ := n.state.get(sidB); st.Pane != "w1:p9" || n.panes.View().Session("w1:p9") != sidB {
		t.Fatalf("recorded in %q, bound in w1:p9", st.Pane)
	}
}

// A tab that opens under the id of a pane an older session is being bound to is nobody's: the record written for that
// binding goes with it, and a restart does not bring the older session back.
func TestANewTabForgetsABindingUnderWay(t *testing.T) {
	const pane = "w1:p1"
	n := &Node{state: newState()}
	n.state.put(sidA, sessionState{Launcher: "claude"})
	var forgotten chan struct{}
	n.bindPaneSeen(pane, sidA, func() time.Time { // bound, its record not written yet
		forgotten = crossing(func() { n.forgetPane(pane) })
		return time.Now()
	})
	<-forgotten
	if saved := n.state.panes()[pane]; saved != "" || n.panes.View().Session(pane) != "" {
		t.Fatalf("the new tab is %q's, and after a restart %q's", n.panes.View().Session(pane), saved)
	}
}

func TestLoadReconcilesKeepsUnconfirmedWrite(t *testing.T) {
	sd := resident.NewStateDirty()
	s := newState()
	local := sessionState{Launcher: "claude", Cwd: "/a", Model: "new",
		DispatchReadonly: true, EnforceReadonlyRuntime: "agy"}
	version := resident.RecordState(sd, "s", local)
	var sent sessionState
	var sentVersion uint64
	sd.NextConnEpoch()
	s.reconcileRemote(map[string]sessionState{"s": {Launcher: "claude", Cwd: "/a", Model: "old"}},
		sd, func(id string, v sessionState, ver, epoch uint64) {
			if id == "s" {
				sent, sentVersion = v, ver
				if epoch != 1 {
					t.Fatalf("conn epoch = %d, want 1", epoch)
				}
			}
		})
	if sent.Model != "new" || !sent.DispatchReadonly || sent.EnforceReadonlyRuntime != "agy" || sentVersion != version {
		t.Fatalf("unconfirmed write was overwritten or not resent: %+v version=%d", sent, sentVersion)
	}
	cur, ok := s.get("s")
	if !ok || cur.Model != "new" || !cur.DispatchReadonly || cur.EnforceReadonlyRuntime != "agy" {
		t.Fatalf("merged record loosened the pending write: %+v ok=%v", cur, ok)
	}
}

func TestClearContextUsesSnapshotIdentity(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000031"
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed=%t", changed), func(t *testing.T) {
			s := newState()
			s.Sessions[id] = sessionState{
				PendingSwitch: &proto.PendingSwitch{Launcher: "old"},
				PendingModel:  &recordwire.QueuedModel{Model: "old"},
				Ultracode:     &ultracodeRecord{Value: ultraBool(true)},
			}
			before, identity, _ := s.clearSnapshot(id)
			if changed {
				s.update(id, func(v *sessionState) bool {
					v.PendingSwitch = &proto.PendingSwitch{Launcher: "new"}
					v.PendingModel = &recordwire.QueuedModel{Model: "new"}
					v.Ultracode = &ultracodeRecord{Value: ultraBool(true)}
					return true
				})
			}
			s.clearContext(id, before, identity)
			got, _ := s.get(id)
			if !changed {
				if got.PendingSwitch != nil || got.PendingModel != nil || got.Ultracode != nil {
					t.Fatalf("unchanged groups retained: %+v", got)
				}
				return
			}
			if got.PendingSwitch == nil || got.PendingSwitch.Launcher != "new" ||
				got.PendingModel == nil || got.PendingModel.Model != "new" || got.Ultracode == nil {
				t.Fatalf("new writes cleared: %+v", got)
			}
		})
	}
}
