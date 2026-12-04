package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// scheduleListGateStore wraps the in-memory schedule store and parks the first full-list call (extension == "")
// after signaling listed. It reproduces the uninstall/rename interleaving the round-3 GPT review found
// (#22929): reconcile has taken its registry snapshot — the extension still looks runnable — but has not yet
// read the rows when the registry change hook deletes them. The gate blocks inside the list call, before
// reconcile takes its operation lock, so the uninstall's delete runs in the snapshot/list gap exactly as in
// production.
type scheduleListGateStore struct {
	*memScheduleStore
	once    sync.Once
	listed  chan struct{}
	release chan struct{}
}

func (g *scheduleListGateStore) ExtensionSchedules(ctx context.Context, extension string) ([]db.ExtensionScheduleRow, error) {
	if extension == "" {
		g.once.Do(func() {
			close(g.listed)
			<-g.release
		})
	}
	return g.memScheduleStore.ExtensionSchedules(ctx, extension)
}

// scheduleArmGateStore wraps the in-memory store and parks the first Arm for the target key after signaling
// armEntered. It lets a test observe reconcile while it holds the scheduler's operation lock inside the arm phase.
type scheduleArmGateStore struct {
	*memScheduleStore
	once       sync.Once
	armExt     string
	armContrib string
	armEntered chan struct{}
	releaseArm chan struct{}
}

func (g *scheduleArmGateStore) ArmExtensionSchedule(ctx context.Context, row db.ExtensionScheduleRow) error {
	if row.Extension == g.armExt && row.Contribution == g.armContrib {
		g.once.Do(func() {
			close(g.armEntered)
			<-g.releaseArm
		})
	}
	return g.memScheduleStore.ArmExtensionSchedule(ctx, row)
}

