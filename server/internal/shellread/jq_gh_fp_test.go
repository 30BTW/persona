package shellread

import (
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestStdinJqPostFilterFlagsFalsePositives(t *testing.T) {
	allowed := [][]string{
		{"jq", ".data.id", "-r"},
		{"jq", ".items[]", "-rc"},
		{"jq", ".items[]", "--raw-output", "--compact-output"},
		{"jq", ".items[] | select(.id == $id)", "--arg", "id", "42"},
		{"jq", ".items[] | select(.n == $n)", "--argjson", "n", "7"},
		{"jq", "-r", ".a", "--indent", "2"},
		{"jq", ".a", "-e", "-S"},
		{"jq", ".a", "--raw-output0"},
		{"jq", ".a", "-r", "--"},
	}
	for _, w := range allowed {
		if !StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = false, want true", w)
		}
		if !JqFilterWithExpr(w) {
			t.Errorf("JqFilterWithExpr(%q) = false, want true", w)
		}
	}

	refused := [][]string{
		// Flags after `--` are positional file operands, never options.
		{"jq", ".a", "--", "-r"},
		{"jq", "--", ".a", "-r"},
		{"jq", ".a", "--", "--raw-output"},
		// Dangerous file/module/test options remain rejected in any position.
		{"jq", ".a", "-f", "script.jq"},
		{"jq", ".a", "--from-file", "script.jq"},
		{"jq", ".a", "-L", "/tmp"},
		{"jq", ".a", "--library-path", "/tmp"},
		{"jq", ".a", "--rawfile", "x", "/etc/passwd"},
		{"jq", ".a", "--slurpfile", "x", "/etc/passwd"},
		{"jq", ".a", "--argfile", "x", "/etc/passwd"},
		{"jq", ".a", "--run-tests"},
		// Invalid option arguments and file operands remain rejected.
		{"jq", ".a", "--arg", "ENV", "1"},
		{"jq", ".a", "--arg", "", "1"},
		{"jq", ".a", "--arg", "k"},
		{"jq", ".a", "--argjson", "k"},
		{"jq", ".a", "--indent", "abc"},
		{"jq", ".a", "--indent=2"},
		{"jq", ".a", "-r", "data.json"},
		{"jq", "env", "-r"},
	}
	for _, w := range refused {
		if StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = true, want false", w)
		}
		if JqFilterWithExpr(w) {
			t.Errorf("JqFilterWithExpr(%q) = true, want false", w)
		}
	}
}

func TestGitHubAPIReadTypedFieldFalsePositives(t *testing.T) {
	allowed := [][]string{
		{"api", "-X", "GET", "repos/o/r/issues", "-F", "per_page=100", "-F", "page=2"},
		{"api", "--method=GET", "repos/o/r/issues", "--field", "per_page=50"},
		{"api", "--method", "HEAD", "repos/o/r/issues", "--field=state=open"},
		{"api", "-F", "per_page=100", "-X", "get", "repos/o/r/issues"},
		{"api", "-X", "GET", "repos/o/r/issues", "-F", "author=user@example.com"},
		{"api", "-X", "GET", "repos/o/r/issues", "-F", "draft=false", "--jq", ".[].number"},
	}
	for _, args := range allowed {
		if !GitHubQuery(args) {
			t.Errorf("GitHubQuery(%q) = false, want true", args)
		}
	}

	refused := [][]string{
		// Without an explicit GET/HEAD method, -F/--field switches gh api to POST.
		{"api", "repos/o/r/issues", "-F", "per_page=100"},
		{"api", "repos/o/r/issues", "--field=per_page=100"},
		// @-prefixed values read local files or stdin.
		{"api", "-X", "GET", "repos/o/r/issues", "-F", "body=@/etc/passwd"},
		{"api", "-X", "GET", "repos/o/r/issues", "-F", "body=@-"},
		{"api", "-X", "GET", "repos/o/r/issues", "-F", "body= @/etc/passwd"},
		{"api", "-X", "GET", "repos/o/r/issues", "--field=body=@secret.txt"},
		// GraphQL, mutating methods, and malformed key=value pairs remain refused.
		{"api", "-X", "GET", "graphql", "-F", "owner=nwverse"},
		{"api", "-X", "POST", "repos/o/r/issues", "-F", "title=hi"},
		{"api", "-X", "GET", "repos/o/r/issues", "-F", "missing_equals"},
		{"api", "-X", "GET", "repos/o/r/issues", "-F", "=novalue"},
		{"api", "-X", "GET", "repos/o/r/issues", "-F", "k=v\nInjected: 1"},
		{"api", "-X", "GET", "repos/o/r/issues", "-F", "k=v\x00"},
		{"api", "-X", "GET", "repos/o/r/issues", "-F"},
	}
	for _, args := range refused {
		if GitHubQuery(args) {
			t.Errorf("GitHubQuery(%q) = true, want false", args)
		}
	}
}

