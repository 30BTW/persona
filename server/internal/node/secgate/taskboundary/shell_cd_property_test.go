package taskboundary_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/secgate/taskboundary"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestShellCdWritableRootsControlFlowProperty checks randomized combinations of
// cd target states (existing directory inside/outside root, missing path,
// regular file, invalid file/.. climb), shell connectors (;, newline, &&, ||,
// |, |&, &, subshell, negation, or-true-and), and relative write commands.
// Any form that can execute the relative write in the original out-of-root cwd
// or an unverified directory must be denied with writable_roots, while a direct
// cd into an existing in-root directory chained with && must remain allowed.
func TestShellCdWritableRootsControlFlowProperty(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	allowed := filepath.Join(repo, "allowed")
	allowedSub := filepath.Join(allowed, "sub")
	outside := filepath.Join(home, "outside")
	for _, dir := range []string{allowedSub, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	inRootFile := filepath.Join(allowed, "regular.txt")
	if err := os.WriteFile(inRootFile, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	repoFile := filepath.Join(repo, "allowed_file")
	if err := os.WriteFile(repoFile, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}

	bc := &proto.BoundaryConstraints{WritableRoots: []string{allowed}}

	type cdTargetSpec struct {
		path          string
		validInRootCd bool
	}
	type connectorSpec struct {
		name          string
		build         func(cdTarget, writeCmd string) string
		propagatesCwd bool
	}

	connectors := []connectorSpec{
		{
			name:          "and",
			build:         func(target, write string) string { return "cd " + target + " && " + write },
			propagatesCwd: true,
		},
		{
			name:  "semicolon",
			build: func(target, write string) string { return "cd " + target + "; " + write },
		},
		{
			name:  "newline",
			build: func(target, write string) string { return "cd " + target + "\n" + write },
		},
		{
			name:  "or",
			build: func(target, write string) string { return "cd " + target + " || " + write },
		},
		{
			name:  "pipe",
			build: func(target, write string) string { return "cd " + target + " | " + write },
		},
		{
			name:  "pipe_all",
			build: func(target, write string) string { return "cd " + target + " |& " + write },
		},
		{
			name:  "background",
			build: func(target, write string) string { return "cd " + target + " & " + write },
		},
		{
			name:  "subshell_semicolon",
			build: func(target, write string) string { return "(cd " + target + "); " + write },
		},
		{
			name:  "subshell_and",
			build: func(target, write string) string { return "(cd " + target + ") && " + write },
		},
		{
			name:  "negated_and",
			build: func(target, write string) string { return "! cd " + target + " && " + write },
		},
		{
			name:  "or_true_and",
			build: func(target, write string) string { return "cd " + target + " || true && " + write },
		},
	}

	var totalRounds, escapeDenied, safeAllowed int

	rapid.Check(t, func(rt *rapid.T) {
		totalRounds++

		fname := rapid.StringMatching(`[a-z][a-z0-9_-]{0,8}\.txt`).Draw(rt, "fname")
		missingSub := "missing_" + rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(rt, "missing_sub")
		writeCmd := rapid.SampledFrom([]string{
			"touch " + fname,
			"echo ok > " + fname,
			"tee " + fname,
			"rm -f " + fname,
			"mkdir " + fname + "_dir",
		}).Draw(rt, "write_cmd")

		targets := []cdTargetSpec{
			{path: allowed, validInRootCd: true},
			{path: "allowed", validInRootCd: true},
			{path: "./allowed", validInRootCd: true},
			{path: allowedSub, validInRootCd: true},
			{path: "allowed/sub", validInRootCd: true},
			{path: filepath.Join(allowed, missingSub), validInRootCd: false},
			{path: "allowed/" + missingSub, validInRootCd: false},
			{path: "allowed/" + missingSub + "/..", validInRootCd: false},
			{path: inRootFile, validInRootCd: false},
			{path: "allowed/regular.txt", validInRootCd: false},
			{path: "allowed/regular.txt/..", validInRootCd: false},
			{path: repoFile, validInRootCd: false},
			{path: outside, validInRootCd: false},
		}

		// Check a freely sampled (connector, target) pair against the independent oracle.
		conn := rapid.SampledFrom(connectors).Draw(rt, "connector")
		target := rapid.SampledFrom(targets).Draw(rt, "target")
		cmd := conn.build(target.path, writeCmd)
		raw, _ := json.Marshal(map[string]any{"command": cmd})
		dec := taskboundary.Evaluate(bc, home, repo, repo, "Bash", "", raw, nil, nil)

		wantAllow := conn.propagatesCwd && target.validInRootCd
		if wantAllow {
			if dec.Denied() {
				rt.Fatalf("safe command %q unexpectedly denied: %s", cmd, dec.Reason())
			}
		} else {
			if !dec.Denied() || dec.Code() != "writable_roots" {
				rt.Fatalf("escape command %q (connector=%s validTarget=%v) must be denied/writable_roots, got denied=%v code=%q",
					cmd, conn.name, target.validInRootCd, dec.Denied(), dec.Code())
			}
		}

		// Always exercise one guaranteed-escape non-propagating connector and one
		// guaranteed-safe existing-dir && command per round so coverage counters
		// verify both paths deterministically under every -rapid.checks / -short mode.
		escapeConn := rapid.SampledFrom(connectors[1:]).Draw(rt, "escape_connector")
		escapeTarget := rapid.SampledFrom(targets).Draw(rt, "escape_target")
		escapeCmd := escapeConn.build(escapeTarget.path, writeCmd)
		escapeRaw, _ := json.Marshal(map[string]any{"command": escapeCmd})
		escapeDec := taskboundary.Evaluate(bc, home, repo, repo, "Bash", "", escapeRaw, nil, nil)
		if !escapeDec.Denied() || escapeDec.Code() != "writable_roots" {
			rt.Fatalf("non-&& escape command %q must be denied/writable_roots, got denied=%v code=%q",
				escapeCmd, escapeDec.Denied(), escapeDec.Code())
		}
		escapeDenied++

		safeTarget := rapid.SampledFrom(targets[:5]).Draw(rt, "safe_target")
		safeCmd := connectors[0].build(safeTarget.path, writeCmd)
		safeRaw, _ := json.Marshal(map[string]any{"command": safeCmd})
		safeDec := taskboundary.Evaluate(bc, home, repo, repo, "Bash", "", safeRaw, nil, nil)
		if safeDec.Denied() {
			rt.Fatalf("safe cd && write command %q unexpectedly denied: %s", safeCmd, safeDec.Reason())
		}
		safeAllowed++
	})

	minRounds := 50
	if testing.Short() {
		minRounds = 10
	}
	if totalRounds < minRounds || escapeDenied < minRounds || safeAllowed < minRounds {
		t.Fatalf("insufficient property coverage: rounds=%d escapeDenied=%d safeAllowed=%d (min %d)",
			totalRounds, escapeDenied, safeAllowed, minRounds)
	}
}
