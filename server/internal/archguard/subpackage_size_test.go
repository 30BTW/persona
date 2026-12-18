package archguard

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// TestSubpackageSizeCapOnlyShrinks is the anti-"new fat root" guard (#34788). The direct
// child ceiling (subpackage_ceilings_test.go) stops flat micro-package sprawl; this guard
// stops an extracted subpackage from silently growing into a second multi-thousand-line
// root package. Every *single* production package (one directory, counting only the
// non-test *.go files directly in it, never its nested subpackages) under
// internal/assistant, internal/hub and internal/node is held to a high-ROI default cap.
// The three root packages themselves are excluded: they are already held by
// TestAssistantRootOnlyShrinks and TestRootPackageSizeOnlyShrinks.
//
// The cap sits just above the measured P98 of the 528 non-root packages on origin/main
// (about 20 files / 5,420 lines; P95 was about 12 files / 3,000 lines), so healthy
// bounded contexts keep comfortable room while a runaway "second root" is hard-blocked.
// The small set of packages already over the cap is grandfathered in
// testdata/subpackage_size.txt with its measured counts as a frozen ceiling: a row may
// only shrink, a package may not grow above the merge base, and once it is within the
// default cap its row must be removed (it drops off the baseline). No new package may be
// added to the grandfather list.
const (
	subpackageSizeBaseline = "subpackage_size.txt"
	// subpackageMaxFiles is the default production-file cap for one package directory.
	subpackageMaxFiles = 25
	// subpackageMaxLines is the default production-line cap for one package directory.
	subpackageMaxLines = 6000
	// subpackageSizeUpdate regenerates the baseline to the currently over-cap packages.
	subpackageSizeUpdate = "SUBPACKAGE_SIZE_UPDATE"
)

var subpackageSizeRoots = []string{"internal/assistant", "internal/hub", "internal/node"}

// subpackageSize is one single package directory's direct production size.
type subpackageSize struct {
	pkg   string
	files int
	lines int
}

// subpackageSizeRow is one grandfathered package's frozen ceiling.
type subpackageSizeRow struct {
	pkg   string
	files int
	lines int
}

// validSubpackagePkg keeps baseline rows inside the three guarded trees and off the root
// packages themselves.
func validSubpackagePkg(pkg string) bool {
	for _, root := range subpackageSizeRoots {
		if pkg == root {
			return false
		}
		if strings.HasPrefix(pkg, root+"/") && len(strings.TrimPrefix(pkg, root+"/")) > 0 {
			return true
		}
	}
	return false
}