func TestStdinJqFlagPlacementProperty(t *testing.T) {
	safeFlags := [][]string{
		{"-r"},
		{"-c"},
		{"-rc"},
		{"-S"},
		{"--raw-output"},
		{"--compact-output"},
		{"--indent", "2"},
		{"--arg", "k", "v"},
		{"--argjson", "n", "1"},
	}
	dangerousFlags := [][]string{
		{"-f", "x.jq"},
		{"--from-file", "x.jq"},
		{"-L", "/tmp"},
		{"--rawfile", "x", "/etc/passwd"},
		{"--slurpfile", "x", "/etc/passwd"},
		{"--argfile", "x", "/etc/passwd"},
		{"--run-tests"},
		{"--arg", "ENV", "1"},
	}
	safeExprs := []string{".", ".id", ".items[] | .name", "{a: .a, b: $k}"}

	rapid.Check(t, func(t *rapid.T) {
		beforeN := rapid.IntRange(0, 3).Draw(t, "beforeN")
		afterN := rapid.IntRange(0, 3).Draw(t, "afterN")
		expr := rapid.SampledFrom(safeExprs).Draw(t, "expr")

		args := []string{"jq"}
		for range beforeN {
			args = append(args, rapid.SampledFrom(safeFlags).Draw(t, "beforeFlag")...)
		}
		args = append(args, expr)
		for range afterN {
			args = append(args, rapid.SampledFrom(safeFlags).Draw(t, "afterFlag")...)
		}

		if !StreamFilter(args) || !JqFilterWithExpr(args) {
			t.Fatalf("expected safe jq args to pass: %q", args)
		}

		// Adding a file operand after any arrangement must fail Tier-0 stdin filters.
		withFile := append(slices.Clone(args), "data.json")
		if StreamFilter(withFile) || JqFilterWithExpr(withFile) {
			t.Fatalf("expected file-bearing jq args to fail stdin check: %q", withFile)
		}

		// Placing a flag after `--` must fail Tier-0 stdin filters.
		afterDash := append(slices.Clone(args), "--", "-r")
		if StreamFilter(afterDash) || JqFilterWithExpr(afterDash) {
			t.Fatalf("expected post-terminator flag to fail stdin check: %q", afterDash)
		}

		// Injecting any dangerous flag before or after the filter must fail.
		bad := rapid.SampledFrom(dangerousFlags).Draw(t, "badFlag")
		withBad := append(slices.Clone(args), bad...)
		if StreamFilter(withBad) || JqFilterWithExpr(withBad) {
			t.Fatalf("expected dangerous jq flag to fail: %q", withBad)
		}
	})
}

func TestJqPostFileFlagsAndStdinDash(t *testing.T) {
	// Stdin-only jq accepts unescaped `-` in StreamFilter (even with trailing flags),
	// while JqFilterWithExpr keeps rejecting `-` as a file-prefix stage.
	for _, w := range [][]string{
		{"jq", "-r", ".name", "-"},
		{"jq", ".name", "-", "-r"},
		{"jq", ".items[]", "-", "--compact-output", "--arg", "k", "v"},
	} {
		if !StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = false, want true", w)
		}
		if JqFilterWithExpr(w) {
			t.Errorf("JqFilterWithExpr(%q) = true, want false", w)
		}
	}

	// Bare `-` without a filter expression is never a valid filter.
	for _, w := range [][]string{
		{"jq", "-"},
		{"jq", "-r", "-"},
		{"jq", "--", "-"},
		{"jq", ".name", "--", "-"},
	} {
		if StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = true, want false", w)
		}
	}

	// JqFiles extracts file operands regardless of where safe flags appear before `--`.
	fileCases := []struct {
		args      []string
		wantFiles []string
	}{
		{[]string{".items[0]", "data.json", "-r"}, []string{"data.json"}},
		{[]string{".name", "a.json", "b.json", "-c", "-S"}, []string{"a.json", "b.json"}},
		{[]string{".items[] | select(.id == $id)", "data.json", "--arg", "id", "42", "--raw-output"}, []string{"data.json"}},
		{[]string{"-r", ".name", "a.json", "-", "b.json", "--indent", "2"}, []string{"a.json", "b.json"}},
		{[]string{".name", "--", "-"}, []string{"-"}},
		{[]string{".name", "data.json", "--", "-r"}, []string{"data.json", "-r"}},
	}
	for _, tc := range fileCases {
		files, ok := JqFiles(tc.args)
		if !ok || !slices.Equal(files, tc.wantFiles) {
			t.Errorf("JqFiles(%q) = (%q, %v), want (%q, true)", tc.args, files, ok, tc.wantFiles)
		}
	}

	for _, bad := range [][]string{
		{"-r", "data.json"},
		{".name", "data.json", "-f", "script.jq"},
		{".name", "data.json", "--from-file", "script.jq"},
		{".name", "data.json", "-L", "/tmp"},
		{".name", "data.json", "--rawfile", "x", "/etc/passwd"},
		{".name", "data.json", "--slurpfile", "x", "/etc/passwd"},
		{".name", "data.json", "--argfile", "x", "/etc/passwd"},
		{".name", "data.json", "--run-tests"},
		{".name", "data.json", "--indent=2"},
		{".name", "data.json", "--arg", "ENV", "1"},
		{"env", "data.json", "-r"},
		{"-", "data.json"},
		{".name", "data.json", ""},
		{".name", "bad\x00.json"},
	} {
		if files, ok := JqFiles(bad); ok {
			t.Errorf("JqFiles(%q) = (%q, true), want false", bad, files)
		}
	}
}

