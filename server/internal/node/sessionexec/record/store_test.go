package record

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// An older record whose persistence is blocked must not reach the durable store after a newer launcher switch. Every
// writer releases state.mu around the callback so reads can proceed, while the persistence sequence keeps the switch
// from committing and writing ahead of the older callback.
func TestStatePersistenceSerializesOlderWritesBeforeSwitches(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000867"
	started := time.Now().UTC()
	older := wireRow{Launcher: "older-launcher", Model: "older-model", Cwd: "/older", Pane: "older-pane",
		StartedAt: started, ModelRecovery: &proto.ModelRecovery{From: "configured-model", To: "recovery-model"}}
	newer := wireRow{Launcher: "newer-launcher", Model: "newer-model", Cwd: "/newer", Pane: "newer-pane",
		StartedAt: started.Add(time.Minute)}
	tests := []struct {
		name       string
		writeOlder func(*Store)
	}{
		{name: "put", writeOlder: func(s *Store) { s.put(id, decodeRow(older)) }},
		{name: "update", writeOlder: func(s *Store) {
			s.SetAutoDegraded(id, true)
		}},
		{name: "AdoptSwitch", writeOlder: func(s *Store) { s.AdoptSwitch(savedOf(id, older)) }},
		{name: "UndoLaunchSwitch", writeOlder: func(s *Store) { s.UndoLaunchSwitch(id, viewOf(id, older).LaunchRestore(), true, "") }},
		{name: "SetUltracode", writeOlder: func(s *Store) {
			s.SetUltracode(id, recordwire.Ultracode{Since: started, Value: new(recordwire.UltracodeSwitch(true)), At: started})
		}},
		{name: "bindPane", writeOlder: func(s *Store) {
			s.RecordBinding(id, older.Pane, func(record func(time.Time)) string {
				record(started)
				return "initial-pane"
			})
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			initial := older
			initial.Launcher, initial.Model, initial.Cwd, initial.Pane = "initial-launcher", "initial-model", "/initial", "initial-pane"
			s := testStore(map[string]wireRow{id: initial})

			oldStarted := make(chan struct{})
			releaseOld := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(releaseOld) })
			defer unblock()
			var mu sync.Mutex
			var callbacks atomic.Int32
			var durable []wireRow
			s.Connect(func(_ string, v Saved) {
				if callbacks.Add(1) == 1 {
					close(oldStarted)
					<-releaseOld
				}
				mu.Lock()
				durable = append(durable, encodeRow(v.saved))
				mu.Unlock()
			}, nil)

			oldDone := make(chan struct{})
			go func() { tc.writeOlder(s); close(oldDone) }()
			awaitState(t, oldStarted, "the older write did not reach persistence")
			secondCalling := make(chan struct{})
			secondDone := make(chan struct{})
			go func() {
				close(secondCalling)
				s.AdoptSwitch(savedOf(id, newer))
				close(secondDone)
			}()
			<-secondCalling
			select {
			case <-secondDone: // the unordered implementation commits and persists the switch here
			case <-time.After(200 * time.Millisecond): // a serialized switch waits for the older callback
			}

			readDone := make(chan struct{})
			go func() { s.Get(id); close(readDone) }()
			awaitState(t, readDone, "a state read blocked behind the older persistence callback")
			unblock()
			awaitState(t, oldDone, "the older write did not finish")
			awaitState(t, secondDone, "the switch write did not finish")

			memory, _ := s.stored(id)
			requireLaunchState(t, "memory", memory, newer)
			if memory.ModelRecovery == nil || memory.ModelRecovery.To != "recovery-model" {
				t.Fatalf("the switch lost model recovery: %+v", memory.ModelRecovery)
			}
			if len(durable) != 2 { // both writers are done
				t.Fatalf("persistence callback count = %d, want 2", len(durable))
			}
			last := durable[1]
			requireLaunchState(t, "durable", last, memory)
			reloaded := testStore()
			reloaded.merge(rowsOf(map[string]wireRow{id: last}))
			restored, _ := reloaded.stored(id)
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

func requireLaunchState(t *testing.T, where string, got, want wireRow) {
	t.Helper()
	if got.Launcher != want.Launcher || got.Model != want.Model || got.Cwd != want.Cwd || got.Pane != want.Pane {
		t.Fatalf("%s launch state = {%q %q %q %q}, want {%q %q %q %q}", where,
			got.Launcher, got.Model, got.Cwd, got.Pane, want.Launcher, want.Model, want.Cwd, want.Pane)
	}
}

// Restrictions that arrive before the session has a record, or with a switch, are in what the hub is sent.
func TestStatePersistenceSendsPendingRestrictions(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000002"
	row := wireRow{Launcher: "claude", Cwd: "/tmp", StartedAt: time.Now().UTC()}
	pending := &proto.BoundaryConstraints{NoGitPushMerge: true}
	switched, both := row, &proto.BoundaryConstraints{NoGitPushMerge: true, NoOutwardSend: true}
	switched.BoundaryConstraints = &proto.BoundaryConstraints{NoOutwardSend: true}
	for name, tc := range map[string]struct {
		write func(*Store)
		want  *proto.BoundaryConstraints
	}{
		"put":      {func(s *Store) { s.put(id, decodeRow(row)) }, pending},
		"put back": {func(s *Store) { s.UndoEngineSwitch(snapshotOf(id, row), true, nil) }, pending},
		"restore": {func(s *Store) {
			s.rows[id] = decodeRow(row)
			s.UndoLaunchSwitch(id, viewOf(id, row).LaunchRestore(), true, "")
		}, pending},
		"create": {func(s *Store) { s.StartCompaction(id, "/tmp", time.Now()) }, pending},
		"load":   {func(s *Store) { s.merge(rowsOf(map[string]wireRow{id: row})) }, pending},
		"load over record": {func(s *Store) {
			s.rows[id] = decodeRow(row)
			s.merge(rowsOf(map[string]wireRow{id: row}))
		}, pending},
		"switch, no record": {func(s *Store) { s.AdoptSwitch(savedOf(id, row)) }, pending},
		"switch":            {func(s *Store) { s.put(id, decodeRow(row)); s.AdoptSwitch(savedOf(id, switched)) }, both},
		"switch without":    {func(s *Store) { s.put(id, decodeRow(row)); s.AdoptSwitch(savedOf(id, row)) }, pending},
		"revoke":            {func(s *Store) { s.RevokeGuest(id, GuestMeeting, "") }, pending},
		"delete":            {func(s *Store) { s.ReserveGuestRoom(id, "room"); s.AbandonStart(id) }, pending},
	} {
		t.Run(name, func(t *testing.T) {
			s, puts := testStore(), [][]byte(nil)
			s.Connect(func(_ string, v Saved) {
				raw, _ := json.Marshal(v)
				puts = append(puts, raw)
			}, nil)
			s.SetBoundaryConstraints(id, pending)
			s.SetContentTaint(id, &proto.ContentTaint{SourceClass: proto.TaintSourceWeb}, false)
			tc.write(s)
			if len(puts) == 0 {
				t.Fatal("nothing was sent to the hub")
			}
			last := puts[len(puts)-1]
			var sent wireRow
			if err := json.Unmarshal(last, &sent); err != nil {
				t.Fatal(err)
			}
			if !sent.BoundaryConstraints.Equal(tc.want) || !sent.ContentTaint.Active() {
				t.Errorf("sent boundary %+v, taint %+v; want %+v and the web taint", sent.BoundaryConstraints, sent.ContentTaint, tc.want)
			}
			if bc, ct := s.BoundaryConstraints(id), s.ContentTaint(id); !bc.Equal(tc.want) || !ct.Active() {
				t.Errorf("memory boundary %+v, taint %+v; want %+v and the web taint", bc, ct, tc.want)
			}
			if stored, ok := s.stored(id); ok {
				if want, _ := json.Marshal(stored); !bytes.Equal(last, want) {
					t.Errorf("sent %s\nstored %s", last, want)
				}
			}
		})
	}
}

// A load writes back the records that something was pending for and no other, and a pending clear takes the hub's taint off.
func TestStateLoadWritesBackOnlyWhatWasPending(t *testing.T) {
	taint := &proto.ContentTaint{SourceClass: proto.TaintSourceWeb}
	row := wireRow{Launcher: "claude", Cwd: "/tmp", ContentTaint: taint}
	for _, had := range []bool{false, true} {
		s, sent := testStore(), map[string]wireRow{}
		s.Connect(func(id string, v Saved) { sent[id] = encodeRow(v.saved) }, nil)
		s.SetContentTaint("cleared", nil, true)
		s.SetBoundaryConstraints("bounded", &proto.BoundaryConstraints{NoFileWrites: true})
		if had {
			s.rows["cleared"], s.rows["bounded"], s.rows["plain"] = decodeRow(row), decodeRow(row), decodeRow(row)
		}
		s.merge(rowsOf(map[string]wireRow{"cleared": row, "bounded": row, "plain": row}))
		cleared, bounded := sent["cleared"], sent["bounded"]
		if len(sent) != 2 || cleared.ContentTaint != nil || !bounded.ContentTaint.Active() || !bounded.BoundaryConstraints.Equal(&proto.BoundaryConstraints{NoFileWrites: true}) {
			t.Errorf("with a record %v: sent %+v", had, sent)
		}
		if s.ContentTaint("cleared") != nil || !s.ContentTaint("plain").Active() {
			t.Errorf("with a record %v: the clear reached the wrong record", had)
		}
	}
}

// No write, by whatever path, loosens what a record already restricts (storeLocked); only revoking or deleting the
// session ends that. A put, a load, a switch and its rollback also keep the rules they combine two records by.
func TestStatePersistenceNeverLoosensRestrictions(t *testing.T) {
	boundaries := []*proto.BoundaryConstraints{nil, {NoGitPushMerge: true}, {NoOutwardSend: true, DeniedTools: []string{"bash"}}, {NoFileWrites: true},
		{WritableRoots: []string{"/w"}}, {WritableRoots: []string{"/w/a"}, DeniedTools: []string{"edit"}}, {WritableRoots: []string{"/x"}}}
	rows := rapid.Custom(func(t *rapid.T) wireRow {
		v := wireRow{Launcher: "claude", Cwd: "/w", DispatchReadonly: rapid.Bool().Draw(t, "readonly"), RemoteAgent: rapid.Bool().Draw(t, "remote"),
			Visitor: rapid.Bool().Draw(t, "visitor"), BoundaryConstraints: rapid.SampledFrom(boundaries).Draw(t, "boundary"),
			EnforceReadonlyRuntime: rapid.SampledFrom([]string{"", "r1", "r2"}).Draw(t, "runtime"),
			Guest:                  rapid.SampledFrom([][]string{nil, {}, {"a"}, {"a", "b"}}).Draw(t, "guest"),
			GuestKind:              rapid.SampledFrom([]string{"", "revoked", "guest", GuestMeeting}).Draw(t, "kind")}
		v.EnforceReadonlyOSSandbox = v.EnforceReadonlyRuntime != "" && rapid.Bool().Draw(t, "sandbox")
		return v
	})
	startOf := func(v wireRow) recordwire.AcceptedStart {
		return recordwire.AcceptedStart{Launcher: "agy", Remote: v.RemoteAgent, Dispatch: v.DispatchReadonly, Runtime: v.EnforceReadonlyRuntime, Sandbox: v.EnforceReadonlyOSSandbox}
	}
	writes := map[string]func(s *Store, id, other string, v wireRow){
		"load": func(s *Store, id, _ string, v wireRow) { s.merge(rowsOf(map[string]wireRow{id: v})) },
		"put":  func(s *Store, id, _ string, v wireRow) { s.put(id, decodeRow(v)) },
		"put back": func(s *Store, id, _ string, v wireRow) {
			s.UndoEngineSwitch(snapshotOf(id, v), v.Visitor, nil)
		},
		"start": func(s *Store, id, _ string, v wireRow) { s.AcceptStart(id, startOf(v), "", "") },
		"agy start": func(s *Store, id, _ string, v wireRow) {
			s.AcceptAgyStart(id, startOf(v), "", false, false, modelhttp.Source{}, v.Visitor)
		},
		"agy resume": func(s *Store, id, _ string, v wireRow) {
			s.AcceptAgyResume(id, startOf(v), modelhttp.Source{})
		},
		"assistant": func(s *Store, id, _ string, v wireRow) {
			s.AcceptReadonlyAssistant(id, startOf(v), true, "", false)
		},
		"claim": func(s *Store, id, _ string, _ wireRow) {
			s.ReserveVisitor(id, recordwire.VisitorStart{Launcher: "codex", Cwd: "/w"})
		},
		"boundary":  func(s *Store, id, _ string, v wireRow) { s.SetBoundaryConstraints(id, v.BoundaryConstraints) },
		"ultracode": func(s *Store, id, _ string, _ wireRow) { s.SetUltracode(id, recordwire.Ultracode{}) },
		"adopt":     func(s *Store, id, _ string, v wireRow) { s.AdoptSwitch(savedOf(id, v)) },
		"restore": func(s *Store, id, _ string, v wireRow) {
			s.UndoLaunchSwitch(id, viewOf(id, v).LaunchRestore(), true, "")
		},
		"restore no past": func(s *Store, id, _ string, v wireRow) {
			s.UndoLaunchSwitch(id, viewOf(id, v).LaunchRestore(), false, "claude")
		},
		"promote": func(s *Store, id, other string, _ wireRow) {
			var book panes.PaneBook
			grants, w := noGrants{}, panes.NewWait(other, "w1:p1", "", time.Time{}, false, "")
			book.AddWait(grants, w, "")
			s.PromoteWait(w, id, func(promote func(*panes.PaneBook, panes.GrantStore, time.Time)) {
				promote(&book, grants, time.Now())
			})
		},
		"scan": func(s *Store, id, other string, v wireRow) {
			s.rows["start"] = decodeRow(v)
			s.TransferPaneStart(id, "w1:p1", "start", true, time.Now, placedAt(other, ""), other)
		},
		"revoke": func(s *Store, id, _ string, v wireRow) { s.RevokeGuest(id, v.GuestKind, "") },
		"delete": func(s *Store, id, _ string, _ wireRow) { s.AbandonStart(id) },
	}
	rapid.Check(t, func(t *rapid.T) {
		s, sent := testStore(), map[string]wireRow{}
		s.Connect(func(id string, v Saved) { sent[id] = encodeRow(v.saved) }, nil)
		for range rapid.IntRange(1, 25).Draw(t, "steps") {
			ids := rapid.Permutation([]string{"a", "b"}).Draw(t, "ids")
			op, v := rapid.SampledFrom(slices.Sorted(maps.Keys(writes))).Draw(t, "op"), rows.Draw(t, "row")
			before := map[string]wireRow{}
			for _, id := range ids {
				old, _ := s.stored(id)
				old.BoundaryConstraints = s.BoundaryConstraints(id) // also what is pending for no record yet
				before[id] = old
			}
			_, had := s.stored(ids[0])
			_, revoked := s.RevokedGuestKind(ids[0])
			clear(sent)
			writes[op](s, ids[0], ids[1], v)
			for _, id := range ids {
				now, ok := s.stored(id)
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
			if now, _ := s.stored(ids[0]); had && !revoked && slices.Contains([]string{"put", "load", "adopt", "restore"}, op) {
				if want := combinedRestrictions(op, before[ids[0]], v); !reflect.DeepEqual(restrictionsOf(now), restrictionsOf(want)) {
					t.Fatalf("%s of %+v over %+v: %v, want %v", op, v, before[ids[0]], restrictionsOf(now), restrictionsOf(want))
				}
			}
		}
	})
}

func restrictionsOf(v wireRow) []any {
	return []any{v.DispatchReadonly, v.EnforceReadonlyRuntime, v.EnforceReadonlyOSSandbox, v.BoundaryConstraints, v.RemoteAgent, v.Visitor, v.Guest, v.GuestKind}
}

// loosened names the restrictions of old that v no longer holds.
func loosened(old, v wireRow) (fields []string) {
	for field, loose := range map[string]bool{
		"DispatchReadonly":         old.DispatchReadonly && !v.DispatchReadonly,
		"EnforceReadonlyRuntime":   old.EnforceReadonlyRuntime != "" && v.EnforceReadonlyRuntime != old.EnforceReadonlyRuntime,
		"EnforceReadonlyOSSandbox": old.EnforceReadonlyRuntime != "" && !old.EnforceReadonlyOSSandbox && v.EnforceReadonlyOSSandbox,
		"BoundaryConstraints":      !proto.MergeBoundaryConstraints(old.BoundaryConstraints, v.BoundaryConstraints).Equal(v.BoundaryConstraints),
		"RemoteAgent":              old.RemoteAgent && !v.RemoteAgent,
		"Visitor":                  old.Visitor && !v.Visitor,
		"Guest":                    old.Guest != nil && (v.Guest == nil || len(old.Guest) == 0 && len(v.Guest) > 0),
		"GuestKind":                old.GuestKind != "" && v.GuestKind == "" || SpecificGuestKind(old.GuestKind) != "" && SpecificGuestKind(v.GuestKind) == "",
	} {
		if loose {
			fields = append(fields, field)
		}
	}
	return fields
}

// combinedRestrictions is what op makes of the record cur and the other one, v.
func combinedRestrictions(op string, cur, v wireRow) wireRow {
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
	cur.GuestKind = cmp.Or(SpecificGuestKind(cur.GuestKind, v.GuestKind), cur.GuestKind, v.GuestKind)
	if op == "load" && v.Guest != nil && len(v.Guest) == 0 {
		cur.Guest, cur.GuestKind = v.Guest, cmp.Or(SpecificGuestKind(cur.GuestKind), "revoked")
	} else if cur.Guest == nil {
		cur.Guest = v.Guest
	}
	return cur
}
