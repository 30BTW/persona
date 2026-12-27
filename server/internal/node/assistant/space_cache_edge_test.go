package assistant

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"
)

func TestBackupSpaceMDReturnsLstatErrorWithoutSpinning(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires non-root Unix permissions to trigger EACCES on directory lookup")
	}
	dir := t.TempDir()
	hist := filepath.Join(dir, ".space", "history")
	if err := os.MkdirAll(hist, 0o700); err != nil {
		t.Fatal(err)
	}
	// Remove execute bit on .space/history so os.Lstat(hist) still succeeds as a dir,
	// while os.Lstat(filepath.Join(hist, "SPACE-...")) fails with EACCES.
	if err := os.Chmod(hist, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(hist, 0o700) })

	fixed := func() time.Time { return time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC) }
	if err := backupSpaceMD(dir, "old content\n", fixed); err == nil {
		t.Fatal("backupSpaceMD(unsearchable history dir) = nil error, want permission error")
	}
}

func TestSpaceSystemDenyRulesDeterministicOrder(t *testing.T) {
	real := t.TempDir()
	if err := os.MkdirAll(filepath.Join(real, ".space"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "SPACE.md"), []byte("# Space\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "space-link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("symlink unavailable")
	}

	first := SpaceSystemDenyRules(link)
	if len(first) < 6 {
		t.Fatalf("expected rules for both logical and physical roots, got %q", first)
	}
	for i := range 32 {
		if got := SpaceSystemDenyRules(link); !slices.Equal(got, first) {
			t.Fatalf("SpaceSystemDenyRules order varied on call %d:\nfirst: %q\ngot:   %q", i+1, first, got)
		}
	}
}

func TestWriteCategoriesFileCleansTempOnRenameFailure(t *testing.T) {
	// Place a directory at target path so os.Rename(tmp, path) fails deterministically.
	target := filepath.Join(t.TempDir(), "cats-dir")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteCategoriesFile(target, "health", true); err == nil {
		t.Fatal("WriteCategoriesFile onto directory = nil error, want error")
	}
	if _, err := os.Stat(target + ".new"); !os.IsNotExist(err) {
		t.Fatalf("temp file %s.new leaked after rename failure (stat err=%v)", target, err)
	}
}

func TestWindowCatalogCloneBackwardClockAndZeroValue(t *testing.T) {
	// Zero-value catalog must not panic, and nil load must fail cleanly.
	var zero w122WindowCatalog
	if _, err := zero.Windows("k", time.Now(), time.Minute, nil); err == nil {
		t.Fatal("Windows(nil load) = nil error, want error")
	}

	calls := 0
	load := func() ([]byte, error) {
		calls++
		return []byte(`{"models":[{"slug":"gpt-5","context_window":200000}]}`), nil
	}
	t0 := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	got1, err := zero.Windows("k", t0, 10*time.Minute, load)
	if err != nil || got1["gpt-5"] != 200000 {
		t.Fatalf("first load = (%v, %v), want gpt-5=200000", got1, err)
	}
	// Caller mutating returned map must not corrupt the cached map.
	got1["gpt-5"] = 1
	got1["injected"] = 999

	got2, err := zero.Windows("k", t0.Add(time.Minute), 10*time.Minute, load)
	if err != nil || calls != 1 {
		t.Fatalf("cached load = (%v, %v), calls=%d, want 1", got2, err, calls)
	}
	if got2["gpt-5"] != 200000 || got2["injected"] != 0 {
		t.Fatalf("cached map mutated by caller: %v", got2)
	}

	// Backward clock step (now < cached at) must expire the cache and reload.
	got3, err := zero.Windows("k", t0.Add(-time.Second), 10*time.Minute, load)
	if err != nil || calls != 2 || got3["gpt-5"] != 200000 {
		t.Fatalf("backward clock reload = (%v, %v), calls=%d, want calls=2", got3, err, calls)
	}
}
