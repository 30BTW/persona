//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestStaleTodoPostgresDigestAndDedup(t *testing.T) {
	ctx := context.Background()
	database := todoTestDB(t)
	s, f := newQuietServiceOn(t, database)
	one := 1
	setSettings(t, s, func(v *Settings) {
		v.Main = "conv1"
		v.StaleTodoAfterMinutes = &one
	})
	now := time.Now().UTC()
	old := now.Add(-3 * time.Minute)
	const id = "todo_stale_e2e_live"
	if err := database.CreateTodo(ctx, db.TodoRow{ID: id, Title: "STALE-E2E 隔离验收测试待办",
		Notes: "temporary isolated acceptance row", Origin: "conv1", CreatedAt: old, UpdatedAt: old}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateTodo(ctx, db.TodoRow{ID: "todo_stale_e2e_fresh", Title: "STALE-E2E 新待办",
		Origin: "conv1", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	reloadTodos(t, s)
	s.sweepStaleTodos(ctx, now)
	g := queuedStaleSignal(t, s, id)
	if _, _, ok := staleTodoCandidate(todoNow(s, "todo_stale_e2e_fresh"), now, time.Minute); ok {
		t.Fatal("fresh test to-do must not be stale")
	}
	dispatchSupervisionNow(t, s, g)
	var reminder string
	for _, text := range f.noticesTo("conv1") {
		if strings.Contains(text, id) || strings.Contains(text, "STALE-E2E") {
			reminder = text
		}
	}
	if reminder == "" || !strings.Contains(reminder, "stale_todo") || !strings.Contains(reminder, "分钟没有记录到待办更新") || strings.Contains(reminder, "至少 24 小时") {
		t.Fatalf("wrong stale reminder for a one-minute threshold: %s", reminder)
	}
	t.Logf("POSTGRES_REMINDER_TEXT:\n%s", reminder)
	before := len(f.noticesTo("conv1"))
	s.supervise.staleTodoMu.Lock()
	s.supervise.lastStaleSweep = time.Time{}
	s.supervise.staleTodoMu.Unlock()
	s.sweepStaleTodos(ctx, now.Add(6*time.Minute))
	s.sendDigest(ctx)
	if got := len(f.noticesTo("conv1")); got != before {
		t.Fatalf("repeat scan sent another reminder: notices %d -> %d", before, got)
	}
	var dedup map[string]superviseFingerprint
	if _, err := database.Setting(ctx, superviseDedupKey, &dedup); err != nil {
		t.Fatal(err)
	}
	found := false
	for key, fp := range dedup {
		if strings.Contains(key, id) && fp.Stale && fp.Todo == id {
			found = true
			t.Logf("E2E_DEDUP key=%s at=%s phase=%s", key, fp.At.Format(time.RFC3339), fp.Key)
		}
	}
	if !found {
		t.Fatalf("durable stale fingerprint missing for %s: %#v", id, dedup)
	}

	// A new Service loads the same Postgres settings, as a manager replacement would. The old stagnation phase must
	// stay acknowledged rather than being delivered again after the in-memory queue and throttle are gone.
	restarted, rf := newQuietServiceOn(t, database)
	setSettings(t, restarted, func(v *Settings) {
		v.Main = "conv1"
		v.StaleTodoAfterMinutes = &one
	})
	reloadTodos(t, restarted)
	restarted.sweepStaleTodos(ctx, time.Now().UTC().Add(7*time.Minute))
	restarted.sendDigest(ctx)
	for _, text := range rf.noticesTo("conv1") {
		if strings.Contains(text, "stale_todo") && strings.Contains(text, id) {
			t.Fatalf("replacement Service repeated an acknowledged stale phase: %s", text)
		}
	}
}
