package historyadapt

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestProbeSystemPressureParsersAndDegradation(t *testing.T) {
	dir := t.TempDir()
	ioPath := filepath.Join(dir, "io")
	cpuPath := filepath.Join(dir, "cpu")
	loadPath := filepath.Join(dir, "loadavg")

	if err := os.WriteFile(ioPath, []byte("some avg10=18.50 avg60=9.00 avg300=3.00 total=100\nfull avg10=6.25 avg60=2.00 avg300=1.00 total=50\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cpuPath, []byte("some avg10=24.00 avg60=12.00 avg300=4.00 total=200\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(loadPath, []byte("6.00 4.50 3.00 2/300 9999\n"), 0600); err != nil {
		t.Fatal(err)
	}

	snap := probeSystemPressureFiles(ioPath, cpuPath, loadPath, 4)
	if snap.IOSomeAvg10 != 18.5 || snap.IOFullAvg10 != 6.25 || snap.CPUSomeAvg10 != 24.0 || snap.LoadPerCPU != 1.5 {
		t.Fatalf("parsed snapshot = %+v", snap)
	}

	// Missing or malformed files degrade safely to zero (L0).
	missing := probeSystemPressureFiles(filepath.Join(dir, "missing-io"), filepath.Join(dir, "missing-cpu"), filepath.Join(dir, "missing-load"), 4)
	if missing != (pressureSnapshot{}) {
		t.Fatalf("missing procfs did not degrade to zero: %+v", missing)
	}
	if err := os.WriteFile(loadPath, []byte("not-a-number\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, ok := parseLoadAvg1([]byte("not-a-number\n")); ok || got != 0 {
		t.Fatalf("malformed loadavg = (%v, %v)", got, ok)
	}
}

func TestLogKeyConcurrentCreationIsAtomicAndRecoversShortKey(t *testing.T) {
	data := t.TempDir()
	const workers = 16
	start := make(chan struct{})
	keys := make([][]byte, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			keys[idx], errs[idx] = logKey(data)
		}(i)
	}
	close(start)
	wg.Wait()

	disk, err := os.ReadFile(filepath.Join(historyDir(data), "log.key"))
	if err != nil || len(disk) != 32 {
		t.Fatalf("log.key on disk: len=%d err=%v", len(disk), err)
	}
	for i := range workers {
		if errs[i] != nil {
			t.Fatalf("worker %d error: %v", i, errs[i])
		}
		if !slices.Equal(keys[i], disk) {
			t.Fatalf("worker %d key diverged from disk", i)
		}
	}
	entries, err := os.ReadDir(historyDir(data))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".log.key.") {
			t.Fatalf("leftover temp key file %q", e.Name())
		}
	}

	// A corrupted short log.key is atomically replaced with a fresh 32-byte key.
	if err := os.WriteFile(filepath.Join(historyDir(data), "log.key"), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	recovered, err := logKey(data)
	if err != nil || len(recovered) != 32 {
		t.Fatalf("recovered key len=%d err=%v", len(recovered), err)
	}
	disk2, err := os.ReadFile(filepath.Join(historyDir(data), "log.key"))
	if err != nil || !slices.Equal(recovered, disk2) {
		t.Fatalf("recovered key does not match disk: err=%v", err)
	}
}

func TestPruneMediaStagingByAge(t *testing.T) {
	data := t.TempDir()
	root := filepath.Join(historyDir(data), "media-staging")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(root, "old.img")
	freshPath := filepath.Join(root, "fresh.img")
	if err := os.WriteFile(oldPath, make([]byte, 10), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(freshPath, make([]byte, 10), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-24*time.Hour - time.Hour)
	if err := os.Chtimes(oldPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	// A crashed atomic write's temp file is removed by the prune too.
	tmpPath := filepath.Join(root, ".staging-leftover.tmp")
	if err := os.WriteFile(tmpPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := pruneMediaStaging(data, time.Now(), 2<<30); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatal("staging entry past TTL was kept")
	}
	if _, err := os.Stat(tmpPath); !os.IsNotExist(err) {
		t.Fatal("leftover staging temp file was kept")
	}
	if _, err := os.Stat(freshPath); err != nil {
		t.Fatalf("fresh staging entry removed: %v", err)
	}
}

func TestPruneMediaStagingByByteCapEvictsOldest(t *testing.T) {
	data := t.TempDir()
	root := filepath.Join(historyDir(data), "media-staging")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	bigOld := filepath.Join(root, "big-old.img")
	bigNew := filepath.Join(root, "big-new.img")
	if err := os.WriteFile(bigOld, make([]byte, 20), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bigNew, make([]byte, 20), 0o600); err != nil {
		t.Fatal(err)
	}
	older := time.Now().Add(-time.Hour)
	if err := os.Chtimes(bigOld, older, older); err != nil {
		t.Fatal(err)
	}
	if err := pruneMediaStaging(data, time.Now(), 25); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bigOld); !os.IsNotExist(err) {
		t.Fatal("oldest staging entry should be evicted under the byte cap")
	}
	if _, err := os.Stat(bigNew); err != nil {
		t.Fatalf("newer staging entry should survive the cap: %v", err)
	}
}

// TestHistoryImageCutShortReusesSavedImageAcrossDriverRestart is the #26616 regression with a new driver object
// (as a process restart / NewDriver would create) between the aborted first run and the resume: the image bytes
func TestHistoryLock(t *testing.T) {
	data := t.TempDir()
	now := time.Now()
	l1, err := lockHistory(data, "one", now)
	if err != nil || l1.previous != nil {
		t.Fatal(err)
	}
	if _, err := lockHistory(data, "two", now); !errors.Is(err, errHistoryLocked) {
		t.Fatalf("second lock: %v", err)
	}
	if lease, ok := readLease(data); !ok || lease.Instance != "one" || lease.PID != os.Getpid() {
		t.Fatalf("lease %+v", lease)
	}
	l1.release()
	if _, ok := readLease(data); ok {
		t.Fatal("the lease outlived the lock")
	}
	path := filepath.Join(historyDir(data), "run.lock")
	write := func(beat time.Time) {
		raw := fmt.Sprintf(`{"pid":1,"instance":"gone","started_at":%q,"heartbeat":%q}`, beat.Format(time.RFC3339), beat.Format(time.RFC3339))
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(now.Add(-time.Minute))
	if _, err := lockHistory(data, "two", now); !errors.Is(err, errHistoryLeased) {
		t.Fatalf("over a fresh lease: %v", err)
	}
	write(now.Add(-11 * time.Minute))
	l2, err := lockHistory(data, "two", now)
	if err != nil || l2.previous == nil || l2.previous.Instance != "gone" {
		t.Fatalf("takeover: %v %+v", err, l2.previous)
	}
	l2.release()

	p, h := directHistory(t, 10, "a")
	h.hook = nil
	path = filepath.Join(historyDir(p.dir), "run.lock")
	if err := os.MkdirAll(historyDir(p.dir), 0700); err != nil {
		t.Fatal(err)
	}
	write(now.Add(-20 * time.Minute))
	_, do := New(h)
	prog := runProgram(t)
	if err := do(t.Context(), prog, nil); err != nil {
		t.Fatal(err)
	}
	p.kept(t, "a", pairSpan(0, 9))
	logs := ""
	filepath.WalkDir(historyDir(p.dir), func(path string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			raw, _ := os.ReadFile(path)
			logs += string(raw)
		}
		return nil
	})
	if !strings.Contains(logs, `"event":"takeover"`) {
		t.Fatal("missing takeover")
	}
	other, err := lockHistory(p.dir, "other", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	defer other.release()
	before := h.pages
	if err := do(t.Context(), prog, nil); err != nil || h.pages != before {
		t.Fatal("read while another process holds the lock", err)
	}
}
