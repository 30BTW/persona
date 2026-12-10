package node

import (
	"os"
	"path/filepath"
	"testing"
)

// TestClaudeLiveIndexMatchesSameDir pins the O(1) live-set lookup to the old
// per-pid sameDir semantics: lexical Clean equality, symlink/inode identity,
// and the negative case.
func TestClaudeLiveIndexMatchesSameDir(t *testing.T) {
	home := t.TempDir()
	live := filepath.Join(home, "live")
	other := filepath.Join(home, "other")
	for _, d := range []string{live, other} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(home, "live-link")
	if err := os.Symlink(live, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	n := &Node{home: home}
	idx := n.newClaudeLiveIndex(map[int]string{7: live})

	cases := []struct {
		name string
		dir  string
		real string
		want bool
	}{
		{"exact spelling", live, "", true},
		{"cleaned parent traversal", filepath.Join(live, "sub", ".."), live, true},
		{"canonical real", filepath.Join(home, "whatever"), live, true},
		{"symlink alias follows inode", link, "", true},
		{"unrelated directory", other, "", false},
		{"missing directory", filepath.Join(home, "gone"), "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := idx.live(tc.dir, tc.real); got != tc.want {
				t.Fatalf("live(%q,%q) = %v, want %v", tc.dir, tc.real, got, tc.want)
			}
			// The reference predicate must agree on every case.
			ref := false
			for _, candidate := range map[int]string{7: live} {
				candidate = n.expandClaudeDir(candidate)
				if sameDir(candidate, tc.dir) || (tc.real != "" && sameDir(candidate, tc.real)) {
					ref = true
				}
			}
			if ref != tc.want {
				t.Fatalf("index=%v but sameDir reference=%v for %q/%q", idx.live(tc.dir, tc.real), ref, tc.dir, tc.real)
			}
		})
	}

	var nilIdx *claudeLiveIndex
	if nilIdx.live(live, "") {
		t.Fatal("nil index must report not-live")
	}
}

// TestClaudeLiveIndexDedupesPIDs ensures repeated pids sharing a directory do
// not multiply the stored spellings/identities.
func TestClaudeLiveIndexDedupesPIDs(t *testing.T) {
	home := t.TempDir()
	live := filepath.Join(home, "live")
	if err := os.MkdirAll(live, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "live-link")
	if err := os.Symlink(live, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	n := &Node{home: home}
	idx := n.newClaudeLiveIndex(map[int]string{1: live, 2: live, 3: live})
	if len(idx.spellings) != 1 || len(idx.raw) != 1 {
		t.Fatalf("expected one distinct live dir, got %d spellings %d raw", len(idx.spellings), len(idx.raw))
	}
	// An exact spelling is a map hit and must not stat identities.
	if !idx.live(live, "") || idx.infosDone {
		t.Fatal("lexical match should return live without building inode identities")
	}
	// A symlink alias misses the spelling map and lazily resolves one identity.
	if !idx.live(link, "") {
		t.Fatal("symlink alias not detected via inode identity")
	}
	if len(idx.infos) != 1 {
		t.Fatalf("expected one lazily resolved identity, got %d", len(idx.infos))
	}
}
