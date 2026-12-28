package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLedgerRejectsSymlinksNonRegularPathsAndOversizedState(t *testing.T) {
	t.Run("symlink ledger", func(t *testing.T) {
		b := newLedgerBank(t)
		outside := filepath.Join(t.TempDir(), "outside.json")
		writeLedger(t, outside, []byte(`{"created":true,"documents":{},"models":{},"receipts":{}}`))
		if err := os.Symlink(outside, b.file); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := b.loadState(); err == nil {
			t.Fatal("symlinked ledger accepted")
		} else {
			assertErrorCode(t, err, "failed")
		}
		if err := b.acquire(context.Background()); err == nil {
			t.Fatal("symlinked ledger acquired")
		} else {
			assertErrorCode(t, err, "failed")
		}
		if b.lock != nil {
			t.Fatal("symlinked ledger leaked lock")
		}
	})

	t.Run("symlink lock file", func(t *testing.T) {
		b := newLedgerBank(t)
		writeLedger(t, b.file, []byte(`{"created":false,"documents":{},"models":{},"receipts":{}}`))
		target := filepath.Join(t.TempDir(), "lock-target")
		writeLedger(t, target, nil)
		if err := os.Symlink(target, b.file+".lock"); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if err := b.acquire(context.Background()); err == nil {
			t.Fatal("symlinked lock file acquired")
		} else {
			assertErrorCode(t, err, "failed")
		}
		if b.lock != nil {
			t.Fatal("symlinked lock file leaked lock")
		}
	})

	t.Run("symlink bank directory", func(t *testing.T) {
		root := t.TempDir()
		outside := t.TempDir()
		writeLedger(t, filepath.Join(outside, "persona-test-bank.json"), []byte(`{"created":true,"documents":{},"models":{},"receipts":{}}`))
		if err := os.MkdirAll(filepath.Join(root, "banks"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(root, "banks", "endpoint")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		b := &bank{id: "persona-test-bank", file: filepath.Join(root, "banks", "endpoint", "persona-test-bank.json")}
		if _, err := b.loadState(); err == nil {
			t.Fatal("symlinked bank directory accepted")
		} else {
			assertErrorCode(t, err, "failed")
		}
		if err := b.acquire(context.Background()); err == nil {
			t.Fatal("symlinked bank directory acquired")
		} else {
			assertErrorCode(t, err, "failed")
		}
		if b.lock != nil {
			t.Fatal("symlinked bank directory leaked lock")
		}
	})

	t.Run("oversized ledger", func(t *testing.T) {
		b := newLedgerBank(t)
		writeLedger(t, b.file, []byte(`{"created":true,"documents":{},"models":{},"receipts":{}}`))
		f, err := os.OpenFile(b.file, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		chunk := []byte(strings.Repeat(" ", 1<<20))
		for written := int64(0); written < maxLedgerBytes; written += int64(len(chunk)) {
			if _, err := f.Write(chunk); err != nil {
				_ = f.Close()
				t.Fatal(err)
			}
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := b.loadState(); err == nil {
			t.Fatal("oversized ledger accepted")
		} else {
			assertErrorCode(t, err, "failed")
		}
		if err := b.acquire(context.Background()); err == nil {
			t.Fatal("oversized ledger acquired")
		} else {
			assertErrorCode(t, err, "failed")
		}
		if b.lock != nil {
			t.Fatal("oversized ledger leaked lock")
		}
	})

	t.Run("read limit boundary", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "ledger.json")
		writeLedger(t, path, []byte(`{}`+strings.Repeat(" ", 62)))
		if raw, err := readLedgerFile(path, 64); err != nil || len(raw) != 64 {
			t.Fatalf("read at limit: %q %v", raw, err)
		}
		if _, err := readLedgerFile(path, 63); err == nil {
			t.Fatal("read above limit accepted")
		}
	})

	t.Run("directory at ledger path", func(t *testing.T) {
		b := newLedgerBank(t)
		if err := os.Remove(b.file); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err := os.Mkdir(b.file, 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := b.loadState(); err == nil {
			t.Fatal("directory ledger accepted")
		} else {
			assertErrorCode(t, err, "failed")
		}
		if err := b.acquire(context.Background()); err == nil {
			t.Fatal("directory ledger acquired")
		} else {
			assertErrorCode(t, err, "failed")
		}
		if b.lock != nil {
			t.Fatal("directory ledger leaked lock")
		}
	})
}

func TestRetirePrivateSummariesCanonicalizesLegacySharedVisibility(t *testing.T) {
	shared := func(project, visibility string, revision uint64, committed bool) documentRecord {
		d := documentRecord{
			Project: project, Source: sourceRef{ID: "project:" + project, Revision: revision},
			Scope: scope{"project", project}, Visibility: visibility,
		}
		if !committed {
			d.Uncommitted = true
		}
		return d
	}
	private := func(visibility string, revision uint64) documentRecord {
		return documentRecord{Source: sourceRef{ID: "project:atlas", Revision: revision}, Scope: scope{"global", "main"}, Visibility: visibility}
	}
	cases := []struct {
		name    string
		shared  documentRecord
		private documentRecord
		want    bool
	}{
		{"legacy shared retires legacy private", shared("atlas", "shared_with_workers", 2, true), private("assistant_only", 1), true},
		{"legacy shared retires canonical private", shared("atlas", "shared_with_workers", 2, true), private("private", 1), true},
		{"canonical shared retires legacy private", shared("atlas", "shared", 2, true), private("owner_only", 1), true},
		{"uncommitted shared keeps private", shared("atlas", "shared_with_workers", 2, false), private("assistant_only", 1), false},
		{"older shared keeps newer private", shared("atlas", "shared_with_workers", 1, true), private("assistant_only", 2), false},
		{"other project keeps private", shared("beta", "shared_with_workers", 2, true), private("assistant_only", 1), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := bankState{Documents: map[string]documentRecord{
				"shared":  tc.shared,
				"private": tc.private,
			}}
			state.retirePrivateSummaries()
			if got := state.Documents["private"].Superseded; got != tc.want {
				t.Fatalf("private superseded = %v, want %v", got, tc.want)
			}
			if state.Documents["shared"].Superseded {
				t.Fatal("shared summary was retired")
			}
		})
	}

	b := newLedgerBank(t)
	b.state.Documents = map[string]documentRecord{
		"shared":  shared("atlas", "shared_with_workers", 2, true),
		"private": private("assistant_only", 1),
	}
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	reloaded, err := b.loadState()
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.Documents["private"].Superseded {
		t.Fatal("save did not persist legacy private summary retirement")
	}
}