// scanSubpackageSizes measures every single production package under the three roots. A
// package counts only the non-test .go files directly in its own directory; nested
// subpackages are measured as their own packages. testdata and dot/underscore directories
// are skipped at every depth.
func scanSubpackageSizes(t *testing.T, tree fs.FS) []subpackageSize {
	t.Helper()
	counts := map[string]*subpackageSize{}
	for _, root := range subpackageSizeRoots {
		err := fs.WalkDir(tree, root, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if name != root && (entry.Name() == "testdata" ||
					strings.HasPrefix(entry.Name(), ".") || strings.HasPrefix(entry.Name(), "_")) {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			dir := path.Dir(name)
			if slices.Contains(subpackageSizeRoots, dir) {
				return nil // the root packages are guarded separately
			}
			src, err := fs.ReadFile(tree, name)
			if err != nil {
				return err
			}
			c := counts[dir]
			if c == nil {
				c = &subpackageSize{pkg: dir}
				counts[dir] = c
			}
			c.files++
			c.lines += countGoSourceLines(src)
			return nil
		})
		if errors.Is(err, fs.ErrNotExist) {
			continue // a planted tree may only contain some roots
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	out := make([]subpackageSize, 0, len(counts))
	for _, c := range counts {
		out = append(out, *c)
	}
	slices.SortFunc(out, func(a, b subpackageSize) int { return strings.Compare(a.pkg, b.pkg) })
	return out
}

// parseSubpackageSize reads "<package> <src_files> <src_lines>" rows. Comments and blank
// lines are ignored (listLine strips inline comments too). Rows must be sorted by package.
func parseSubpackageSize(text string) ([]subpackageSizeRow, []string) {
	var rows []subpackageSizeRow
	var problems []string
	seen := map[string]bool{}
	var prev string
	for _, line := range listLines(text) {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			problems = append(problems, fmt.Sprintf("testdata/%s: %q is not \"<package> <src_files> <src_lines>\"",
				subpackageSizeBaseline, line))
			continue
		}
		pkg := fields[0]
		files, errFiles := strconv.Atoi(fields[1])
		lines, errLines := strconv.Atoi(fields[2])
		if errFiles != nil || errLines != nil || files <= 0 || lines <= 0 {
			problems = append(problems, fmt.Sprintf("testdata/%s: %q needs positive integer counts",
				subpackageSizeBaseline, line))
			continue
		}
		if !validSubpackagePkg(pkg) {
			problems = append(problems, fmt.Sprintf("testdata/%s: %q must be a non-root package under %s",
				subpackageSizeBaseline, pkg, strings.Join(subpackageSizeRoots, ", ")))
			continue
		}
		if seen[pkg] {
			problems = append(problems, fmt.Sprintf("testdata/%s lists %s twice", subpackageSizeBaseline, pkg))
			continue
		}
		if prev != "" && pkg < prev {
			problems = append(problems, fmt.Sprintf("testdata/%s rows must be sorted: %s follows %s",
				subpackageSizeBaseline, pkg, prev))
		}
		seen[pkg] = true
		prev = pkg
		rows = append(rows, subpackageSizeRow{pkg: pkg, files: files, lines: lines})
	}
	return rows, problems
}

// subpackageSizeFindings is the pure decision core. measured is the current tree, rows the
// frozen baseline, baseRows the baseline at the merge base (nil when the file is new at the
// base), baseSizes the merge-base measurements for grandfathered packages and haveBase
// whether a merge base is known.
func subpackageSizeFindings(measured []subpackageSize, rows []subpackageSizeRow,
	baseRows map[string]subpackageSizeRow, baseSizes map[string]subpackageSize, haveBase bool) []string {
	var findings []string
	byPkg := map[string]subpackageSize{}
	for _, m := range measured {
		byPkg[m.pkg] = m
	}
	rowByPkg := map[string]subpackageSizeRow{}
	for _, r := range rows {
		rowByPkg[r.pkg] = r
	}
	for _, m := range measured {
		row, grandfathered := rowByPkg[m.pkg]
		if !grandfathered {
			if m.files > subpackageMaxFiles || m.lines > subpackageMaxLines {
				findings = append(findings, fmt.Sprintf(
					"RULE subpackage-size %s is a new subpackage with %d production files / %d lines, above the cap %d files / %d lines: "+
						"split it into cohesive bounded-context packages or converge it into an existing component; a new package may not be grandfathered (#34788)",
					m.pkg, m.files, m.lines, subpackageMaxFiles, subpackageMaxLines))
			}
			continue
		}
		if m.files > row.files || m.lines > row.lines {
			findings = append(findings, fmt.Sprintf(
				"RULE subpackage-size %s is %d files / %d lines, above its frozen baseline %d files / %d lines: "+
					"grandfathered packages only shrink; split or move code out instead of growing the package (#34788)",
				m.pkg, m.files, m.lines, row.files, row.lines))
		}
		if haveBase {
			if base, ok := baseSizes[m.pkg]; ok && (m.files > base.files || m.lines > base.lines) {
				findings = append(findings, fmt.Sprintf(
					"RULE subpackage-size %s grew to %d files / %d lines, above its %d files / %d lines at the merge base: "+
						"the net size of a grandfathered package must not grow relative to main (#34788)",
					m.pkg, m.files, m.lines, base.files, base.lines))
			}
		}
		if m.files <= subpackageMaxFiles && m.lines <= subpackageMaxLines {
			findings = append(findings, fmt.Sprintf(
				"RULE subpackage-size %s is now within the default cap (%d files / %d lines): remove its row from testdata/%s "+
					"(run SUBPACKAGE_SIZE_UPDATE=1) so it drops off the grandfather list (#34788)",
				m.pkg, m.files, m.lines, subpackageSizeBaseline))
		}
	}
	for _, row := range rows {
		if _, ok := byPkg[row.pkg]; !ok {
			findings = append(findings, fmt.Sprintf(
				"RULE subpackage-size testdata/%s still lists %s, which has no production package: remove the row",
				subpackageSizeBaseline, row.pkg))
		}
		if baseRows != nil {
			if _, existed := baseRows[row.pkg]; !existed {
				findings = append(findings, fmt.Sprintf(
					"RULE subpackage-size %s is a new grandfather row: the baseline is the one-time list of packages already "+
						"over the cap; no new package may be added to it, so split or shrink the package instead (#34788)",
					row.pkg))
			}
		}
	}
	slices.Sort(findings)
	return findings
}

// packageSizeAtBase measures one package directory's direct production size at the merge
// base from git blobs, using the same direct-file predicate as scanSubpackageSizes.
func packageSizeAtBase(t *testing.T, mergeBase, pkg string) (files, lines int) {
	t.Helper()
	out := domainGit(t, "ls-tree", "-r", "--name-only", "-z", mergeBase, "--", pkg)
	var repoPaths []string
	for _, p := range strings.Split(out, "\x00") {
		if p == "" {
			continue
		}
		rel, ok := strings.CutPrefix(p, pkg+"/")
		if !ok || strings.Contains(rel, "/") {
			continue // direct file only; nested packages are measured separately
		}
		if strings.HasSuffix(rel, ".go") && !strings.HasSuffix(rel, "_test.go") {
			repoPaths = append(repoPaths, "server/"+p)
		}
	}
	blobs := gitBlobs(t, mergeBase, repoPaths)
	for _, repoPath := range repoPaths {
		files++
		lines += countGoSourceLines([]byte(blobs[repoPath]))
	}
	return files, lines
}

// writeSubpackageSizeBaseline rewrites the baseline with exactly the packages currently
// over the default cap, sorted and with their measured counts; it never raises a count and
// drops packages that are within the cap.
func writeSubpackageSizeBaseline(t *testing.T, measured []subpackageSize) {
	t.Helper()
	var b strings.Builder
	b.WriteString("# Single-package size cap grandfather list for internal/{assistant,hub,node} (#34788).\n")
	b.WriteString("# Each row is \"<package> <production_go_files> <production_go_lines>\" and is the frozen\n")
	b.WriteString("# ceiling for a package already over the default cap (25 files / 6000 lines) when the guard\n")
	b.WriteString("# landed. Rows only shrink; a package that reaches the cap drops off this list. Regenerate\n")
	b.WriteString("# with: SUBPACKAGE_SIZE_UPDATE=1 go test -count=1 -run '^TestSubpackageSizeCapOnlyShrinks$' ./internal/archguard/\n")
	for _, m := range measured {
		if m.files > subpackageMaxFiles || m.lines > subpackageMaxLines {
			fmt.Fprintf(&b, "%s %d %d\n", m.pkg, m.files, m.lines)
		}
	}
	if err := os.WriteFile(filepath.Join("testdata", subpackageSizeBaseline), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSubpackageSizeCapOnlyShrinks(t *testing.T) {
	mergeBase := domainMergeBase(t)
	baselinePath := filepath.Join("testdata", subpackageSizeBaseline)
	raw, err := os.ReadFile(baselinePath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	update := os.Getenv(subpackageSizeUpdate) != ""
	if errors.Is(err, fs.ErrNotExist) && !update {
		t.Fatalf("testdata/%s is missing; generate it with %s=1", subpackageSizeBaseline, subpackageSizeUpdate)
	}
	rows, problems := parseSubpackageSize(string(raw))
	if len(problems) > 0 {
		t.Fatal(strings.Join(problems, "; "))
	}

	measured := scanSubpackageSizes(t, os.DirFS(serverDir))
	t.Logf("measured %d non-root single packages under %s", len(measured), strings.Join(subpackageSizeRoots, ", "))
	if update {
		writeSubpackageSizeBaseline(t, measured)
		rows, problems = parseSubpackageSize(func() string {
			text, readErr := os.ReadFile(baselinePath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			return string(text)
		}())
		if len(problems) > 0 {
			t.Fatal(strings.Join(problems, "; "))
		}
		t.Logf("rewrote testdata/%s with %d grandfather rows", subpackageSizeBaseline, len(rows))
	}

	var baseRows map[string]subpackageSizeRow
	if baseText, ok := testdataAtBase(t, mergeBase, subpackageSizeBaseline); ok {
		baseParsed, baseProblems := parseSubpackageSize(baseText)
		if len(baseProblems) > 0 {
			t.Fatalf("testdata/%s at the merge base does not read: %s",
				subpackageSizeBaseline, strings.Join(baseProblems, "; "))
		}
		baseRows = map[string]subpackageSizeRow{}
		for _, r := range baseParsed {
			baseRows[r.pkg] = r
		}
	}
	var baseSizes map[string]subpackageSize
	if mergeBase != "" {
		baseSizes = map[string]subpackageSize{}
		for _, r := range rows {
			files, lines := packageSizeAtBase(t, mergeBase, r.pkg)
			baseSizes[r.pkg] = subpackageSize{pkg: r.pkg, files: files, lines: lines}
			t.Logf("%s at merge base: %d files / %d lines", r.pkg, files, lines)
		}
	}

	findings := subpackageSizeFindings(measured, rows, baseRows, baseSizes, mergeBase != "")
	for _, finding := range findings {
		t.Error(guardDiagnostic(t.Name(), finding,
			"Split the package into cohesive bounded-context packages or move code into existing components; "+
				"for a grandfathered package only shrink it and tighten/remove its row with SUBPACKAGE_SIZE_UPDATE=1"))
	}
}

func TestSubpackageSizePlanted(t *testing.T) {
	// Scanner semantics: direct files count once per package; nested packages are their
	// own; tests and testdata are excluded; the root package is excluded.
	tree := fstest.MapFS{
		"internal/assistant/big/a.go":          {Data: []byte("package big\n\nfunc A() {}\n")}, // 3 lines
		"internal/assistant/big/b.go":          {Data: []byte("package big\n")},                // 1 line
		"internal/assistant/big/b_test.go":     {Data: []byte("package big\n")},
		"internal/assistant/big/testdata/x.go": {Data: []byte("package testdata\n")},
		"internal/assistant/big/nested/c.go":   {Data: []byte("package nested\n")},
		"internal/assistant/root.go":           {Data: []byte("package assistant\n")},
		"internal/hub/small/h.go":              {Data: []byte("package small\n")},
	}
	sizes := scanSubpackageSizes(t, tree)
	byPkg := map[string]subpackageSize{}
	for _, s := range sizes {
		byPkg[s.pkg] = s
	}
	big := byPkg["internal/assistant/big"]
	if big.files != 2 || big.lines != 4 {
		t.Errorf("big package counted %d files/%d lines, want 2/4 (direct prod only)", big.files, big.lines)
	}
	if nested := byPkg["internal/assistant/big/nested"]; nested.files != 1 || nested.lines != 1 {
		t.Errorf("nested package counted %+v, want 1/1", nested)
	}
	if _, ok := byPkg["internal/assistant"]; ok {
		t.Error("the assistant root package must be excluded from the subpackage size scan")
	}
	if _, ok := byPkg["internal/assistant/big/testdata"]; ok {
		t.Error("testdata must not be scanned as a package")
	}

	// Parser validation.
	if rows, problems := parseSubpackageSize("internal/assistant/launch 9 6494\n"); len(problems) != 0 || len(rows) != 1 {
		t.Fatalf("valid row failed: rows=%v problems=%v", rows, problems)
	}
	for _, bad := range []string{
		"internal/assistant/launch 9",                                        // missing lines
		"internal/assistant/launch x 10",                                     // non-integer files
		"internal/assistant/launch 0 10",                                     // non-positive
		"internal/assistant 10 100",                                          // root package
		"internal/other/x 10 100",                                            // outside the guarded roots
		"internal/assistant/launch 9 6494\ninternal/assistant/launch 8 6000", // duplicate
		"internal/hub/z 1 1\ninternal/assistant/a 1 1",                       // unsorted
	} {
		if _, problems := parseSubpackageSize(bad); len(problems) == 0 {
			t.Errorf("expected parse problem for %q", bad)
		}
	}

	over := func(pkg string, files, lines int) subpackageSize {
		return subpackageSize{pkg: pkg, files: files, lines: lines}
	}
	row := func(pkg string, files, lines int) subpackageSizeRow {
		return subpackageSizeRow{pkg: pkg, files: files, lines: lines}
	}

	// A brand-new package over either cap is blocked.
	newFat := []subpackageSize{over("internal/assistant/newfat", subpackageMaxFiles+1, 100)}
	if f := subpackageSizeFindings(newFat, nil, nil, nil, false); len(f) != 1 ||
		!strings.Contains(f[0], "above the cap 25 files / 6000 lines") {
		t.Fatalf("new over-file package must be blocked, got %q", f)
	}
	newFatLines := []subpackageSize{over("internal/hub/newfat", 5, subpackageMaxLines+1)}
	if f := subpackageSizeFindings(newFatLines, nil, nil, nil, false); len(f) != 1 ||
		!strings.Contains(f[0], "above the cap") {
		t.Fatalf("new over-line package must be blocked, got %q", f)
	}
	// A package within both caps passes without a row.
	if f := subpackageSizeFindings([]subpackageSize{over("internal/node/tidy", 10, 2000)}, nil, nil, nil, false); len(f) != 0 {
		t.Fatalf("within-cap package must pass, got %q", f)
	}

	// A grandfathered package that shrinks but remains over the default cap stays quiet.
	grand := []subpackageSize{over("internal/assistant/old", 26, 7000)}
	rows := []subpackageSizeRow{row("internal/assistant/old", 30, 8000)}
	if f := subpackageSizeFindings(grand, rows, nil, nil, false); len(f) != 0 {
		t.Fatalf("shrunk-but-still-over-cap grandfathered package must pass, got %q", f)
	}
	grown := []subpackageSize{over("internal/assistant/old", 31, 4000)}
	if f := subpackageSizeFindings(grown, rows, nil, nil, false); len(f) != 1 ||
		!strings.Contains(f[0], "above its frozen baseline 30 files / 8000 lines") {
		t.Fatalf("growing past the row must fail, got %q", f)
	}

	// Growth above the merge-base measurement fails even when still under the row.
	baseSizes := map[string]subpackageSize{"internal/assistant/old": over("internal/assistant/old", 26, 7000)}
	grewBase := []subpackageSize{over("internal/assistant/old", 27, 7000)}
	if f := subpackageSizeFindings(grewBase, rows, nil, baseSizes, true); len(f) != 1 ||
		!strings.Contains(f[0], "above its 26 files / 7000 lines at the merge base") {
		t.Fatalf("growth above merge base must fail, got %q", f)
	}
	if f := subpackageSizeFindings(grand, rows, nil, baseSizes, true); len(f) != 0 {
		t.Fatalf("unchanged-from-base grandfathered package must pass, got %q", f)
	}

	// A grandfathered package that reaches the default cap must drop its row.
	withinCap := []subpackageSize{over("internal/assistant/old", 25, 6000)}
	if f := subpackageSizeFindings(withinCap, rows, nil, nil, false); len(f) != 1 ||
		!strings.Contains(f[0], "now within the default cap") {
		t.Fatalf("within-cap grandfather row must be flagged for removal, got %q", f)
	}

	// A row absent at the merge base is a forbidden new grandfather entry.
	baseRows := map[string]subpackageSizeRow{"internal/assistant/existing": row("internal/assistant/existing", 26, 6001)}
	newRow := []subpackageSizeRow{row("internal/assistant/newgrand", 26, 6001)}
	measured := []subpackageSize{over("internal/assistant/newgrand", 26, 6001)}
	if f := subpackageSizeFindings(measured, newRow, baseRows, nil, true); !slices.ContainsFunc(f, func(s string) bool {
		return strings.Contains(s, "new grandfather row")
	}) {
		t.Fatalf("new grandfather row must be refused, got %q", f)
	}
	// At bootstrap the baseline is absent at the base (baseRows == nil), so the one-time
	// list is allowed.
	if f := subpackageSizeFindings(measured, newRow, nil, nil, true); len(f) != 0 {
		t.Fatalf("bootstrap baseline should be allowed, got %q", f)
	}

	// A row whose package disappeared must be removed.
	if f := subpackageSizeFindings(nil, rows, nil, nil, false); len(f) != 1 ||
		!strings.Contains(f[0], "still lists internal/assistant/old") {
		t.Fatalf("missing package row must be flagged, got %q", f)
	}
}