func TestJqPostFileFlagPlacementProperty(t *testing.T) {
	safeFlags := [][]string{
		{"-r"},
		{"-c"},
		{"-rc"},
		{"-S"},
		{"--raw-output"},
		{"--compact-output"},
		{"--indent", "2"},
		{"--arg", "k", "v"},
		{"--argjson", "n", "1"},
	}
	dangerousFlags := [][]string{
		{"-f", "x.jq"},
		{"--from-file", "x.jq"},
		{"-L", "/tmp"},
		{"--library-path", "/tmp"},
		{"--rawfile", "x", "/etc/passwd"},
		{"--slurpfile", "x", "/etc/passwd"},
		{"--argfile", "x", "/etc/passwd"},
		{"--run-tests"},
		{"--indent=2"},
		{"--arg", "ENV", "1"},
	}
	safeExprs := []string{".", ".id", ".items[] | .name", "{a: .a, b: $k}"}

	rapid.Check(t, func(t *rapid.T) {
		beforeN := rapid.IntRange(0, 2).Draw(t, "beforeN")
		midN := rapid.IntRange(0, 2).Draw(t, "midN")
		afterN := rapid.IntRange(1, 2).Draw(t, "afterN")
		expr := rapid.SampledFrom(safeExprs).Draw(t, "expr")
		fileCount := rapid.IntRange(1, 2).Draw(t, "fileCount")
		withStdin := rapid.Bool().Draw(t, "withStdin")

		var args []string
		for range beforeN {
			args = append(args, rapid.SampledFrom(safeFlags).Draw(t, "beforeFlag")...)
		}
		args = append(args, expr)
		for range midN {
			args = append(args, rapid.SampledFrom(safeFlags).Draw(t, "midFlag")...)
		}
		wantFiles := make([]string, 0, fileCount)
		for idx := range fileCount {
			name := []string{"data.json", "extra.json"}[idx]
			args = append(args, name)
			wantFiles = append(wantFiles, name)
		}
		if withStdin {
			args = append(args, "-")
		}
		for range afterN {
			args = append(args, rapid.SampledFrom(safeFlags).Draw(t, "afterFlag")...)
		}

		files, ok := JqFiles(args)
		if !ok || !slices.Equal(files, wantFiles) {
			t.Fatalf("JqFiles(%q) = (%q, %v), want (%q, true)", args, files, ok, wantFiles)
		}
		// Any file-bearing invocation stays rejected on Tier-0 stdin StreamFilter.
		if StreamFilter(append([]string{"jq"}, args...)) {
			t.Fatalf("StreamFilter accepted file-bearing jq args: %q", args)
		}
		// Appending any dangerous flag after files must fail.
		bad := rapid.SampledFrom(dangerousFlags).Draw(t, "badFlag")
		if _, ok := JqFiles(append(slices.Clone(args), bad...)); ok {
			t.Fatalf("JqFiles accepted unsafe trailing flag %q in %q", bad, args)
		}
	})
}

func TestGitHubAPIFieldSafetyProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		key := rapid.StringMatching(`[a-zA-Z][a-zA-Z0-9_\[\]-]{0,12}`).Draw(t, "key")
		val := rapid.StringMatching(`[a-zA-Z0-9._:@/-]{0,20}`).Draw(t, "val")
		method := rapid.SampledFrom([]string{"GET", "get", "HEAD", "head"}).Draw(t, "method")
		flag := rapid.SampledFrom([]string{"-F", "--field"}).Draw(t, "flag")

		args := []string{"api", "-X", method, "repos/o/r/issues", flag, key + "=" + val}
		got := GitHubQuery(args)
		want := !strings.HasPrefix(strings.TrimSpace(val), "@")
		if got != want {
			t.Fatalf("GitHubQuery(%q) = %v, want %v", args, got, want)
		}

		// Without explicit GET/HEAD, -F/--field must always be refused (implicit POST).
		noMethod := []string{"api", "repos/o/r/issues", flag, key + "=" + val}
		if GitHubQuery(noMethod) {
			t.Fatalf("GitHubQuery(%q) = true without explicit GET/HEAD, want false", noMethod)
		}
	})
}
