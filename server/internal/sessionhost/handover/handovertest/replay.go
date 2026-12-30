//go:build !windows

package handovertest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
)

type Resident struct {
	StoreDir   func(string) string
	RecordPath func(string, string) string
	ID         func() string
	Exit       func(*testing.T)
	Scan       func(context.Context, string, string, func(string, ...any))
}

func (r Resident) Forward(t *testing.T, dir string, count int) {
	t.Helper()
	store := handover.NewStore(r.StoreDir(dir))
	first, err := store.Current()
	if err != nil {
		t.Fatal(err)
	}
	for range count {
		r.Exit(t)
		cur, err := store.Current()
		if err != nil || cur.Digest != first.Digest || cur.Generation != first.Generation {
			t.Fatalf("unclaimed generation changed: %v, %v", cur.Generation, err)
		}
		r.Scan(t.Context(), dir, "next", t.Logf)
	}
}

// Block only the commit rename, after the coordinator has read the previous
// watermark and verified the live inventory. This also works as root.
type BlockRunnerCommit struct {
	sessionhost.Host
	Path string
}

func (h BlockRunnerCommit) List(ctx context.Context) ([]sessionhost.Hosted, error) {
	list, err := h.Host.List(ctx)
	if err != nil {
		return nil, err
	}
	return list, os.Mkdir(h.Path, 0700)
}

func ReplayCases(t *testing.T, run func(*testing.T, string, int)) {
	for _, tc := range []struct {
		name  string
		extra int
	}{
		{"double", 1}, {"triple", 2}, {"crash", 0}, {"stale", 1},
		{"commit", 1}, {"persistent", 0}, {"publish", 1}, {"pointerCrash", 1},
		{"during", 0}, {"after", 0}, {"unreadable", 1}, {"lost", 1}, {"staleCopy", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run(t, tc.name, tc.extra)
		})
	}
}

func (r Resident) Gap(t *testing.T, dir, id, name string, meta runnerproto.Metadata, exit, start func()) (handover.Store, sessionhost.Snapshot, func() bool) {
	root := r.StoreDir(dir)
	current := filepath.Join(root, "current")
	if name == "publish" {
		if err := os.MkdirAll(current, 0700); err != nil {
			t.Fatal(err)
		}
	}
	exit()
	if name == "publish" {
		if err := os.Remove(current); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(r.RecordPath(dir, id)); err != nil {
			t.Fatal(err)
		}
	}
	start()
	r.Scan(t.Context(), dir, "v2", t.Logf)

	store := handover.NewStore(r.StoreDir(dir))
	first, err := store.Current()
	if err != nil || len(first.Entries) != 1 {
		t.Fatal(err, len(first.Entries))
	}
	alive := func() bool { h, e := noderunner.Probe(t.Context(), dir, id); return e == nil && h.Alive }
	if !alive() {
		t.Fatal("not alive before second switch")
	}
	t.Cleanup(func() {
		if alive() {
			_, _ = noderunner.Reclaim(t.Context(), dir, id)
		}
	})

	gap, err := noderunner.Dial(t.Context(), meta, first.Entries[0].OutSeq)
	if err != nil {
		t.Fatal(err)
	}
	defer gap.Close()
	if err := gap.Send(runnerproto.Request{Type: runnerproto.RequestInput, Data: []byte("{\"type\":\"user\"}\n")}); err != nil {
		t.Fatal(err)
	}
	timer := time.AfterFunc(5*time.Second, func() { gap.Close() })
	defer timer.Stop()
	for {
		ev, err := gap.Next()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(ev.Data), "hello") {
			t.Logf("observed answer in runner seq=%d cursor=%d", ev.Seq, first.Entries[0].OutSeq)
			break
		}
	}
	timer.Stop()
	gap.Close()

	if name == "stale" {
		gone := first.Entries[0]
		gone.Conv = sessionhost.ConvID(r.ID())
		first.Entries = append(first.Entries, gone)
		if _, err := store.Write(first); err != nil {
			t.Fatal(err)
		}
	}
	if name == "pointerCrash" {
		if err := os.Remove(current); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(r.RecordPath(dir, id)); err != nil {
			t.Fatal(err)
		}
		r.Scan(t.Context(), dir, "recovery", t.Logf)
	}
	r.unclear(t, dir, id, name, first, alive)
	return store, first, alive
}

