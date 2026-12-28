package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestLoadRejectsSymlinkWithoutChmodOrRename(t *testing.T) {
	now := instant("2026-11-16T10:00:00Z")
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "outside.txt")
	if err := os.WriteFile(outside, []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outside, 0o644); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	link := filepath.Join(dataDir, "water.json")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	if _, err := load(link, now, "UTC"); err == nil {
		t.Fatal("load followed a symlink instead of rejecting it")
	}
	info, err := os.Stat(outside)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("load changed symlink target permissions to %o, want 0644", info.Mode().Perm())
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("symlink was unexpectedly removed or renamed: %v", err)
	}
	if backups, _ := filepath.Glob(link + ".corrupt-*"); len(backups) != 0 {
		t.Fatalf("symlink created unexpected corrupt backups: %v", backups)
	}
}

func TestSaveRejectsSymlinkTarget(t *testing.T) {
	now := instant("2026-11-16T10:00:00Z")
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte("keep-me"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "water.json")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	err := save(link, state{Zone: "UTC", Records: []record{{ID: "d1", At: now, ML: 250}}})
	if err == nil {
		t.Fatal("save accepted symlink path")
	}
	got, err := os.ReadFile(outside)
	if err != nil || string(got) != "keep-me" {
		t.Fatalf("outside target modified: %q %v", got, err)
	}
}

func TestLoadQuarantinesOversizedRegularFile(t *testing.T) {
	now := instant("2026-11-16T10:00:00Z")
	path := filepath.Join(t.TempDir(), "water.json")
	// Build a valid JSON state file whose size exceeds 4 MiB via padded whitespace.
	raw := append([]byte(`{"zone":"UTC","records":[]}`), bytes.Repeat([]byte(" "), (4<<20)+64)...)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := load(path, now, "Asia/Shanghai")
	if err != nil {
		t.Fatalf("load oversized regular file returned error: %v", err)
	}
	if s.Zone != "" || s.HubZone != "Asia/Shanghai" {
		t.Fatalf("oversized regular file was parsed instead of quarantined: %+v", s)
	}
	backups, _ := filepath.Glob(path + ".corrupt-*")
	if len(backups) != 1 {
		t.Fatalf("expected 1 corrupt backup for oversized file, got %v", backups)
	}
}

func TestLoadQuarantinesDuplicateRecordIDs(t *testing.T) {
	now := instant("2026-11-16T10:00:00Z")
	path := filepath.Join(t.TempDir(), "water.json")
	dup := state{
		Zone: "UTC",
		Records: []record{
			{ID: "d1", At: now, ML: 200},
			{ID: "d1", At: now.Add(time.Minute), ML: 300},
		},
	}
	raw, _ := json.Marshal(dup)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := load(path, now, "UTC")
	if err != nil {
		t.Fatalf("load duplicate IDs returned error: %v", err)
	}
	if len(s.Records) != 0 {
		t.Fatalf("duplicate record IDs were accepted instead of quarantined: %+v", s.Records)
	}
	backups, _ := filepath.Glob(path + ".corrupt-*")
	if len(backups) != 1 {
		t.Fatalf("expected 1 corrupt backup for duplicate IDs, got %v", backups)
	}
}

func TestStoreRoundTripAndBoundsRapid(t *testing.T) {
	now := instant("2026-11-16T10:00:00Z")
	rapid.Check(t, func(rt *rapid.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "water.json")
		n := rapid.IntRange(0, 15).Draw(rt, "records")
		injectDup := rapid.Bool().Draw(rt, "injectDup")

		var recs []record
		var maxSeq uint64
		for i := range n {
			seq := uint64(i + 1)
			id := fmt.Sprintf("d%d", seq)
			if injectDup && i > 0 && i == n-1 {
				id = "d1"
			} else if seq > maxSeq {
				maxSeq = seq
			}
			ml := rapid.IntRange(1, 3000).Draw(rt, fmt.Sprintf("ml-%d", i))
			ageDays := rapid.IntRange(0, 100).Draw(rt, fmt.Sprintf("age-%d", i))
			recs = append(recs, record{ID: id, At: now.AddDate(0, 0, -ageDays), ML: ml})
		}

		in := state{Zone: "UTC", Records: recs, Sequence: 0}
		if err := save(path, in); err != nil {
			rt.Fatalf("save failed: %v", err)
		}
		got, err := load(path, now, "Asia/Shanghai")
		if err != nil {
			rt.Fatalf("load failed: %v", err)
		}
		if injectDup && n >= 2 {
			if len(got.Records) != 0 || got.HubZone != "Asia/Shanghai" {
				rt.Fatalf("duplicate ID state not quarantined: %+v", got)
			}
			return
		}
		if len(got.Records) != n {
			rt.Fatalf("record count=%d, want %d", len(got.Records), n)
		}
		if got.Sequence < maxSeq {
			rt.Fatalf("Sequence=%d < maxSeq=%d", got.Sequence, maxSeq)
		}
		seen := map[string]bool{}
		for _, r := range got.Records {
			if seen[r.ID] {
				rt.Fatalf("duplicate ID %q survived load", r.ID)
			}
			seen[r.ID] = true
		}
	})
}
