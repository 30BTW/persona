//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func makeFIFO(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestStateFileFIFOIsRefusedWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir)
	s.homeDir = ""
	makeFIFO(t, s.path())
	done := make(chan error, 1)
	go func() {
		done <- s.read(func(st *State) {})
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("FIFO state path was accepted")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("reading a FIFO state path blocked")
	}
}

func TestColdIndexFIFOIsRefusedWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir)
	s.homeDir = ""
	path, err := s.coldPath("local")
	if err != nil {
		t.Fatal(err)
	}
	makeFIFO(t, path)
	done := make(chan *ColdCatalog, 1)
	go func() { done <- s.loadCold("local") }()
	select {
	case cat := <-done:
		if cat != nil {
			t.Fatalf("FIFO cold index was accepted: %+v", cat)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("reading a FIFO cold index blocked")
	}
}

func TestDiscoveryConfigFIFOIsSkippedWithoutBlocking(t *testing.T) {
	home := t.TempDir()
	makeFIFO(t, filepath.Join(home, ".persona", "config.json"))
	done := make(chan *State, 1)
	go func() {
		st := &State{}
		st.DiscoverMachines(home, t0)
		done <- st
	}()
	select {
	case st := <-done:
		for _, m := range st.Machines {
			if !m.IsLocal {
				t.Fatalf("FIFO discovery config produced machine %+v", m)
			}
		}
	case <-time.After(2 * time.Second):
		t.Fatal("reading a FIFO discovery config blocked")
	}
}

func TestStoreLockFileFIFOIsRefusedWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir)
	s.homeDir = ""
	makeFIFO(t, filepath.Join(dir, ".disklessly.lock"))
	done := make(chan error, 1)
	go func() {
		done <- s.update(func(st *State, now time.Time) error { return nil })
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("FIFO lock file was accepted")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("opening a FIFO lock file blocked")
	}
}