// unclear starts a node while its list cannot be read, or beside an older
// copy of it. No independent record can make up for the list.
func (r Resident) unclear(t *testing.T, dir, id, name string, first sessionhost.Snapshot, alive func() bool) {
	t.Helper()
	root := r.StoreDir(dir)
	gen, committed := filepath.Join(root, "gen-1.json"), filepath.Join(root, "committed")
	unsaved := filepath.Join(root, "unsaved-copy")
	var restore func() error
	switch name {
	case "unreadable":
		restore = func() error { return os.Remove(committed) }
		if err := os.Mkdir(committed, 0700); err != nil {
			t.Fatal(err)
		}
	case "lost": // neither the generation nor its copy could be written
		restore = func() error { return os.Rename(gen+".away", gen) }
		if err := errors.Join(os.Rename(gen, gen+".away"), os.WriteFile(unsaved, nil, 0600)); err != nil {
			t.Fatal(err)
		}
	case "staleCopy":
		first.Entries, first.CreatedAt = nil, first.CreatedAt.Add(-time.Second)
		aside := t.TempDir()
		_, err := handover.NewStore(aside).Write(first)
		data, rerr := os.ReadFile(filepath.Join(aside, "gen-1.json"))
		if err = errors.Join(err, rerr, os.WriteFile(unsaved, data, 0600)); err != nil {
			t.Fatal(err)
		}
	default:
		return
	}
	if err := os.Remove(r.RecordPath(dir, id)); err != nil {
		t.Fatal(err)
	}
	r.Scan(t.Context(), dir, "unclear", t.Logf)
	if !alive() {
		t.Fatal("stopped a live conversation on an unreadable or outdated list")
	}
	if restore != nil {
		if err := restore(); err != nil {
			t.Fatal(err)
		}
		r.Scan(t.Context(), dir, "again", t.Logf)
	}
}

// Installed checks that a crash right after the readers were installed finds
// a record of the session before the marker that covered it is gone.
func (r Resident) Installed(t *testing.T, dir, id string) {
	t.Helper()
	_, marked := os.Stat(filepath.Join(r.StoreDir(dir), "installing"))
	if _, err := os.Stat(r.RecordPath(dir, id)); err != nil && marked != nil {
		t.Fatalf("neither a record nor the installation marker: %v", err)
	}
}

func (r Resident) Empty(t *testing.T, dir string) {
	store := handover.NewStore(r.StoreDir(dir))
	if _, err := store.Write(sessionhost.Snapshot{Generation: 1, Entries: []sessionhost.Hosted{{
		Conv: "finished", Phase: sessionhost.PhaseRunning, HostImpl: sessionhost.ImplNodeRunner,
	}}}); err != nil {
		t.Fatal(err)
	}
	if err := store.Commit(1); err != nil {
		t.Fatal(err)
	}
	r.Scan(t.Context(), dir, "middle", t.Logf)
	r.Exit(t)
	snap, err := store.Current()
	if err != nil || snap.Generation != 2 || len(snap.Entries)+len(snap.Companions) != 0 {
		t.Fatalf("empty cut: %+v %v", snap, err)
	}
}

func (r Resident) FirstProcess(t *testing.T) (string, string, context.Context) {
	dir, err := os.MkdirTemp("", "nhp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, _ = noderunner.ReclaimAll(ctx, dir)
		os.RemoveAll(dir)
	})
	id := r.ID()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRunnerHandoverNodeProcessA$", "-test.count=1")
	cmd.Env = append(os.Environ(), "PERSONA_TEST_HANDOVER_DIR="+dir, "PERSONA_TEST_HANDOVER_CONV="+id)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node A: %v\n%s", err, out)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "a.done")); string(got) != id {
		t.Fatalf("node A did not finish its hot exit:\n%s", out)
	}
	return dir, id, ctx
}

