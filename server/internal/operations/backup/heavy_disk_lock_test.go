package backup

import (
	"context"
	"path/filepath"
	"testing"
)

// The knowledge base's heavy-disk lock (kb/heavydisk, repeated here as kbHeavyDiskLock) is a process lock shared
// with host tools: only the file at the knowledge-base root is excluded, a user's note with the same name deeper in
// the archive is kept.
func TestIsExcludedKBPathCoversOnlyTheRootHeavyDiskLock(t *testing.T) {
	for rel, want := range map[string]bool{
		kbHeavyDiskLock:                         true,
		"/" + kbHeavyDiskLock:                   true,
		"notes/" + kbHeavyDiskLock:              false,
		kbHeavyDiskLock + ".bak":                false,
		"projects/demo/" + kbHeavyDiskLock:      false,
		"outbound_compose.jsonl":                true,
		"recordings/r1/attachments/audio/a.wav": true,
	} {
		if got := isExcludedKBPath(rel); got != want {
			errorf(t, "isExcludedKBPath(%q) = %v, want %v", rel, got, want)
		}
	}
}

func TestCreateLeavesTheHeavyDiskLockOutOfTheBundle(t *testing.T) {
	fixture := newBackupFixture(t, "persona_manager")
	kb := filepath.Join(fixture.home, "data")
	writeFixtureFile(t, filepath.Join(kb, kbHeavyDiskLock), nil)
	nested := filepath.Join("notes", kbHeavyDiskLock)
	writeFixtureFile(t, filepath.Join(kb, nested), []byte("user note kept\n"))
	writeFixtureFile(t, filepath.Join(kb, "projects", "demo", "summary.md"), []byte("# Demo\n"))

	if _, err := fixture.operator().Create(context.Background(), fixture.options()); err != nil {
		fatal(t, err)
	}
	manifest, _, err := readBundleManifest(fixture.output)
	if err != nil {
		fatal(t, err)
	}
	for _, name := range listArchiveMembers(t, fixture.output) {
		if name == "kb/"+kbHeavyDiskLock {
			errorf(t, "bundle archive contains the heavy-disk lock %s", name)
		}
	}
	if hasMember(manifest, "kb/"+kbHeavyDiskLock) {
		errorf(t, "manifest lists the heavy-disk lock")
	}
	for _, member := range []string{"kb/" + filepath.ToSlash(nested), "kb/projects/demo/summary.md"} {
		if !hasMember(manifest, member) {
			errorf(t, "manifest omitted kept knowledge-base member %s", member)
		}
	}
}
