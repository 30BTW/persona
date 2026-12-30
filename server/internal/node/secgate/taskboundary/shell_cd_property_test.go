package taskboundary_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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
	if runtime.GOOS == "windows" {
		t.Skip("POSIX writable-root property test")
	}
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

// TestShellCdSymlinkChainDotDotProperty checks randomized chains of symlink
// entries followed by real child descents and consecutive ".." climbs. Any
// climb that crosses a symlink where logical and physical parents diverge must
// fail closed with writable_roots, while non-symlink climbs that remain inside
// the writable root stay allowed.
func TestShellCdSymlinkChainDotDotProperty(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink property test")
	}
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	allowed := filepath.Join(repo, "allowed")
	allowedSub := filepath.Join(allowed, "sub")
	allowedDeep := filepath.Join(allowedSub, "deep")
	allowedLeaf := filepath.Join(allowedDeep, "leaf")
	hopDir := filepath.Join(repo, "hopdir")
	for _, dir := range []string{allowedLeaf, hopDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	outsideLinkToSub := filepath.Join(repo, "outside-link-to-sub")
	if err := os.Symlink(allowedSub, outsideLinkToSub); err != nil {
		t.Fatal(err)
	}
	twoHopLinkToSub := filepath.Join(repo, "two-hop-link-to-sub")
	if err := os.Symlink(outsideLinkToSub, twoHopLinkToSub); err != nil {
		t.Fatal(err)
	}
	hopDirToSub := filepath.Join(hopDir, "to-sub")
	if err := os.Symlink(allowedSub, hopDirToSub); err != nil {
		t.Fatal(err)
	}
	repoToHopDir := filepath.Join(repo, "to-hopdir")
	if err := os.Symlink(hopDir, repoToHopDir); err != nil {
		t.Fatal(err)
	}

	bc := &proto.BoundaryConstraints{WritableRoots: []string{allowed}}

	type entrySpec struct {
		steps      []string
		throughSym bool
		realDepth  int // depth below allowed (sub=1, deep=2, leaf=3)
	}

	symEntries := []entrySpec{
		{steps: []string{"cd outside-link-to-sub"}, throughSym: true, realDepth: 1},
		{steps: []string{"cd " + outsideLinkToSub}, throughSym: true, realDepth: 1},
		{steps: []string{"cd two-hop-link-to-sub"}, throughSym: true, realDepth: 1},
		{steps: []string{"cd to-hopdir", "cd to-sub"}, throughSym: true, realDepth: 1},
	}
	realEntries := []entrySpec{
		{steps: []string{"cd allowed/sub"}, throughSym: false, realDepth: 1},
		{steps: []string{"cd allowed", "cd sub"}, throughSym: false, realDepth: 1},
		{steps: []string{"cd " + allowedSub}, throughSym: false, realDepth: 1},
	}

	buildClimb := func(rt *rapid.T, n int, prefix string) []string {
		if n <= 0 {
			return nil
		}
		if n == 1 {
			return []string{"cd .."}
		}
		if rapid.Bool().Draw(rt, prefix+"_combined") {
			parts := make([]string, n)
			for i := range parts {
				parts[i] = ".."
			}
			return []string{"cd " + strings.Join(parts, "/")}
		}
		steps := make([]string, n)
		for i := range steps {
			steps[i] = "cd .."
		}
		return steps
	}

	var totalRounds, symCrossDenied, realInRootAllowed, realOutOfRootDenied int

	rapid.Check(t, func(rt *rapid.T) {
		totalRounds++

		fname := rapid.StringMatching(`[a-z][a-z0-9_-]{0,8}\.txt`).Draw(rt, "fname")
		writeCmd := rapid.SampledFrom([]string{
			"touch " + fname,
			"echo ok > " + fname,
			"tee " + fname,
		}).Draw(rt, "write_cmd")

		extraDescent := rapid.IntRange(0, 2).Draw(rt, "extra_descent")
		descentSteps := func(depth int) []string {
			switch depth {
			case 1:
				return []string{"cd deep"}
			case 2:
				return []string{"cd deep", "cd leaf"}
			default:
				return nil
			}
		}

		// 1. Symlink entry + optional real descent + climb crossing the symlink must fail closed.
		symEntry := rapid.SampledFrom(symEntries).Draw(rt, "sym_entry")
		crossSteps := extraDescent + 1
		parts := append([]string{}, symEntry.steps...)
		parts = append(parts, descentSteps(extraDescent)...)
		parts = append(parts, buildClimb(rt, crossSteps, "sym_cross")...)
		parts = append(parts, writeCmd)
		symCmd := strings.Join(parts, " && ")
		symRaw, _ := json.Marshal(map[string]any{"command": symCmd})
		symDec := taskboundary.Evaluate(bc, home, repo, repo, "Bash", "", symRaw, nil, nil)
		if !symDec.Denied() || symDec.Code() != "writable_roots" {
			rt.Fatalf("symlink cross command %q must be denied/writable_roots, got denied=%v code=%q",
				symCmd, symDec.Denied(), symDec.Code())
		}
		symCrossDenied++

		// 2. Real non-symlink entry + descent + climb staying inside allowed must remain allowed.
		realEntry := rapid.SampledFrom(realEntries).Draw(rt, "real_entry")
		maxSafeClimb := realEntry.realDepth + extraDescent
		safeClimb := rapid.IntRange(0, maxSafeClimb).Draw(rt, "safe_climb")
		realParts := append([]string{}, realEntry.steps...)
		realParts = append(realParts, descentSteps(extraDescent)...)
		realParts = append(realParts, buildClimb(rt, safeClimb, "real_safe")...)
		realParts = append(realParts, writeCmd)
		realCmd := strings.Join(realParts, " && ")
		realRaw, _ := json.Marshal(map[string]any{"command": realCmd})
		realDec := taskboundary.Evaluate(bc, home, repo, repo, "Bash", "", realRaw, nil, nil)
		if realDec.Denied() {
			rt.Fatalf("safe non-symlink command %q unexpectedly denied: %s", realCmd, realDec.Reason())
		}
		realInRootAllowed++

		// 3. Real non-symlink entry + descent + climb exceeding allowed depth must be denied.
		escapeClimb := maxSafeClimb + 1
		escParts := append([]string{}, realEntry.steps...)
		escParts = append(escParts, descentSteps(extraDescent)...)
		escParts = append(escParts, buildClimb(rt, escapeClimb, "real_escape")...)
		escParts = append(escParts, writeCmd)
		escCmd := strings.Join(escParts, " && ")
		escRaw, _ := json.Marshal(map[string]any{"command": escCmd})
		escDec := taskboundary.Evaluate(bc, home, repo, repo, "Bash", "", escRaw, nil, nil)
		if !escDec.Denied() || escDec.Code() != "writable_roots" {
			rt.Fatalf("out-of-root non-symlink command %q must be denied/writable_roots, got denied=%v code=%q",
				escCmd, escDec.Denied(), escDec.Code())
		}
		realOutOfRootDenied++
	})

	minRounds := 50
	if testing.Short() {
		minRounds = 10
	}
	if totalRounds < minRounds || symCrossDenied < minRounds || realInRootAllowed < minRounds || realOutOfRootDenied < minRounds {
		t.Fatalf("insufficient symlink property coverage: rounds=%d symCrossDenied=%d realInRootAllowed=%d realOutOfRootDenied=%d (min %d)",
			totalRounds, symCrossDenied, realInRootAllowed, realOutOfRootDenied, minRounds)
	}
}
