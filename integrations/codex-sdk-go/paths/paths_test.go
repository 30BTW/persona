package paths

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestRolloutIDMatchesCanonicalVectors(t *testing.T) {
	cases := []struct {
		path string
		want string
	}{
		{"/h/.codex/sessions/2026/01/02/rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl", "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"},
		{"/h/.codex/archived_sessions/rollout-2026-01-02T03-04-05-0199A1B2-C3D4-7E5F-8A9B-0C1D2E3F4A5B.jsonl", "0199A1B2-C3D4-7E5F-8A9B-0C1D2E3F4A5B"},
		{"/h/.codex/archived_sessions/rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl.zst", "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"},
		{`C:\Users\u\.codex\sessions\2026\01\02\rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl`, "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"},
		{"0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl", "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"},
		{"rollout-time-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b_11111111-2222-3333-4444-555555555555.jsonl", "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"},
		{"rollout-time-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b_11111111-2222-3333-4444-555555555555_aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee.jsonl", "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"},
		{"/h/rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl.tmp", ""},
		{"/h/rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5.jsonl", ""},
		{"/h/rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5g.jsonl", ""},
		{"/h/rollout-2026-01-02T03-04-05-0199a1b2_c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl", ""},
		{"/h/rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b0-c1d2e3f4a5b.jsonl", ""},
		{"/h/rollout-2026-01-02T03-04-05-plain.jsonl", ""},
		{".jsonl", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := RolloutID(tc.path); got != tc.want {
			t.Errorf("RolloutID(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

func TestIsUUID(t *testing.T) {
	if !IsUUID("0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b") {
		t.Error("lowercase uuid should pass")
	}
	if !IsUUID("0199A1B2-C3D4-7E5F-8A9B-0C1D2E3F4A5B") {
		t.Error("uppercase uuid should pass")
	}
	for _, bad := range []string{"", "short", "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5", "0199a1b2_c3d4-7e5f-8a9b-0c1d2e3f4a5b"} {
		if IsUUID(bad) {
			t.Errorf("IsUUID(%q) should be false", bad)
		}
	}
}

func TestBrandHomeEnvOverride(t *testing.T) {
	t.Setenv("CODEX_HOME", "/custom/codex")
	if got := Codex.Home(); got != "/custom/codex" {
		t.Fatalf("Codex.Home = %q", got)
	}
	t.Setenv("TRAE_HOME", "~/trae-home")
	home, _ := os.UserHomeDir()
	if got := Trae.Home(); got != filepath.Join(home, "trae-home") {
		t.Fatalf("Trae.Home = %q, want %q", got, filepath.Join(home, "trae-home"))
	}
}

func TestBrandHomeDefaultLayout(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	t.Setenv("HOME", "/fakehome")
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", `C:\fakehome`)
	}
	got := Codex.Home()
	want := filepath.Join("/fakehome", ".codex")
	if got != want {
		t.Fatalf("Codex.Home = %q want %q", got, want)
	}
}

func TestHomeFromConfiguredWins(t *testing.T) {
	t.Setenv("CODEX_HOME", "/env/wins")
	if got := Codex.HomeFrom("/configured"); got != "/configured" {
		t.Fatalf("configured = %q", got)
	}
	if got := Codex.HomeFrom("  "); got != "/env/wins" {
		t.Fatalf("empty config should fall back to env, got %q", got)
	}
}

func TestFindRolloutsScansSessionsAndArchived(t *testing.T) {
	root := t.TempDir()
	day := filepath.Join(root, "sessions", "2026", "01", "02")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	files := []string{
		filepath.Join(day, "rollout-2026-01-02T03-04-05-11111111-2222-3333-4444-555555555555.jsonl"),
		filepath.Join(day, "rollout-2026-01-02T03-05-00-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee.jsonl"),
	}
	arch := filepath.Join(root, "archived_sessions")
	if err := os.MkdirAll(arch, 0o755); err != nil {
		t.Fatal(err)
	}
	files = append(files, filepath.Join(arch, "rollout-2026-01-01T00-00-00-99999999-8888-7777-6666-555555555555.jsonl"))
	for _, f := range files {
		if err := os.WriteFile(f, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A non-rollout file must be ignored.
	if err := os.WriteFile(filepath.Join(day, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := FindRollouts(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("found %d rollouts: %v", len(got), got)
	}
	// Sorted and deduped; IDs extract.
	ids := map[string]bool{}
	for _, p := range got {
		ids[RolloutID(p)] = true
	}
	for _, want := range []string{
		"11111111-2222-3333-4444-555555555555",
		"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		"99999999-8888-7777-6666-555555555555",
	} {
		if !ids[want] {
			t.Errorf("missing id %s in %v", want, got)
		}
	}
}

func TestPathHelpersAndWindowsPrefix(t *testing.T) {
	h := "/home/u/.codex"
	if HistoryFile(h) != filepath.Join(h, "history.jsonl") {
		t.Fatal("history file path")
	}
	if SessionIndexFile(h) != filepath.Join(h, "session_index.jsonl") {
		t.Fatal("session index path")
	}
	if !strings.Contains(DayGlob(h), filepath.Join("sessions", "*", "*", "*")) {
		t.Fatalf("day glob = %q", DayGlob(h))
	}

	cases := map[string]string{
		`\\?\C:\Users\u\.codex\sessions\a.jsonl`: `C:\Users\u\.codex\sessions\a.jsonl`,
		`//?/C:/Users/u/.codex/sessions/a.jsonl`: `C:/Users/u/.codex/sessions/a.jsonl`,
		`\\?\UNC\server\share\f.jsonl`:           `\\server\share\f.jsonl`,
		`//?/UNC/server/share/f.jsonl`:           `//server/share/f.jsonl`,
		"/plain/path.jsonl":                      "/plain/path.jsonl",
	}
	for in, want := range cases {
		if got := StripWinExtendedPath(in); got != want {
			t.Errorf("StripWinExtendedPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSlashRoundTrip(t *testing.T) {
	p := filepath.Join("a", "b", "c.jsonl")
	s := ToSlash(p)
	if strings.Contains(s, string(os.PathSeparator)) && runtime.GOOS != "windows" {
		// On POSIX separator is '/', ToSlash is identity.
	}
	if FromSlash(s) != p {
		t.Fatalf("round trip %q -> %q -> %q", p, s, FromSlash(s))
	}
}

func TestFindRolloutsHandlesGlobMetacharactersInHome(t *testing.T) {
	base := t.TempDir()
	for _, dirName := range []string{"work[1]", "unclosed[bracket", "star*q?"} {
		if runtime.GOOS == "windows" && strings.ContainsAny(dirName, "*?") {
			continue
		}
		t.Run(dirName, func(t *testing.T) {
			home := filepath.Join(base, dirName)
			day := filepath.Join(home, "sessions", "2026", "04", "05")
			if err := os.MkdirAll(day, 0o755); err != nil {
				t.Fatal(err)
			}
			f1 := filepath.Join(day, "rollout-2026-04-05T01-02-03-11111111-2222-3333-4444-555555555555.jsonl")
			if err := os.WriteFile(f1, []byte("{}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			arch := filepath.Join(home, "archived_sessions")
			if err := os.MkdirAll(arch, 0o755); err != nil {
				t.Fatal(err)
			}
			f2 := filepath.Join(arch, "rollout-2026-04-01T00-00-00-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee.jsonl")
			if err := os.WriteFile(f2, []byte("{}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			// A directory matching the pattern must not be returned as a rollout file.
			if err := os.MkdirAll(filepath.Join(day, "rollout-dir.jsonl"), 0o755); err != nil {
				t.Fatal(err)
			}

			got, err := FindRollouts(home)
			if err != nil {
				t.Fatalf("FindRollouts(%q): %v", home, err)
			}
			if len(got) != 2 || got[0] != f2 || got[1] != f1 {
				t.Fatalf("FindRollouts(%q) = %v, want [%s, %s]", home, got, f2, f1)
			}
		})
	}

	got, err := FindRollouts("")
	if err != nil || len(got) != 0 {
		t.Fatalf("FindRollouts(\"\") = %v, %v; want nil, nil", got, err)
	}
}

func TestNormalizeRootEmptyReturnsEmpty(t *testing.T) {
	for _, in := range []string{"", "   ", "\t\n"} {
		if got := NormalizeRoot(in); got != "" {
			t.Fatalf("NormalizeRoot(%q) = %q, want empty string", in, got)
		}
	}
}

func TestRolloutIDEnforcesBasenameAndDelimiterBoundary(t *testing.T) {
	cases := []struct {
		path string
		want string
	}{
		{"/h/rollout-2026-01-02T03-04-05-deadbeef0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl", ""},
		{"prefix0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl", ""},
		{"rollout-time-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b_bad_11111111-2222-3333-4444-555555555555.jsonl", ""},
		{"0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b_11111111-2222-3333-4444-555555555555.jsonl", "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"},
		{"/tmp/dir-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b/not-a-uuid.jsonl", ""},
	}
	for _, tc := range cases {
		if got := RolloutID(tc.path); got != tc.want {
			t.Errorf("RolloutID(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

func TestStripWinExtendedPathNormalizesForwardUNCBackslashes(t *testing.T) {
	got := StripWinExtendedPath(`//?/UNC/server\share\dir\f.jsonl`)
	want := `//server/share/dir/f.jsonl`
	if got != want {
		t.Fatalf("StripWinExtendedPath forward UNC = %q, want %q", got, want)
	}
}

func TestFindRolloutsFollowsSymlinkedRolloutFileAndDayDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks require elevated privileges on Windows")
	}
	root := t.TempDir()
	targetDir := filepath.Join(root, "real-day")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	targetFile := filepath.Join(targetDir, "rollout-2026-04-05T01-02-03-11111111-2222-3333-4444-555555555555.jsonl")
	if err := os.WriteFile(targetFile, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home[sym]")
	monthDir := filepath.Join(home, "sessions", "2026", "04")
	if err := os.MkdirAll(monthDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkDay := filepath.Join(monthDir, "05")
	if err := os.Symlink(targetDir, linkDay); err != nil {
		t.Fatal(err)
	}
	// Symlink to a directory inside archived_sessions must be skipped.
	arch := filepath.Join(home, "archived_sessions")
	if err := os.MkdirAll(arch, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetDir, filepath.Join(arch, "rollout-linkdir.jsonl")); err != nil {
		t.Fatal(err)
	}

	got, err := FindRollouts(home)
	if err != nil {
		t.Fatalf("FindRollouts: %v", err)
	}
	want := filepath.Join(linkDay, filepath.Base(targetFile))
	if len(got) != 1 || got[0] != want {
		t.Fatalf("FindRollouts = %v, want [%s]", got, want)
	}
}

func TestFindRolloutsPreservesTrailingSpaceHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("trailing spaces in directory names are stripped on Windows")
	}
	base := t.TempDir()
	trimmedHome := filepath.Join(base, "home")
	spacedHome := filepath.Join(base, "home ")
	trimmedDay := filepath.Join(trimmedHome, "sessions", "2026", "04", "05")
	spacedDay := filepath.Join(spacedHome, "sessions", "2026", "04", "05")
	if err := os.MkdirAll(trimmedDay, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(spacedDay, 0o755); err != nil {
		t.Fatal(err)
	}
	fTrimmed := filepath.Join(trimmedDay, "rollout-2026-04-05T01-02-03-11111111-2222-3333-4444-555555555555.jsonl")
	fSpaced := filepath.Join(spacedDay, "rollout-2026-04-05T01-02-03-22222222-3333-4444-5555-666666666666.jsonl")
	if err := os.WriteFile(fTrimmed, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fSpaced, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := FindRollouts(spacedHome)
	if err != nil {
		t.Fatalf("FindRollouts(%q): %v", spacedHome, err)
	}
	if len(got) != 1 || got[0] != fSpaced {
		t.Fatalf("FindRollouts(%q) = %v, want [%s]", spacedHome, got, fSpaced)
	}
}

func TestRolloutIDRapid(t *testing.T) {
	uuidGen := rapid.StringMatching(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	rapid.Check(t, func(t *rapid.T) {
		root := uuidGen.Draw(t, "root")
		forks := rapid.SliceOfN(uuidGen, 0, 3).Draw(t, "forks")
		ext := ".jsonl"
		if rapid.Bool().Draw(t, "zst") {
			ext = ".jsonl.zst"
		}
		dir := rapid.SampledFrom([]string{"", "/h/sessions/2026/01/02/", `C:\Users\u\.codex\`}).Draw(t, "dir")
		name := root
		for _, f := range forks {
			name += "_" + f
		}
		prefixKind := rapid.IntRange(0, 3).Draw(t, "prefixKind")
		switch prefixKind {
		case 0: // bare uuid chain
			if got := RolloutID(dir + name + ext); got != root {
				t.Fatalf("bare %q -> %q, want %q", dir+name+ext, got, root)
			}
		case 1: // canonical rollout-<ts>-<uuid>
			p := dir + "rollout-2026-04-05T01-02-03-" + name + ext
			if got := RolloutID(p); got != root {
				t.Fatalf("canonical %q -> %q, want %q", p, got, root)
			}
		case 2: // glued alphanumeric prefix must be rejected
			glue := rapid.StringMatching(`[0-9a-zA-Z]{1,6}`).Draw(t, "glue")
			p := dir + "rollout-2026-04-05-" + glue + name + ext
			if got := RolloutID(p); got != "" {
				t.Fatalf("glued %q -> %q, want empty", p, got)
			}
		case 3: // non-UUID fork segment before trailing UUID must be rejected
			p := dir + "rollout-2026-04-05-" + root + "_bad_" + uuidGen.Draw(t, "tail") + ext
			if got := RolloutID(p); got != "" {
				t.Fatalf("broken fork %q -> %q, want empty", p, got)
			}
		}
	})
}
