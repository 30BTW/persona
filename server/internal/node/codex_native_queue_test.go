package node

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexNativeQueueProjection(t *testing.T) {
	sqlite := sqlite3WithJSON(t)
	n := remoteTestNode(t)
	home := t.TempDir()
	path := realPath(writeAppRollout(t, home, remoteRaw, t.TempDir(), time.Now()))
	n.registerCodex(home, remoteRaw, path)
	_, _ = connectRemoteFixture(t, n, home, "queue-owner", remoteRaw)
	db := filepath.Join(home, "queue_1.sqlite")
	sql := func(query string) {
		t.Helper()
		if out, err := exec.Command(sqlite, db, query).CombinedOutput(); err != nil {
			t.Fatalf("sqlite: %v: %s", err, out)
		}
	}
	sql(`CREATE TABLE queued_items(id TEXT PRIMARY KEY, thread_id TEXT, payload_json TEXT, queue_order INTEGER, created_at_ms INTEGER);
 INSERT INTO queued_items VALUES ('first','` + remoteRaw + `','{"UserInput":{"client_id":"one","content":[{"type":"text","text":"same follow-up"}]}}',1,1);
 INSERT INTO queued_items VALUES ('second','` + remoteRaw + `','{"UserInput":{"client_id":"two","content":[{"type":"text","text":"same follow-up"}]}}',2,2);
 INSERT INTO queued_items VALUES ('other','` + remoteOther + `','{"UserInput":{"content":[{"type":"text","text":"other thread"}]}}',1,1);`)
	check := func(want []string) {
		t.Helper()
		for _, row := range n.codexSessions(map[string]bool{}) {
			if row.SourceThreadID != remoteRaw {
				continue
			}
			if !reflect.DeepEqual(row.Queued, want) {
				t.Fatalf("queue = %v, want %v", row.Queued, want)
			}
			// Edit and Delete go through the connected app-server owner (#25130); the projection adds no control of its
			// own, and Send now stays off.
			if caps := row.Capabilities; caps.QueueEdit == nil || !*caps.QueueEdit || (caps.QueueSendNow != nil && *caps.QueueSendNow) {
				t.Fatal("queue controls are not the app-server owner's")
			}
			return
		}
		t.Fatal("missing remote session")
	}
	check([]string{"same follow-up", "same follow-up"})
	sql("DELETE FROM queued_items WHERE id='first'")
	check([]string{"same follow-up"})
	sql("ALTER TABLE queued_items RENAME TO unavailable_items")
	check([]string{"same follow-up"}) // Failed inventory must preserve the last confirmed queue.
	sql("ALTER TABLE unavailable_items RENAME TO queued_items")
	// A fresh reader reconstructs the pending queue, independently of a send receipt.
	queued, err := codexNativeQueue(home)
	if err != nil || !reflect.DeepEqual(queued[remoteRaw], []string{"same follow-up"}) {
		t.Fatalf("reload = %v, %v", queued, err)
	}
	sql("DELETE FROM queued_items WHERE id='second'")
	check(nil)
}

// Reload reads a complete session row rather than the sender's optimistic queue.
// A history scan gap is not evidence that Codex consumed the queued input.
func TestCodexNativeQueueSurvivesUnavailableHomeAndRefresh(t *testing.T) {
	sqlite := sqlite3WithJSON(t)
	n := remoteTestNode(t)
	home := realPath(t.TempDir())
	n.configureCodex(proto.CodexConfig{Homes: []string{home}})
	path := realPath(writeAppRollout(t, home, remoteRaw, t.TempDir(), time.Now()))
	n.registerCodex(home, remoteRaw, path)
	connectRemoteFixture(t, n, home, "refresh-owner", remoteRaw)
	db := filepath.Join(home, "queue_1.sqlite")
	write := func(query string) {
		t.Helper()
		if out, err := exec.Command(sqlite, db, query).CombinedOutput(); err != nil {
			t.Fatalf("native queue: %v: %s", err, out)
		}
	}
	write(`CREATE TABLE queued_items(id TEXT PRIMARY KEY, thread_id TEXT, payload_json TEXT, queue_order INTEGER, created_at_ms INTEGER);
 INSERT INTO queued_items VALUES ('pending','` + remoteRaw + `','{"UserInput":{"client_id":"reload-input","content":[{"type":"text","text":"Keep queued across reload"}]}}',0,1);`)
	unavailable := false
	read := func(want []string) {
		t.Helper()
		pass := newCodexListPass()
		for _, row := range n.codexSessionsIn(map[string]bool{}, pass) {
			if row.SourceThreadID != remoteRaw {
				continue
			}
			if unavailable && !pass.unavailable[row.SessionID] {
				t.Fatal("test did not exercise unavailable-home recovery")
			}
			// Cross the same JSON boundary as a new client restoring the complete row.
			raw, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			var restored proto.Session
			if err := json.Unmarshal(raw, &restored); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(restored.Queued, want) {
				t.Fatalf("refresh queue = %v, want %v", restored.Queued, want)
			}
			// The owner's Edit / Delete (#25130) survive the refresh; Send now stays unsupported.
			if caps := restored.Capabilities; caps == nil || caps.QueueEdit == nil || !*caps.QueueEdit || caps.QueueSendNow == nil || *caps.QueueSendNow {
				t.Fatal("refresh changed the native queue controls")
			}
			return
		}
		t.Fatal("test thread is missing")
	}
	queued := []string{"Keep queued across reload"}
	read(queued)

	// An overdue history probe makes the home unavailable without depending on
	// timing or consuming the shared scanner slots used by other test workers.
	n.codices.index.mu.Lock()
	if n.codices.index.probes == nil {
		n.codices.index.probes = map[string]*codexHomeRun{}
	}
	n.codices.index.probes[home] = &codexHomeRun{started: time.Now().Add(-time.Minute), done: make(chan struct{})}
	n.codices.index.mu.Unlock()
	t.Cleanup(func() {
		n.codices.index.mu.Lock()
		delete(n.codices.index.probes, home)
		n.codices.index.mu.Unlock()
	})
	unavailable = true
	read(queued)
	read(queued) // Repeated refreshes preserve confirmed pending input.

	write("DELETE FROM queued_items WHERE id='pending'")
	read(queued) // An unreadable home is still not proof of consumption.
	n.codices.index.mu.Lock()
	delete(n.codices.index.probes, home)
	n.codices.index.homes[home].fresh = time.Time{}
	n.codices.index.mu.Unlock()
	unavailable = false
	read(nil) // A recovered inventory replays the authoritative empty native queue.
}

