package secgate

import (
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func TestCheckJQFDFalsePositives(t *testing.T) {
	allowNonSecret := func(arg, _ string, _ bool) bool {
		return arg != ".env" && arg != "secret"
	}
	disallowEnv := func(filter string) bool {
		return filter == "env" || filter == "$ENV"
	}
	resolveDir := func(val, base string) (string, bool) {
		if val == "sub" {
			return base + "/sub", true
		}
		return "", false
	}

	t.Run("piped bare jq without explicit filter", func(t *testing.T) {
		allowedPiped := [][]string{
			nil,
			{"-S"},
			{"-c", "-S"},
			{"--compact-output", "--sort-keys"},
			{"--unbuffered", "--indent", "2"},
			{"--stream-errors"},
			{"--stream-errors", "."},
			{"--"},
			{"--rawfile", "data", "a.txt"},
		}
		for _, args := range allowedPiped {
			if !CheckJQ(args, "/work", true, disallowEnv, allowNonSecret) {
				t.Errorf("CheckJQ(%q, pipedIn=true) = false, want true", args)
			}
		}
		// Unpiped filterless jq remains refused.
		for _, args := range [][]string{nil, {"-S"}, {"--"}} {
			if CheckJQ(args, "/work", false, disallowEnv, allowNonSecret) {
				t.Errorf("CheckJQ(%q, pipedIn=false) = true, want false", args)
			}
		}
		// Secret files and env filters remain refused even when piped.
		refusedPiped := [][]string{
			{"--rawfile", "s", ".env"},
			{"--slurpfile", "s", "secret"},
			{"--argfile", "s", ".env"},
			{"env"},
			{"--", ".", ".env"},
			{"--stream-errors=1", "."},
			{"--stream-errors", "env"},
			{"--stream-errors", ".", ".env"},
			{"-f", "script.jq"},
			{"--from-file", "script.jq"},
		}
		for _, args := range refusedPiped {
			if CheckJQ(args, "/work", true, disallowEnv, allowNonSecret) {
				t.Errorf("CheckJQ(%q, pipedIn=true) = true, want false", args)
			}
		}
		if !CheckJQ([]string{"--stream-errors", ".name", "data.json"}, "/work", false, disallowEnv, allowNonSecret) {
			t.Error(`CheckJQ(["--stream-errors", ".name", "data.json"], pipedIn=false) = false, want true`)
		}
	})

	t.Run("post-filter and post-file jq boolean flags and --", func(t *testing.T) {
		allowed := [][]string{
			{".items", "-r"},
			{".items", "data.json", "-r"},
			{".items", "data.json", "-c", "-S"},
			{".items", "data.json", "--raw-output", "--compact-output", "--sort-keys"},
			{"--indent", "2", ".items", "--raw-output", "data.json", "-c"},
			{"--arg", "k", "v", ".items", "data.json", "-r"},
			{"--rawfile", "extra", "a.txt", ".items", "data.json", "-r"},
			{".items", "-", "-r"},
			{".items", "--", "-dash.json"},
			{".items", "data.json", "--", "-other.json"},
		}
		for _, args := range allowed {
			if !CheckJQ(args, "/work", false, disallowEnv, allowNonSecret) {
				t.Errorf("CheckJQ(%q, pipedIn=false) = false, want true", args)
			}
		}

		// Dangerous flags, post-operand value-taking flags, secret paths, and disallowed filters remain refused.
		refused := [][]string{
			{".items", "data.json", "-f", "script.jq"},
			{".items", "data.json", "--from-file", "script.jq"},
			{".items", "data.json", "-L", "/lib"},
			{".items", "data.json", "--library-path", "/lib"},
			{".items", "data.json", "--indent", "2"},
			{".items", "data.json", "--arg", "k", "v"},
			{".items", "data.json", "--argjson", "n", "1"},
			{".items", "data.json", "--rawfile", "s", "a.txt"},
			{".items", "data.json", "--slurpfile", "s", "a.txt"},
			{".items", "data.json", "--argfile", "s", "a.txt"},
			{".items", ".env", "-r"},
			{".items", "--", ".env"},
			{"env", "data.json", "-r"},
			{"$ENV", "-r"},
			{".items", "data.json", "--raw-output=1"},
			{".items", "data.json", "--unknown-flag"},
		}
		for _, args := range refused {
			if CheckJQ(args, "/work", true, disallowEnv, allowNonSecret) {
				t.Errorf("CheckJQ(%q, pipedIn=true) = true, want false", args)
			}
		}

		// After `--`, `-` is treated as a literal file path rather than stdin.
		var checked []string
		recordAllow := func(arg, _ string, _ bool) bool {
			checked = append(checked, arg)
			return arg != "-"
		}
		if CheckJQ([]string{".items", "--", "-"}, "/work", false, disallowEnv, recordAllow) {
			t.Error(`CheckJQ([".items", "--", "-"]) = true, want false when literal "-" path is disallowed`)
		}
		if !slices.Equal(checked, []string{"-"}) {
			t.Errorf("checked paths for -- - = %q, want [\"-\"]", checked)
		}
	})

	t.Run("fd read-only flags", func(t *testing.T) {
		allowed := [][]string{
			{"--regex", "^foo", "src"},
			{"--strip-cwd-prefix", "foo"},
			{"--strip-cwd-prefix=auto", "foo"},
			{"--strip-cwd-prefix=always", "foo"},
			{"--strip-cwd-prefix=never", "foo"},
			{"--ignore-contain", ".nobackup", "foo", "src"},
			{"--ignore-contain=.git", "foo", "src"},
			{"--max-buffer-time", "100", "foo", "src"},
			{"--max-buffer-time=100", "foo", "src"},
			{"--base-directory", "sub", "--regex", "--strip-cwd-prefix=always", "foo"},
		}
		for _, args := range allowed {
			if !CheckFD(args, "/work", allowNonSecret, resolveDir) {
				t.Errorf("CheckFD(%q) = false, want true", args)
			}
		}
		refused := [][]string{
			{"--regex=1", "foo"},
			{"--strip-cwd-prefix=bogus", "foo"},
			{"--strip-cwd-prefix=", "foo"},
			{"--ignore-contain"},
			{"--ignore-contain=", "foo"},
			{"--max-buffer-time"},
			{"--max-buffer-time=", "foo"},
			{"--regex", "foo", ".env"},
			{"--exec", "cat"},
			{"-x", "cat"},
			{"-X", "cat"},
		}
		for _, args := range refused {
			if CheckFD(args, "/work", allowNonSecret, resolveDir) {
				t.Errorf("CheckFD(%q) = true, want false", args)
			}
		}
	})
}

func TestCheckJQInterleavedFlagsRapid(t *testing.T) {
	safeBoolFlags := []string{"-r", "-c", "-S", "-M", "-e", "-j", "--raw-output", "--compact-output", "--sort-keys", "--unbuffered", "--stream-errors"}
	safeFiles := []string{"a.json", "b.json", "dir/c.json"}
	badFlags := [][]string{{"-f", "x.jq"}, {"--from-file", "x.jq"}, {"-L", "/tmp"}, {"--library-path", "/tmp"}, {"--run-tests"}}

	allowSafe := func(arg, _ string, _ bool) bool {
		return arg != ".env" && arg != "secret.json"
	}
	disallowEnv := func(filter string) bool {
		return filter == "env" || filter == "$ENV"
	}

	rapid.Check(t, func(rt *rapid.T) {
		preFlags := rapid.SliceOfN(rapid.SampledFrom(safeBoolFlags), 0, 3).Draw(rt, "preFlags")
		midFlags := rapid.SliceOfN(rapid.SampledFrom(safeBoolFlags), 0, 3).Draw(rt, "midFlags")
		postFlags := rapid.SliceOfN(rapid.SampledFrom(safeBoolFlags), 0, 3).Draw(rt, "postFlags")
		files := rapid.SliceOfN(rapid.SampledFrom(safeFiles), 0, 2).Draw(rt, "files")
		addPreArg := rapid.Bool().Draw(rt, "addPreArg")

		var prefix []string
		if addPreArg {
			prefix = []string{"--arg", "k", "v"}
		}
		tail := make([]string, 0, len(preFlags)+1+len(midFlags)+len(files)+len(postFlags))
		tail = append(tail, preFlags...)
		tail = append(tail, ".items[]")
		tail = append(tail, midFlags...)
		tail = append(tail, files...)
		tail = append(tail, postFlags...)
		args := slices.Concat(prefix, tail)
		if !CheckJQ(args, "/work", false, disallowEnv, allowSafe) {
			rt.Fatalf("expected safe interleaved jq args to pass: %q", args)
		}

		// Injecting a dangerous flag anywhere outside --arg's value pair must always fail closed.
		bad := rapid.SampledFrom(badFlags).Draw(rt, "badFlag")
		pos := rapid.IntRange(0, len(tail)).Draw(rt, "badPos")
		withBad := slices.Concat(prefix, tail[:pos], bad, tail[pos:])
		if CheckJQ(withBad, "/work", true, disallowEnv, allowSafe) {
			rt.Fatalf("expected jq args with dangerous flag %q to fail: %q", bad, withBad)
		}

		// Injecting a post-operand valued flag or a secret path must always fail closed.
		secretOrPostVal := rapid.SampledFrom([][]string{
			{".env"},
			{"--", "secret.json"},
			{"--arg", "x", ".env"},
			{"--indent", "2"},
			{"--rawfile", "x", ".env"},
		}).Draw(rt, "secretOrPostVal")
		withRefused := slices.Concat(args, secretOrPostVal)
		if CheckJQ(withRefused, "/work", true, disallowEnv, allowSafe) {
			rt.Fatalf("expected jq args with refused trailing %q to fail: %q", secretOrPostVal, withRefused)
		}
	})
}
