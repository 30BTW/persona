package main

import (
	"context"
	"testing"
	"time"
)

// TestStatusSnapshotIsAtomicAgainstInit forces the snapshot and the init
// replacement to interleave. The status read must take its client, timestamp
// and error values under one read lock, so init cannot install a new client
// between those reads.
func TestStatusSnapshotIsAtomicAgainstInit(t *testing.T) {
	a := newApp()
	entered := make(chan struct{})
	release := make(chan struct{})
	a.statusHook = func() {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
	}

	statusDone := make(chan map[string]any, 1)
	go func() { statusDone <- a.status() }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("status hook never entered")
	}

	initDone := make(chan error, 1)
	go func() {
		_, err := a.init(context.Background(), auditInitParams(t.TempDir(), testToken), nil)
		initDone <- err
	}()

	select {
	case err := <-initDone:
		t.Fatalf("init replaced credentials while status was reading a split snapshot: %v", err)
	case <-time.After(200 * time.Millisecond):
	}

	close(release)
	select {
	case err := <-initDone:
		if err != nil {
			t.Fatalf("init after status release: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("init did not finish after status released")
	}
	select {
	case out := <-statusDone:
		if out["state"] == nil {
			t.Fatalf("empty status: %#v", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("status did not finish after release")
	}
}