func (r Resident) Codex(t *testing.T, dir string, entry sessionhost.Hosted, extra int) sessionhost.Hosted {
	store := handover.NewStore(r.StoreDir(dir))
	if _, err := store.Write(sessionhost.Snapshot{Generation: 1, Entries: []sessionhost.Hosted{entry}}); err != nil {
		t.Fatal(err)
	}
	r.Scan(t.Context(), dir, "middle", t.Logf)
	r.Forward(t, dir, extra)
	snap, err := store.Current()
	if err != nil || len(snap.Entries) != 1 {
		t.Fatalf("lost Codex entry: %v", err)
	}
	entry = snap.Entries[0]
	return entry
}

// CodexRecord starts a node over a conversation it keeps, whose record is
// filed under its session and not under its runner. The next switch loses the
// generation, so that record is all that is left of the conversation.
func (r Resident) CodexRecord(t *testing.T, dir, session string, entry sessionhost.Hosted) sessionhost.Hosted {
	t.Helper()
	store := handover.NewStore(r.StoreDir(dir))
	if _, err := store.Write(sessionhost.Snapshot{Generation: 1, Entries: []sessionhost.Hosted{entry}}); err != nil {
		t.Fatal(err)
	}
	other := r.ID()
	for _, id := range []string{session, other} {
		r.codexRecord(t, dir, id, entry.AdapterBlob)
	}
	r.Scan(t.Context(), dir, "middle", t.Logf)
	if _, err := os.Stat(r.RecordPath(dir, other)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the record of a session nothing keeps is still there: %v", err)
	}
	if _, err := os.Stat(r.RecordPath(dir, session)); err != nil {
		t.Errorf("the kept conversation lost its record: %v", err)
	}
	if err := os.WriteFile(filepath.Join(r.StoreDir(dir), "gen-1.json"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	r.Scan(t.Context(), dir, "last", t.Logf)
	snap, err := store.Current()
	if err != nil || len(snap.Entries) != 1 || snap.Entries[0].Conv != entry.Conv {
		t.Fatalf("the second switch lost the conversation, its answer is never replayed: %d entries, %v", len(snap.Entries), err)
	}
	return snap.Entries[0]
}

// codexRecord writes the periodic record of session: the process state of an
// app-server conversation with the whole adapter state beside it.
func (r Resident) codexRecord(t *testing.T, dir, session string, blob []byte) {
	t.Helper()
	var state struct {
		Proc map[string]any `json:"proc"`
	}
	if err := json.Unmarshal(blob, &state); err != nil || state.Proc["conv"] == nil {
		t.Fatalf("adapter state without a process: %v", err)
	}
	state.Proc["conv"], state.Proc["app_server"] = session, json.RawMessage(blob)
	data, err := json.Marshal(state.Proc)
	path := r.RecordPath(dir, session)
	if err = errors.Join(err, os.MkdirAll(filepath.Dir(path), 0700), os.WriteFile(path, data, 0600)); err != nil {
		t.Fatal(err)
	}
}

// Listed is the entry of the runner named key, which must run runtime.
func Listed(t *testing.T, listed []sessionhost.Hosted, key, runtime string) sessionhost.Hosted {
	t.Helper()
	for _, e := range listed {
		if string(e.Conv) == key && e.Runtime == runtime {
			return e
		}
	}
	t.Fatalf("runner %s not listed as a %s one: %+v", key, runtime, listed)
	return sessionhost.Hosted{}
}

// BlockStorage keeps committed unreadable through both adoption attempts.
// Restore storage only after the answer arrives on the first connection.
func (r Resident) BlockStorage(t *testing.T, dir string, record func(context.Context)) func() {
	t.Helper()
	root := r.StoreDir(dir)
	marker := filepath.Join(root, "committed")
	if err := os.Mkdir(marker, 0700); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		done := make(chan struct{})
		go func() { defer close(done); record(ctx) }()
		defer func() { cancel(); <-done }()
		store := handover.NewStore(root)
		for {
			select {
			case <-ctx.Done():
				t.Fatal("commit did not recover on the same connection")
			case <-time.After(50 * time.Millisecond):
				if gen, err := store.Committed(); err == nil && gen == 1 {
					return
				}
			}
		}
	}
}