func TestCodexNativeQueueCachesByFileStamp(t *testing.T) {
	sqlite := sqlite3WithJSON(t)
	home := t.TempDir()
	db := filepath.Join(home, "queue_1.sqlite")
	sql := func(query string) {
		t.Helper()
		if out, err := exec.Command(sqlite, db, query).CombinedOutput(); err != nil {
			t.Fatalf("sqlite: %v: %s", err, out)
		}
	}
	sql(`PRAGMA journal_mode=WAL;
CREATE TABLE queued_items(id TEXT PRIMARY KEY, thread_id TEXT, payload_json TEXT, queue_order INTEGER, created_at_ms INTEGER);
INSERT INTO queued_items VALUES ('one','` + remoteRaw + `','{"UserInput":{"content":[{"type":"text","text":"first"}]}}',1,1);`)

	var calls atomic.Int32
	origQuery := codexNativeQueueQuery
	codexNativeQueueQuery = func(ctx context.Context, path, q string, into any) error {
		calls.Add(1)
		return origQuery(ctx, path, q, into)
	}
	t.Cleanup(func() {
		codexNativeQueueQuery = origQuery
		codexNativeQueueCache.Lock()
		delete(codexNativeQueueCache.byHome, home)
		codexNativeQueueCache.Unlock()
	})

	// First read queries SQLite once.
	got, err := codexNativeQueue(home)
	if err != nil || !reflect.DeepEqual(got[remoteRaw], []string{"first"}) {
		t.Fatalf("first read = %v, %v", got, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls after first read = %d, want 1", calls.Load())
	}

	// Unchanged DB/WAL hits the cache without spawning sqlite3.
	got, err = codexNativeQueue(home)
	if err != nil || !reflect.DeepEqual(got[remoteRaw], []string{"first"}) {
		t.Fatalf("cached read = %v, %v", got, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls after cached read = %d, want 1", calls.Load())
	}

	// Mutating the returned map does not corrupt the cache.
	got[remoteRaw][0] = "mutated"
	got2, err := codexNativeQueue(home)
	if err != nil || !reflect.DeepEqual(got2[remoteRaw], []string{"first"}) {
		t.Fatalf("cache polluted = %v, %v", got2, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls after clone check = %d, want 1", calls.Load())
	}

	// Updating the DB invalidates the stamp and refreshes the queue.
	sql(`INSERT INTO queued_items VALUES ('two','` + remoteRaw + `','{"UserInput":{"content":[{"type":"text","text":"second"}]}}',2,2);`)
	got, err = codexNativeQueue(home)
	if err != nil || !reflect.DeepEqual(got[remoteRaw], []string{"first", "second"}) {
		t.Fatalf("refreshed read = %v, %v", got, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls after DB update = %d, want 2", calls.Load())
	}

	// Removing queue_*.sqlite clears cached entries without spawning sqlite3.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(db + suffix)
	}
	got, err = codexNativeQueue(home)
	if err != nil || len(got) != 0 {
		t.Fatalf("removed db read = %v, %v", got, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls after DB removal = %d, want 2", calls.Load())
	}
}