// waitScheduleTestDone waits for a goroutine driving a scheduler call to finish, failing the test on a bounded
// timeout instead of hanging the package. It uses a channel select, never a fixed sleep (the sleep ratchet holds
// this package's new test files at zero time.Sleep calls).
func waitScheduleTestDone(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// TestScheduleReconcileUninstallDeleteAtomic retains the blocking interleaving from the #22929 round-3 review.
// An in-flight reconcile snapshots an installed schedule extension, then the real uninstall route runs the
// registry Change hook and deletes the extension's rows before reconcile lists them. Before the fix reconcile
// re-armed its stale snapshot and resurrected a live extension_schedules row after the successful uninstall; the
// next reconciliation only paused that orphan, so it persisted. The fix revalidates the live registry before
// arming and serializes the arm/pause phase with the delete on the scheduler's operation lock, so the delete is
// the authoritative transition and no row survives.
func TestScheduleReconcileUninstallDeleteAtomic(t *testing.T) {
	h, _ := extensionTestHub(t)
	s, mem, _ := newTestScheduleScheduler(t, h)
	const id = "sched-atomic-uninstall"
	installScheduleForTest(t, h, id, `[{"id":"job","title":"Job","every_minutes":5}]`)
	ctx := context.Background()
	key := scheduleKey(id, "job")

	// Arm the stable row first, as in a running hub.
	s.reconcile(ctx)
	if _, ok := scheduleRowMap(t, mem)[key]; !ok {
		t.Fatal("setup reconcile did not arm the job")
	}

	gate := &scheduleListGateStore{
		memScheduleStore: mem,
		listed:           make(chan struct{}),
		release:          make(chan struct{}),
	}
	s.setStore(gate)

	recDone := make(chan struct{})
	go func() {
		s.reconcile(ctx)
		close(recDone)
	}()
	<-gate.listed // the snapshot walk is done; reconcile is parked at the row list

	// The real uninstall: it removes the registry entry and invokes the Change hook whose delete must win.
	code, out := call(t, h.routes(), "DELETE", "/api/v1/extensions/"+id+"/-/", h.cfg.Token, "")
	if code != 200 {
		t.Fatalf("uninstall: %d %v", code, out)
	}

	close(gate.release)
	waitScheduleTestDone(t, recDone, "the in-flight reconcile after the list gate released")

	if rows, err := mem.ExtensionSchedules(ctx, id); err != nil {
		t.Fatal(err)
	} else if len(rows) != 0 {
		t.Fatalf("uninstall rows were resurrected by the in-flight reconcile: %+v", rows)
	}
	if rows := scheduleRowMap(t, mem); len(rows) != 0 {
		t.Fatalf("no schedule row may survive the uninstall, got %+v", rows)
	}
}

// TestScheduleReconcileDeleteSerializesWithReconcile proves the dedicated operation lock: while reconcile is
// inside its arm phase (blocked in the instrumented Arm and therefore holding opMu), the uninstall/rename delete
// path blocks on the same lock. The test observes the held lock with TryLock, releases the arm, and joins both
// paths; the delete then runs last and leaves no row. This is the same delete call the rename hook makes for the
// old id, so the rename ordering is serialized by the same guarantee.
func TestScheduleReconcileDeleteSerializesWithReconcile(t *testing.T) {
	h, _ := extensionTestHub(t)
	s, mem, _ := newTestScheduleScheduler(t, h)
	const id = "sched-atomic-lock"
	installScheduleForTest(t, h, id, `[{"id":"job","title":"Job","every_minutes":5}]`)
	ctx := context.Background()
	key := scheduleKey(id, "job")

	s.reconcile(ctx)
	if _, ok := scheduleRowMap(t, mem)[key]; !ok {
		t.Fatal("setup reconcile did not arm the job")
	}
	// Remove the row so the racing reconcile takes the no-row arm path and reaches the gated Arm.
	if err := mem.DeleteExtensionSchedules(ctx, id); err != nil {
		t.Fatal(err)
	}

	gate := &scheduleArmGateStore{
		memScheduleStore: mem,
		armExt:           id,
		armContrib:       "job",
		armEntered:       make(chan struct{}),
		releaseArm:       make(chan struct{}),
	}
	s.setStore(gate)

	recDone := make(chan struct{})
	go func() {
		s.reconcile(ctx)
		close(recDone)
	}()
	<-gate.armEntered // reconcile is inside Arm, holding s.opMu

	delDone := make(chan struct{})
	go func() {
		h.deleteExtensionSchedules(ctx, id)
		close(delDone)
	}()

	// Deterministic mutual-exclusion check: the parked reconcile owns the operation lock.
	if s.opMu.TryLock() {
		s.opMu.Unlock()
		t.Fatal("reconcile must hold the schedule operation lock across the arm/pause phase")
	}

	close(gate.releaseArm)
	waitScheduleTestDone(t, recDone, "the locked reconcile")
	waitScheduleTestDone(t, delDone, "the serialized delete after reconcile released the lock")

	if rows := scheduleRowMap(t, mem); len(rows) != 0 {
		t.Fatalf("the serialized delete must be the last writer and remove the armed row, got %+v", rows)
	}
}

// TestScheduleReconcileRenameDeleteAtomic retains the blocking rename finding from the #22929 round-4 GPT review.
// A real market rename commits the identity transition: the registry map swaps the old public id for the new one and
// keeps the old id only as a committed alias (extension.Record.Aliases), while the Change hook deletes the old id's
// schedule rows. An in-flight reconcile that snapshotted the old id and is parked at its row list must not, after the
// rename, revalidate the old id through Registry.Snapshot (which canonicalizes the alias to the new record) and arm a
// live row under the old alias. The revalidation must read the exact registry slot (SnapshotExact) and reject a
// snapshot whose Record.ID differs from the key. Before the fix the gated reconcile resurrected an `every:5` row
// under `sched-alias-old`; the next reconcile only paused that orphan instead of deleting it, breaking delete-on-rename.
func TestScheduleReconcileRenameDeleteAtomic(t *testing.T) {
	h, phone, _ := marketDevices(t)
	mux := h.routes()
	s, mem, _ := newTestScheduleScheduler(t, h)

	const oldID = "sched-alias-old"
	const newID = "sched-alias-new"
	const contribution = "job"
	schedulesJSON := `[{"id":"` + contribution + `","title":"Job","every_minutes":5}]`
	ctx := context.Background()
	oldKey := scheduleKey(oldID, contribution)
	newKey := scheduleKey(newID, contribution)

	// The v1 package declares the schedule job under the old id and runs the PERSONA_TEST_PLUGIN=schedules fixture.
	dir, _ := schedulePackageDir(t, oldID, "1.0.0", schedulesJSON)
	mk := newUpgradeMarket(t)
	h.extensions.markets.client = mk.srv.Client()
	mk.publish(dir)

	// Add the fake market and install the old-id extension from it: a market origin is required for a committed
	// rename (the identity plan rejects a dir-source RenameFrom).
	code, market := call(t, mux, "POST", "/api/v1/extensions/-/markets", phone,
		fmt.Sprintf(`{"spec":%q}`, mk.srv.URL+"/plugins/"))
	if code != 200 {
		t.Fatalf("add market: %d %+v", code, market)
	}
	mid, _ := market["id"].(string)
	if mid == "" {
		t.Fatalf("market response has no id: %+v", market)
	}
	code, pv := call(t, mux, "POST", "/api/v1/extensions/-/catalog/preview", phone,
		fmt.Sprintf(`{"market":%q,"extension":%q}`, mid, oldID))
	if code != 200 {
		t.Fatalf("preview old id: %d %+v", code, pv)
	}
	code, installed := call(t, mux, "POST", "/api/v1/extensions/-/install", phone,
		fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, pv["preview_id"], pv["permissions_digest"]))
	if code != 200 {
		t.Fatalf("install old id from market: %d %+v", code, installed)
	}

	// The running hub has the old-id row armed, as in production.
	s.reconcile(ctx)
	if _, ok := scheduleRowMap(t, mem)[oldKey]; !ok {
		t.Fatal("setup reconcile did not arm the old-id job")
	}
	if p := h.extensions.reg.SnapshotExact(oldID); p == nil || p.Record.ID != oldID {
		t.Fatalf("old id must be the canonical exact slot after install: %+v", p)
	}

	// Publish the renamed successor (new id, 1.1.0) whose catalog entry replaces the old id, then refresh the index.
	editManifest(t, dir, func(m map[string]any) {
		m["id"] = newID
		m["version"] = "1.1.0"
	})
	mk.publish(dir)
	mk.mu.Lock()
	var catalog map[string]any
	if err := json.Unmarshal(mk.index, &catalog); err != nil {
		mk.mu.Unlock()
		t.Fatal(err)
	}
	plugins, _ := catalog["plugins"].([]any)
	if len(plugins) != 1 {
		mk.mu.Unlock()
		t.Fatalf("market index must list one plugin, got %d", len(plugins))
	}
	plugins[0].(map[string]any)["replaces"] = oldID
	mk.index, _ = json.Marshal(catalog)
	mk.mu.Unlock()
	if _, err := h.marketRead(ctx, mid); err != nil {
		t.Fatalf("refresh market index: %v", err)
	}

	// Gate the next reconcile in its full row list: the registry snapshot walk has already captured the old id.
	gate := &scheduleListGateStore{
		memScheduleStore: mem,
		listed:           make(chan struct{}),
		release:          make(chan struct{}),
	}
	s.setStore(gate)
	recDone := make(chan struct{})
	go func() {
		s.reconcile(ctx)
		close(recDone)
	}()
	<-gate.listed

	// Commit the real rename through the market preview + install route. The registry swaps the exact slot to the
	// new id and retains the old id as an alias; the Change hook deletes the old-id schedule rows.
	code, renamePV := call(t, mux, "POST", "/api/v1/extensions/-/catalog/preview", phone,
		fmt.Sprintf(`{"market":%q,"extension":%q}`, mid, newID))
	if code != 200 || renamePV["rename_from"] != oldID {
		t.Fatalf("rename preview: code=%d pv=%+v", code, renamePV)
	}
	code, changed := call(t, mux, "POST", "/api/v1/extensions/-/install", phone,
		fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, renamePV["preview_id"], renamePV["permissions_digest"]))
	if code != 200 || changed["id"] != newID {
		t.Fatalf("rename install: code=%d changed=%+v", code, changed)
	}
	if p := h.extensions.reg.SnapshotExact(oldID); p != nil {
		t.Fatalf("the rename must remove the old id's exact registry slot, got %+v", p.Record)
	}
	if got := h.extensions.reg.CanonicalID(oldID); got != newID {
		t.Fatalf("the committed rename must keep %s as an alias canonicalizing to %s, got %s", oldID, newID, got)
	}

	close(gate.release)
	waitScheduleTestDone(t, recDone, "the in-flight reconcile after the list gate released")

	// The stale reconcile must not recreate a live row under the old alias id.
	if rows, err := mem.ExtensionSchedules(ctx, oldID); err != nil {
		t.Fatal(err)
	} else if len(rows) != 0 {
		t.Fatalf("stale reconcile resurrected old-id rows after the real rename: %+v", rows)
	}
	if _, ok := scheduleRowMap(t, mem)[oldKey]; ok {
		t.Fatalf("old alias key %+v survived the gated reconcile", oldKey)
	}

	// The next reconcile (the rename kick wakes the loop; driven directly here) arms the new id's job and never
	// touches the old alias.
	s.reconcile(ctx)
	if _, ok := scheduleRowMap(t, mem)[newKey]; !ok {
		t.Fatal("the renamed extension's job was not armed under the new id")
	}
	if rows, err := mem.ExtensionSchedules(ctx, oldID); err != nil {
		t.Fatal(err)
	} else if len(rows) != 0 {
		t.Fatalf("the follow-up reconcile recreated old-id rows: %+v", rows)
	}
}
