package handover_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
)

func TestReservedAfterGenerationRenameFailure(t *testing.T) {
	dir := t.TempDir()
	st := handover.NewStore(dir)
	blocked := filepath.Join(dir, "gen-1.json")
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	snap := snapshotAt(1)
	if _, err := st.Write(snap); !errors.Is(err, handover.ErrPublish) {
		t.Fatal(err)
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	got, err := st.Reserved(0)
	if err != nil || got.Digest != handover.Seal(snap).Digest {
		t.Fatalf("recovery: %v, %v", got, err)
	}
}

func TestReservedBetweenCommitAndInstall(t *testing.T) {
	r := newRig(t)
	snap := snapshotOf(t, r, 1)
	snap.Entries[1].AdapterBlob = []byte("pending-approval")
	if _, err := r.store.Write(snap); err != nil {
		t.Fatal(err)
	}
	_, streams, err := r.c.TakeBack(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range streams {
		_ = a.Stream.Close()
	}
	got, err := r.store.Reserved(1)
	if err != nil || got.Generation != 2 || string(got.Entries[1].AdapterBlob) != "pending-approval" {
		t.Fatalf("after crash: %+v %v", got, err)
	}
	if _, _, err := r.c.TakeBack(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	r.store.Installed()
	if _, err := r.store.Reserved(2); !errors.Is(err, handover.ErrNoSnapshot) {
		t.Fatalf("installed generation replayed: %v", err)
	}
}

func TestReservedRetryKeepsFreshSession(t *testing.T) {
	r := newRig(t)
	snap, err := r.store.Write(snapshotOf(t, r, 1))
	if err != nil {
		t.Fatal(err)
	}
	r.stdio.add("new", "claude", false)
	marker := filepath.Join(r.dir, "committed")
	if err := os.Mkdir(marker, 0700); err != nil {
		t.Fatal(err)
	}
	recovery := handover.NewRunnerRecovery(nil, r.stdio, true)
	report, attached, _, err := recovery.Adopt(t.Context(), r.store, snap, false, false, "next", []sessionhost.Host{r.stdio, r.pty}, r.spawner, r.locker)
	if err != nil || len(attached) != 4 || report.Committed() || !errors.Is(recovery.StorageErr(), handover.ErrCommit) {
		t.Fatalf("adopt: %+v %v %v", report, err, recovery.StorageErr())
	}
	for _, a := range attached {
		if a.Entry.Conv == "new" {
			t.Fatal("took an unrelated reader")
		}
	}
	repair := handover.NewRepair(r.store, snap)
	if repair.Finish(true) {
		t.Fatal("committed while blocked")
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if !repair.Finish(true) || committed(t, r.store) != 1 {
		t.Fatal("repair required another connection")
	}
	health, err := r.stdio.Probe(t.Context(), sessionhost.Ref{Conv: "new", Impl: sessionhost.ImplNodeRunner})
	if err != nil || !health.Alive {
		t.Fatal("new reader lost", err)
	}
}

func TestReservedMergesOnlyLiveRecords(t *testing.T) {
	st := handover.NewStore(t.TempDir())
	snap := snapshotAt(1)
	old := snap.Entries[0]
	old.OutSeq--
	replacement := snap.Entries[1]
	replacement.ChildPID++
	fresh := old
	fresh.Conv = "new"
	merged, err := st.MergeRecords(snap, []sessionhost.Hosted{old, replacement, fresh}, nil)
	if err != nil || len(merged.Entries) != 4 || merged.Entries[0].OutSeq != old.OutSeq+1 || merged.Entries[1].ChildPID != replacement.ChildPID || merged.Entries[3].Conv != fresh.Conv {
		t.Fatalf("merged %+v %v", merged, err)
	}
}

// unsaved writes a copy of s under the fallback's name, or an unreadable one.
func unsaved(t *testing.T, dir, name string, s *sessionhost.Snapshot) string {
	t.Helper()
	var data []byte
	if s != nil {
		var err error
		if data, err = json.Marshal(handover.Seal(*s)); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "unsaved-"+name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReservedPrefersTheReadableGeneration(t *testing.T) {
	for name, tc := range map[string]struct {
		age    time.Duration // of the fallback, relative to the generation file
		damage bool
		want   int
	}{
		"stale":   {age: -time.Second, want: 3},
		"same":    {want: 3},
		"damaged": {age: -time.Second, damage: true, want: 1},
		"newer":   {age: time.Second, want: 4}, // sealed later, but could not replace the file
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			st := handover.NewStore(dir)
			primary, err := st.Write(snapshotAt(1))
			if err != nil {
				t.Fatal(err)
			}
			copied := primary
			other := primary.Entries[0] // gone by the time an older copy is read, admitted since for a newer one
			other.Conv = "other"
			copied.CreatedAt, copied.Entries, copied.Companions = primary.CreatedAt.Add(tc.age), []sessionhost.Hosted{other}, nil
			file := unsaved(t, dir, "1", &copied)
			if tc.damage {
				if err := os.WriteFile(filepath.Join(dir, "gen-1.json"), []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := st.Reserved(0)
			if err != nil || got.Generation != 1 || len(got.Entries) != tc.want || st.Unclear() != tc.damage {
				t.Fatalf("reserved %d entries, unclear=%t, err=%v; want %d", len(got.Entries), st.Unclear(), err, tc.want)
			}
			if _, err := st.Write(got); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the superseded copy stays: %v", err)
			}
		})
	}
}

func TestLostListIsNotAnEmptyOne(t *testing.T) {
	dir := t.TempDir()
	st := handover.NewStore(dir)
	file := unsaved(t, dir, "torn", nil)
	if _, err := st.Reserved(0); !errors.Is(err, handover.ErrNoSnapshot) || !st.Unclear() {
		t.Fatalf("a list that was never completed left no trace: %v", err)
	}
	// Neither a later list nor a start that still sees an unnamed session settles it.
	if _, err := st.Write(snapshotAt(1)); err != nil {
		t.Fatal(err)
	}
	running := []sessionhost.Hosted{{Conv: "left", Phase: sessionhost.PhaseRunning}}
	logged := 0
	logf := func(string, ...any) { logged++ }
	st.KeepUnlisted(running, nil, nil, logf)
	if !st.Unclear() || logged != 1 {
		t.Fatalf("unclear=%t logged=%d", st.Unclear(), logged)
	}
	st.KeepUnlisted(nil, errors.New("unreadable"), nil, logf)
	if !st.Unclear() {
		t.Fatal("settled without a list of runners")
	}
	st.KeepUnlisted(running, nil, map[string]bool{"left": true}, logf)
	if _, err := os.Stat(file); st.Unclear() || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("not settled once every session is named: %v", err)
	}
}

func TestReservedUnreadableInstallation(t *testing.T) {
	dir := t.TempDir()
	st := handover.NewStore(dir)
	if _, err := st.Write(snapshotAt(1)); err != nil {
		t.Fatal(err)
	}
	if err := st.Commit(1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Reserved(1); !errors.Is(err, handover.ErrNoSnapshot) || st.Unclear() {
		t.Fatalf("a finished generation is not settled: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "installing"), []byte("?"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := st.Reserved(1); err == nil || errors.Is(err, handover.ErrNoSnapshot) || s.Generation != 0 || !st.Unclear() {
		t.Fatalf("an unreadable marker reads as no installation: %v", err)
	}
}

func TestRepairKeepsMarkerUntilRecorded(t *testing.T) {
	r := newRig(t)
	snap, err := r.store.Write(snapshotOf(t, r, 1))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.c.TakeBack(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	repair := handover.NewRepair(r.store, snap)
	if repair.Finish(false) {
		t.Fatal("finished without records")
	}
	if got, err := r.store.Reserved(1); err != nil || got.Generation != 2 {
		t.Fatalf("a crash before the first record loses the sessions: %v %v", got.Generation, err)
	}
	if !repair.Finish(true) {
		t.Fatal("not finished once recorded")
	}
	if _, err := os.Stat(filepath.Join(r.dir, "installing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker: %v", err)
	}
}
