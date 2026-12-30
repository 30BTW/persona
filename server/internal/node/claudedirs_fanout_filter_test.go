//go:build !node_shard || node_claude

package node

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// An expired automatic temporary root (a completed scan with no live pid in
// it) must not be searched by the fan-out either, matching discovery's
// expiry hiding (#27065 P1). A stale reused-pid file there must not revive a
// session the list has dropped.

// A blocked config root must not supply the pid's session file through the
// fan-out fallback (#27065 P1): sessionFromProcess binds a pane id from this
// path before listBlockedIn sees the resulting row, and cwd-based blocking
// cannot catch a config root whose session cwd is outside the blocked pattern.
func TestClaudeSessionFileFanoutSkipsBlockedRoot(t *testing.T) {
	// The synthetic roots are stable config roots, not ephemeral temp roots:
	// scope the temp classifier to an unrelated zone so expiry does not hide
	// the allowed root under test.
	usageTempRootsAre(t, filepath.Join(t.TempDir(), "unused-temp-zone"))
	root := t.TempDir()
	allowed := filepath.Join(root, "allowed")
	blocked := filepath.Join(root, "blocked")
	for _, d := range []string{allowed, blocked} {
		if err := os.MkdirAll(filepath.Join(d, "sessions"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const pid = 555111
	// The blocked root's file is newest: without the filter it would win the
	// mtime tie-break, which is exactly the misattribution the filter prevents.
	writeFanoutSession(t, allowed, pid, "allowed-sess", time.Now().Add(-time.Hour))
	blockedFile := writeFanoutSession(t, blocked, pid, "blocked-sess", time.Now())
	wantAllowed, err := filepath.EvalSymlinks(filepath.Join(allowed, "sessions", "555111.json"))
	if err != nil {
		t.Fatal(err)
	}

	n, _ := fanoutTestNode(t, allowed, blocked)
	testSetBlocked(n, []string{blocked})

	got := n.claudeDirsOwner().SessionFile(pid)
	if got == blockedFile {
		t.Fatalf("fan-out returned a session file from blocked root: %q", got)
	}
	if got != wantAllowed {
		t.Fatalf("fan-out = %q, want the allowed root file %q", got, wantAllowed)
	}
}

// A config root belonging to another Persona's private profile (#22961) must be
// excluded from the fan-out just as existingClaudeDirs excludes it.
func TestClaudeSessionFileFanoutSkipsForeignProfile(t *testing.T) {
	usageTempRootsAre(t, filepath.Join(t.TempDir(), "fanout-non-temp-zone"))
	home := t.TempDir()
	// Another node's data directory carries a machine-uid marker and a profiles
	// child; that shape is what otherPersonaProfile recognizes.
	foreignData := filepath.Join(home, "foreign-node")
	foreignProfile := filepath.Join(foreignData, "profiles", "claude")
	if err := os.MkdirAll(filepath.Join(foreignProfile, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foreignData, "machine-uid"), []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	own := t.TempDir()
	allowed := filepath.Join(own, "allowed")
	if err := os.MkdirAll(filepath.Join(allowed, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	const pid = 555222
	writeFanoutSession(t, allowed, pid, "own-sess", time.Now().Add(-time.Hour))
	foreignFile := writeFanoutSession(t, foreignProfile, pid, "foreign-sess", time.Now())
	wantAllowed, err := filepath.EvalSymlinks(filepath.Join(allowed, "sessions", "555222.json"))
	if err != nil {
		t.Fatal(err)
	}

	n, _ := fanoutTestNode(t, allowed, foreignProfile)
	n.home = own
	n.dir = filepath.Join(own, "nodedir")
	got := n.claudeDirsOwner().SessionFile(pid)
	if got == foreignFile {
		t.Fatalf("fan-out returned another Persona profile's session file: %q", got)
	}
	if got != wantAllowed {
		t.Fatalf("fan-out = %q, want allowed root %q", got, wantAllowed)
	}
}
