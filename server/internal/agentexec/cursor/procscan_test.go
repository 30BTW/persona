package cursor

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestCursorProcVisibilityRequired(t *testing.T) {
	const base = "15 1 0:5 / /proc rw,nosuid - proc proc rw"
	for _, tc := range []struct {
		info     string
		complete bool
	}{
		{base, true}, {base + ",hidepid=0", true}, {base + ",hidepid=off", true},
		{base + ",hidepid=2", false}, {base + ",hidepid=invisible", false},
		{"15 1 0:5 / /proc rw,hidepid=1 - proc proc rw", false},
		{"", false}, {"15 1 0:5 / /proc rw", false},
	} {
		if procListsAll([]byte(tc.info)) != tc.complete {
			t.Errorf("unexpected coverage for %q", tc.info)
		}
	}
}

func TestCursorProcScanRequiresEveryDescriptor(t *testing.T) {
	root := t.TempDir()
	targets := []string{filepath.Join(root, "session.db")}
	probe := func(want bool) {
		t.Helper()
		found, complete := inspectOpenPaths(t.Context(), root, targets, 0)
		if complete != want || len(found) != 0 {
			t.Fatalf("found %v, complete=%v, want %v", found, complete, want)
		}
	}
	probe(false)
	if err := os.Mkdir(filepath.Join(root, strconv.Itoa(os.Getpid())), 0700); err != nil {
		t.Fatal(err)
	}
	probe(true)
	pid := filepath.Join(root, strconv.Itoa(os.Getpid()+1))
	if err := os.Mkdir(pid, 0700); err != nil {
		t.Fatal(err)
	}
	probe(false)
	fd := filepath.Join(pid, "fd")
	if err := os.Mkdir(fd, 0700); err != nil {
		t.Fatal(err)
	}
	probe(true)
	if err := os.WriteFile(filepath.Join(fd, "1"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	probe(false)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, ok := inspectOpenPaths(ctx, root, targets, 0); ok {
		t.Fatal("cancelled probe returned complete")
	}
	if err := os.Symlink(targets[0]+"-wal", filepath.Join(fd, "2")); err != nil {
		t.Skipf("symlink not available: %v", err)
	}
	found, ok := inspectOpenPaths(t.Context(), root, targets, 0)
	if ok || found[targets[0]] != os.Getpid()+1 {
		t.Fatalf("partial positive match lost: %v %v", found, ok)
	}
}

func TestCursorWriterScanResolvesLinkedStores(t *testing.T) {
	root := t.TempDir()
	proc := filepath.Join(root, "proc")
	for _, id := range []int{os.Getpid(), os.Getpid() + 1} {
		if err := os.MkdirAll(filepath.Join(proc, strconv.Itoa(id), "fd"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	fd := filepath.Join(proc, strconv.Itoa(os.Getpid()+1), "fd", "8")
	db := filepath.Join(root, "store.db")
	resolved := filepath.Join(root, "real.db")
	if err := os.WriteFile(resolved, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(resolved, db); err != nil {
		t.Skipf("symlink not available: %v", err)
	}
	mapped, err := filepath.EvalSymlinks(resolved)
	if err != nil {
		t.Fatal(err)
	}
	quiet := func() bool {
		return procStoresQuiet(t.Context(), proc, []string{db})
	}
	if !quiet() {
		t.Fatal("quiet linked store rejected")
	}
	if err := os.Symlink(mapped, fd); err != nil {
		t.Fatal(err)
	}
	if quiet() {
		t.Error("open canonical database was missed")
	}
	if err := os.Remove(fd); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(resolved+"-wal", db+"-wal"); err != nil {
		t.Fatal(err)
	}
	if quiet() {
		t.Error("dangling sidecar link was ignored")
	}
	if err := os.WriteFile(resolved+"-wal", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mapped+"-wal", fd); err != nil {
		t.Fatal(err)
	}
	if quiet() {
		t.Error("open linked WAL was missed")
	}
}

func TestCursorWriterScanRegularSidecarsBesideLinkAndTarget(t *testing.T) {
	root := t.TempDir()
	proc := filepath.Join(root, "proc")
	for _, pid := range []int{os.Getpid(), os.Getpid() + 1} {
		if err := os.MkdirAll(filepath.Join(proc, strconv.Itoa(pid), "fd"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	realDB := filepath.Join(root, "data")
	alias := filepath.Join(root, "store.db")
	if err := os.WriteFile(realDB, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDB, alias); err != nil {
		t.Skipf("symlink not available: %v", err)
	}
	for _, base := range []string{realDB, alias} {
		for _, suffix := range []string{"-wal", "-shm"} {
			if err := os.WriteFile(base+suffix, nil, 0600); err != nil {
				t.Fatal(err)
			}
			physical, err := filepath.EvalSymlinks(base + suffix)
			if err != nil {
				t.Fatal(err)
			}
			fd := filepath.Join(proc, strconv.Itoa(os.Getpid()+1), "fd", "12")
			if err := os.Symlink(physical, fd); err != nil {
				t.Fatal(err)
			}
			if procStoresQuiet(t.Context(), proc, []string{alias}) {
				t.Errorf("missed %s beside %s", suffix, base)
			}
			if err := os.Remove(fd); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !procStoresQuiet(t.Context(), proc, []string{alias}) {
		t.Fatal("closed sidecars held admission")
	}
}
