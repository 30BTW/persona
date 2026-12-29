package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These payloads are one byte above the limits the store enforces on its own files: 16 MiB for
// the state file, 32 MiB for one machine's cold index, 64 KiB for the data-dir pointer and 4 MiB
// for each discovery config file.
const (
	oversizedStateBytes     = (16 << 20) + 1
	oversizedColdBytes      = (32 << 20) + 1
	oversizedLocatorBytes   = (64 << 10) + 1
	oversizedDiscoveryBytes = (4 << 20) + 1
)

func tempFilesIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			left = append(left, entry.Name())
		}
	}
	return left
}

func seedStoreWithCold(t *testing.T, s *store) {
	t.Helper()
	if err := s.update(func(st *State, now time.Time) error {
		st.setCold("local", &ColdCatalog{
			MachineID: "local", State: ColdReady, Total: 3, RefreshedAt: now,
			Entries: []ColdEntry{{ID: "kept", Title: "kept conversation", State: "archived", Local: true}},
		})
		st.setCold("gone", &ColdCatalog{
			MachineID: "gone", State: ColdReady, Total: 1, RefreshedAt: now,
			Entries: []ColdEntry{{ID: "gone-entry", Title: "still here", State: "archived", Local: true}},
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStateFileRejectsSymlinkAndDirectoryTargets(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir)
	s.homeDir = ""
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte(`{"machines":[{"id":"outside","host":"outside","name":"outside"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if createSymlink(t, outside, s.path()) {
		var loaded bool
		err := s.read(func(st *State) { loaded = true })
		if err == nil || loaded {
			t.Fatalf("symlinked state file accepted: err=%v loaded=%v", err, loaded)
		}
		if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), outside) {
			t.Fatalf("symlink read error leaked a host path: %v", err)
		}
		if err := os.Remove(s.path()); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.Mkdir(s.path(), 0o700); err != nil {
		t.Fatal(err)
	}
	var loaded bool
	err := s.read(func(st *State) { loaded = true })
	if err == nil || loaded {
		t.Fatalf("directory at state path accepted: err=%v loaded=%v", err, loaded)
	}
	if strings.Contains(err.Error(), dir) {
		t.Fatalf("directory read error leaked a host path: %v", err)
	}
}

func TestStateFileRejectsOversizedReadWithoutChangingFile(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir)
	s.homeDir = ""
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	base := []byte(`{"machines":[{"id":"local","host":"localhost","name":"local","is_local":true,"enabled":true}],"scans":{},"history":[]}`)
	padded := append(append([]byte{}, base...), bytes.Repeat([]byte(" "), oversizedStateBytes-len(base))...)
	if len(padded) != oversizedStateBytes {
		t.Fatalf("fixture size = %d, want %d", len(padded), oversizedStateBytes)
	}
	if err := os.WriteFile(s.path(), padded, 0o600); err != nil {
		t.Fatal(err)
	}
	var loaded bool
	err := s.read(func(st *State) { loaded = true })
	if err == nil || loaded {
		t.Fatalf("oversized state file accepted: err=%v loaded=%v", err, loaded)
	}
	if strings.Contains(err.Error(), dir) {
		t.Fatalf("oversized read error leaked a host path: %v", err)
	}
	after, err := os.ReadFile(s.path())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, padded) {
		t.Fatal("rejected state read changed the file")
	}
}

func TestStateSaveRejectsOversizedStateAndPreservesExistingFiles(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir)
	s.homeDir = ""
	seedStoreWithCold(t, s)
	coldPath, err := s.coldPath("local")
	if err != nil {
		t.Fatal(err)
	}
	beforeState, err := os.ReadFile(s.path())
	if err != nil {
		t.Fatal(err)
	}
	beforeCold, err := os.ReadFile(coldPath)
	if err != nil {
		t.Fatal(err)
	}
	cachedBefore, ok := s.coldCache["local"]
	if !ok {
		t.Fatal("cold cache was not populated by the seed write")
	}

	big := &State{
		Machines: []*Machine{{ID: "local", Host: "localhost", Name: "local", IsLocal: true, Enabled: true}},
		History:  []*CleanRecord{{ID: "big", Summary: strings.Repeat("x", oversizedStateBytes)}},
		Cold: map[string]*ColdCatalog{"local": {
			MachineID: "local", State: ColdReady, Total: 99,
			Entries: []ColdEntry{{ID: "replacement", Title: "should not be written"}},
		}},
	}
	err = s.save(big)
	if err == nil {
		t.Fatal("oversized state was saved")
	}
	if strings.Contains(err.Error(), dir) {
		t.Fatalf("oversized save error leaked a host path: %v", err)
	}
	afterState, err := os.ReadFile(s.path())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterState, beforeState) {
		t.Fatal("rejected state save replaced the existing state file")
	}
	afterCold, err := os.ReadFile(coldPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterCold, beforeCold) {
		t.Fatal("rejected state save wrote its cold index")
	}
	if left := tempFilesIn(t, dir); len(left) != 0 {
		t.Fatalf("rejected state save left temporary files: %v", left)
	}
	if left := tempFilesIn(t, filepath.Dir(coldPath)); len(left) != 0 {
		t.Fatalf("rejected state save left temporary cold files: %v", left)
	}
	cachedAfter, ok := s.coldCache["local"]
	if !ok || !bytes.Equal(cachedAfter.raw, cachedBefore.raw) || cachedAfter.at != cachedBefore.at {
		t.Fatalf("rejected state save polluted the cold cache: before=%+v after=%+v", cachedBefore, cachedAfter)
	}

	var kept *ColdCatalog
	if err := s.read(func(st *State) { kept = st.cold("local") }); err != nil {
		t.Fatalf("existing state unreadable after rejected save: %v", err)
	}
	if kept == nil || kept.Total != 3 || len(kept.Entries) != 1 || kept.Entries[0].ID != "kept" {
		t.Fatalf("existing cold catalog changed after rejected save: %+v", kept)
	}
}

func TestColdSaveRejectsOversizedCatalogAndPreservesCacheAndFiles(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir)
	s.homeDir = ""
	seedStoreWithCold(t, s)
	oldPath, err := s.coldPath("local")
	if err != nil {
		t.Fatal(err)
	}
	secondPath, err := s.coldPath("second")
	if err != nil {
		t.Fatal(err)
	}
	gonePath, err := s.coldPath("gone")
	if err != nil {
		t.Fatal(err)
	}
	beforeState, err := os.ReadFile(s.path())
	if err != nil {
		t.Fatal(err)
	}
	beforeOld, err := os.ReadFile(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeGone, err := os.ReadFile(gonePath)
	if err != nil {
		t.Fatal(err)
	}
	cachedBefore := s.coldCache["local"]
	cachedGoneBefore := s.coldCache["gone"]

	big := &ColdCatalog{
		MachineID: "local", State: ColdReady, Total: 1,
		Entries: []ColdEntry{{ID: "big", FirstPrompt: strings.Repeat("y", oversizedColdBytes)}},
	}
	err = s.update(func(st *State, _ time.Time) error {
		st.setCold("local", big)
		st.setCold("second", &ColdCatalog{MachineID: "second", State: ColdReady, Total: 1})
		st.dropCold("gone")
		return nil
	})
	if err == nil {
		t.Fatal("oversized cold catalog was saved")
	}
	if strings.Contains(err.Error(), dir) {
		t.Fatalf("oversized cold save error leaked a host path: %v", err)
	}
	afterState, err := os.ReadFile(s.path())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterState, beforeState) {
		t.Fatal("rejected cold save replaced the state file")
	}
	afterOld, err := os.ReadFile(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterOld, beforeOld) {
		t.Fatal("rejected cold save replaced the existing cold index")
	}
	afterGone, err := os.ReadFile(gonePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterGone, beforeGone) {
		t.Fatal("rejected cold save dropped another machine's cold index")
	}
	if _, err := os.Stat(secondPath); !os.IsNotExist(err) {
		t.Fatalf("rejected cold save wrote a sibling cold index: %v", err)
	}
	cachedAfter, ok := s.coldCache["local"]
	if !ok || !bytes.Equal(cachedAfter.raw, cachedBefore.raw) || cachedAfter.at != cachedBefore.at {
		t.Fatalf("rejected cold save polluted the cold cache: before=%+v after=%+v", cachedBefore, cachedAfter)
	}
	cachedGoneAfter, ok := s.coldCache["gone"]
	if !ok || !bytes.Equal(cachedGoneAfter.raw, cachedGoneBefore.raw) || cachedGoneAfter.at != cachedGoneBefore.at {
		t.Fatalf("rejected cold save polluted the dropped machine's cache entry: before=%+v after=%+v", cachedGoneBefore, cachedGoneAfter)
	}
	if _, stale := s.coldCache["second"]; stale {
		t.Fatal("rejected cold save cached a sibling catalog")
	}
	if left := tempFilesIn(t, filepath.Dir(oldPath)); len(left) != 0 {
		t.Fatalf("rejected cold save left temporary files: %v", left)
	}

	var kept, gone *ColdCatalog
	if err := s.read(func(st *State) { kept, gone = st.cold("local"), st.cold("gone") }); err != nil {
		t.Fatalf("existing state unreadable after rejected cold save: %v", err)
	}
	if kept == nil || kept.Total != 3 || len(kept.Entries) != 1 || kept.Entries[0].ID != "kept" {
		t.Fatalf("existing cold catalog changed after rejected cold save: %+v", kept)
	}
	if gone == nil || gone.Total != 1 || len(gone.Entries) != 1 || gone.Entries[0].ID != "gone-entry" {
		t.Fatalf("dropped machine's cold catalog changed after rejected save: %+v", gone)
	}
}

func TestColdSavePrevalidatesWriteTargetsBeforeDropping(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir)
	s.homeDir = ""
	seedStoreWithCold(t, s)
	gonePath, err := s.coldPath("gone")
	if err != nil {
		t.Fatal(err)
	}
	localPath, err := s.coldPath("local")
	if err != nil {
		t.Fatal(err)
	}
	secondPath, err := s.coldPath("second")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(secondPath, 0o700); err != nil {
		t.Fatal(err)
	}
	beforeState, err := os.ReadFile(s.path())
	if err != nil {
		t.Fatal(err)
	}
	beforeGone, err := os.ReadFile(gonePath)
	if err != nil {
		t.Fatal(err)
	}
	beforeLocal, err := os.ReadFile(localPath)
	if err != nil {
		t.Fatal(err)
	}
	cachedGone := s.coldCache["gone"]

	err = s.update(func(st *State, _ time.Time) error {
		st.dropCold("gone")
		st.setCold("second", &ColdCatalog{MachineID: "second", State: ColdReady, Total: 1})
		return nil
	})
	if err == nil {
		t.Fatal("cold save over a directory target succeeded")
	}
	if strings.Contains(err.Error(), dir) {
		t.Fatalf("cold save error leaked a host path: %v", err)
	}
	afterState, err := os.ReadFile(s.path())
	if err != nil || !bytes.Equal(afterState, beforeState) {
		t.Fatalf("state file changed after rejected cold save: %v", err)
	}
	afterGone, err := os.ReadFile(gonePath)
	if err != nil || !bytes.Equal(afterGone, beforeGone) {
		t.Fatalf("dropped cold index was removed before the write target was validated: %v", err)
	}
	afterLocal, err := os.ReadFile(localPath)
	if err != nil || !bytes.Equal(afterLocal, beforeLocal) {
		t.Fatalf("local cold index changed after rejected save: %v", err)
	}
	if cached, ok := s.coldCache["gone"]; !ok || !bytes.Equal(cached.raw, cachedGone.raw) || cached.at != cachedGone.at {
		t.Fatalf("cold cache for the dropped machine changed: before=%+v after=%+v", cachedGone, cached)
	}
	if left := tempFilesIn(t, filepath.Dir(gonePath)); len(left) != 0 {
		t.Fatalf("temporary files left behind: %v", left)
	}
}

func TestStoreLockFileRejectsSymlinkTarget(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir)
	s.homeDir = ""
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.lock")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !createSymlink(t, outside, filepath.Join(dir, ".disklessly.lock")) {
		t.Skip("symlinks are unavailable on this platform")
	}
	err := s.update(func(st *State, now time.Time) error { return nil })
	if err == nil {
		t.Fatal("update accepted a symlinked lock file")
	}
	if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), outside) {
		t.Fatalf("lock error leaked a host path: %v", err)
	}
	after, err := os.ReadFile(outside)
	if err != nil || string(after) != "keep" {
		t.Fatalf("symlinked lock target changed: %q %v", after, err)
	}
}

func TestColdIndexRejectsSymlinkDirectoryAndOversizedFiles(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir)
	s.homeDir = ""
	root := filepath.Join(dir, coldDir)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "source.json")
	body := []byte(`{"machine_id":"source","total":2,"entries":[{"id":"e1","title":"t"}]}`)
	if err := os.WriteFile(source, body, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "local.json")
	if createSymlink(t, "source.json", link) {
		if c := s.loadCold("local"); c != nil {
			t.Fatalf("loadCold followed a symlink inside the cold directory: %+v", c)
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
	}

	padded := append(append([]byte{}, body...), bytes.Repeat([]byte(" "), oversizedColdBytes-len(body))...)
	if err := os.WriteFile(link, padded, 0o600); err != nil {
		t.Fatal(err)
	}
	if c := s.loadCold("local"); c != nil {
		t.Fatalf("loadCold accepted an oversized cold index: %+v", c)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}

	if err := os.Mkdir(link, 0o700); err != nil {
		t.Fatal(err)
	}
	if c := s.loadCold("local"); c != nil {
		t.Fatalf("loadCold accepted a directory at the cold path: %+v", c)
	}
}

func TestDataDirRejectsUnsafeOrOversizedLocator(t *testing.T) {
	prev := locatorFile
	dir := t.TempDir()
	loc := filepath.Join(dir, "data-dir")
	locatorFile = func() string { return loc }
	t.Cleanup(func() { locatorFile = prev })

	recorded := filepath.Join(t.TempDir(), "recorded")
	if err := os.MkdirAll(recorded, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte(recorded+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if createSymlink(t, target, loc) {
		if got, err := dataDir(""); err == nil && got == recorded {
			t.Fatalf("dataDir followed a symlinked locator to %q", got)
		}
		if err := os.Remove(loc); err != nil {
			t.Fatal(err)
		}
	}

	padded := append([]byte(recorded+"\n"), bytes.Repeat([]byte(" "), oversizedLocatorBytes)...)
	if err := os.WriteFile(loc, padded, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := dataDir(""); err == nil && got == recorded {
		t.Fatalf("dataDir accepted an oversized locator: %q", got)
	}
}

func TestDiscoveryReadsConfigsBoundedAndFollowsSymlinks(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	realConfig := filepath.Join(t.TempDir(), "ssh_config")
	sshBody := "Host dotfiles-box\n  HostName 192.0.2.44\n  User dev\n"
	if err := os.WriteFile(realConfig, []byte(sshBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if createSymlink(t, realConfig, filepath.Join(home, ".ssh", "config")) {
		st := &State{}
		st.DiscoverMachines(home, t0)
		found := false
		for _, m := range st.Machines {
			if m.ID == "dotfiles-box" {
				found = true
			}
		}
		if !found {
			t.Fatal("a symlinked ~/.ssh/config was not discovered")
		}
	}

	if err := os.MkdirAll(filepath.Join(home, ".persona"), 0o700); err != nil {
		t.Fatal(err)
	}
	base := []byte(`{"machines":[{"id":"oversized-box","host":"oversized-box"}]}`)
	padded := append(append([]byte{}, base...), bytes.Repeat([]byte(" "), oversizedDiscoveryBytes-len(base))...)
	if err := os.WriteFile(filepath.Join(home, ".persona", "config.json"), padded, 0o600); err != nil {
		t.Fatal(err)
	}
	st := &State{}
	st.DiscoverMachines(home, t0)
	for _, m := range st.Machines {
		if m.ID == "oversized-box" {
			t.Fatal("an oversized persona config was read")
		}
	}
}

func TestStoreLoadsLegacyStateAndNullSlices(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir)
	s.homeDir = ""
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := `{"machines":null,"scans":null,"history":null,"deleted_machines":null}`
	if err := os.WriteFile(s.path(), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.read(func(st *State) {
		if len(st.Machines) == 0 || st.Machines[0].ID != "local" {
			t.Fatalf("legacy state lost the local machine: %+v", st.Machines)
		}
		if st.Scans == nil || st.History == nil {
			t.Fatalf("null slices were not initialized: scans=%v history=%v", st.Scans, st.History)
		}
	}); err != nil {
		t.Fatalf("legacy state with null slices unreadable: %v", err)
	}

	root := filepath.Join(dir, coldDir)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	// An old catalog has no state field, and null slices are legal JSON.
	oldCold := `{"machine_id":"local","backend":{"id":"main","type":"rclone","reachable":true},"missing":null,"unchecked":null,"entries":[{"id":"old","title":"old conversation","state":"archived","local":true}],"total":1,"refreshed_at":"2026-11-01T10:00:00Z"}`
	if err := os.WriteFile(filepath.Join(root, "local.json"), []byte(oldCold), 0o600); err != nil {
		t.Fatal(err)
	}
	cat := s.loadCold("local")
	if cat == nil || cat.stateCode() != ColdReady || len(cat.Entries) != 1 || cat.Entries[0].ID != "old" {
		t.Fatalf("legacy cold catalog unreadable: %+v", cat)
	}

	// A current write keeps the same JSON shape so an older version can read it back.
	if err := s.update(func(st *State, now time.Time) error {
		st.setCold("local", cat)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "local.json"))
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("written cold catalog is not JSON: %v", err)
	}
	for _, key := range []string{"machine_id", "entries", "total", "refreshed_at"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("written cold catalog lost legacy key %q: %s", key, raw)
		}
	}
	if stateRaw, err := os.ReadFile(s.path()); err != nil {
		t.Fatal(err)
	} else {
		var stateDoc map[string]any
		if err := json.Unmarshal(stateRaw, &stateDoc); err != nil {
			t.Fatalf("written state is not JSON: %v", err)
		}
		if _, ok := stateDoc["machines"]; !ok {
			t.Fatalf("written state lost machines: %s", stateRaw)
		}
	}
}

func TestStoreErrorsDoNotLeakDataDir(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir)
	s.homeDir = ""
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path(), []byte(`{"machines":`), 0o600); err != nil {
		t.Fatal(err)
	}
	err := s.read(func(st *State) {})
	if err == nil {
		t.Fatal("corrupt state file was accepted")
	}
	if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), stateFile) {
		t.Fatalf("corrupt state error leaked the data path: %v", err)
	}

	// A directory at the state path makes the atomic write fail; the error must stay path-free.
	if err := os.Remove(s.path()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(s.path(), 0o700); err != nil {
		t.Fatal(err)
	}
	err = s.update(func(st *State, now time.Time) error { return nil })
	if err == nil {
		t.Fatal("save over a directory succeeded")
	}
	if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), stateFile) {
		t.Fatalf("save error leaked the data path: %v", err)
	}
}
