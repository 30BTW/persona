package localpath

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
)

func linkedHome(t *testing.T) (home, real string) {
	t.Helper()
	base := t.TempDir()
	real = filepath.Join(base, "data", "home", "u")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "home"), 0o700); err != nil {
		t.Fatal(err)
	}
	home = filepath.Join(base, "home", "u")
	if err := os.Symlink(real, home); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	return home, resolved
}

func writeProgramFile(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestHomeSpellingAndAgentProgram(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "data", "home", "u")
	if err := os.MkdirAll(filepath.Join(real, ".persona", "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home", "u")
	if err := os.MkdirAll(filepath.Dir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, home); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(real, ".persona", "bin", "personad")
	if err := os.WriteFile(exe, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, ".persona", "bin", "personad")
	if got := HomeSpelling(exe, home); got != want {
		t.Fatalf("HomeSpelling = %q, want %q", got, want)
	}
	if got := AgentProgram(exe, home, filepath.Join(home, ".persona")); got != want {
		t.Fatalf("AgentProgram = %q, want %q", got, want)
	}
}

// node.info's home_real (#8095): the home with its links followed when that is another path, else nothing.
func TestRealHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(base, "data", "home", "me")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "home-me")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	for home, want := range map[string]string{link: real, link + "/": real, real: "", "": "", "relative/home": "",
		filepath.Join(base, "missing"): ""} {
		if got := RealHome(home); got != want {
			t.Errorf("realHome(%q) = %q, want %q", home, got, want)
		}
	}
}

// The node's program installed under the legacy data directory, ~/.persona an alias of it, on a linked home: the
// resolved file is R/<legacy name>/bin/personad, which a terminal that sees only H cannot run; the data directory's
// spelling of the same file is handed out.
func TestAgentProgramPrefersDataDirSpellingOfSameFile(t *testing.T) {
	home, real := linkedHome(t)
	exe := writeProgramFile(t, filepath.Join(real, compat.StateDir, "bin", "personad"))
	if err := os.Symlink(compat.StateDir, filepath.Join(real, ".persona")); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".persona")
	if got, want := AgentProgram(exe, home, dir), filepath.Join(dir, "bin", "personad"); got != want {
		t.Fatalf("agentProgram = %q, want %q", got, want)
	}
}

// Without a same file in the data directory, the home's spelling of the program; a program outside the home, a home
// that is no link and a missing program stay as they are.
func TestAgentProgramFallsBackToHomeSpellingThenExe(t *testing.T) {
	home, real := linkedHome(t)
	dir := filepath.Join(home, ".persona")
	writeProgramFile(t, filepath.Join(real, ".persona", "bin", "personad"))
	exe := writeProgramFile(t, filepath.Join(real, ".local", "bin", "personad"))
	if got, want := AgentProgram(exe, home, dir), filepath.Join(home, ".local", "bin", "personad"); got != want {
		t.Fatalf("home spelling: %q, want %q", got, want)
	}
	outside := writeProgramFile(t, filepath.Join(t.TempDir(), "personad"))
	if got := AgentProgram(outside, home, dir); got != outside {
		t.Fatalf("a program outside the home moved: %q", got)
	}
	plain := t.TempDir()
	plainExe := writeProgramFile(t, filepath.Join(plain, "bin", "personad"))
	if RealHome(plain) == "" {
		if got := AgentProgram(plainExe, plain, filepath.Join(plain, ".persona")); got != plainExe {
			t.Fatalf("a home that is no link changed the spelling: %q", got)
		}
	}
	missing := filepath.Join(real, "gone", "personad")
	if got := AgentProgram(missing, home, dir); got != missing {
		t.Fatalf("a missing program changed: %q", got)
	}
	if got := AgentProgram(exe, "", ""); got != exe {
		t.Fatalf("no home: %q", got)
	}
}
