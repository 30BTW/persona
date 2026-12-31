package identity

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func realTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", dir, err)
	}
	return real
}

func TestResolveWorkDirUnsetMatchesDataDir(t *testing.T) {
	home := realTempDir(t)
	// Ensure PERSONA_WORK_DIR is absent.
	if orig, ok := LookupEnv(WorkDirEnv); ok {
		current, legacy := WorkDirEnv, "JARVIS_WORK_DIR"
		_ = os.Unsetenv(current)
		_ = os.Unsetenv(legacy)
		t.Cleanup(func() {
			if orig != "" {
				_ = os.Setenv(current, orig)
			}
		})
	} else {
		_ = os.Unsetenv(WorkDirEnv)
		_ = os.Unsetenv("JARVIS_WORK_DIR")
	}
	dir, configured, err := ResolveWorkDir(home)
	if err != nil {
		t.Fatalf("ResolveWorkDir unset: %v", err)
	}
	if configured {
		t.Fatalf("expected configured=false when unset, got true (%q)", dir)
	}
	if want := DataDir(home); dir != want {
		t.Fatalf("dir=%q, want %q", dir, want)
	}
}

func TestResolveWorkDirValidAndRejectsInvalid(t *testing.T) {
	home := realTempDir(t)
	work := filepath.Join(realTempDir(t), "persona-work")
	t.Setenv(WorkDirEnv, work)

	dir, configured, err := ResolveWorkDir(home)
	if err != nil {
		t.Fatalf("valid non-existent work dir rejected: %v", err)
	}
	if !configured || dir != filepath.Clean(work) {
		t.Fatalf("got (%q, %v), want (%q, true)", dir, configured, filepath.Clean(work))
	}

	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if dir, configured, err = ResolveWorkDir(home); err != nil || !configured || dir != filepath.Clean(work) {
		t.Fatalf("valid existing work dir: got (%q, %v, %v)", dir, configured, err)
	}

	// NUL byte cannot be stored in Windows process env; test validator directly.
	if _, err := ValidateWorkDirPath("work\x00dir", home, DataDir(home)); !errors.Is(err, ErrWorkDirInvalid) {
		t.Errorf("NUL byte path: got err=%v, want ErrWorkDirInvalid", err)
	}
	// Empty, whitespace, leading/trailing spaces, relative, traversal, home, and state dir must fail closed.
	for _, bad := range []string{
		"",
		"   ",
		" " + work,
		work + " ",
		"relative/work",
		"./work",
		home,
		filepath.Join(home, ".persona"),
		filepath.Join(home, ".persona", "scratch"),
		filepath.Join(home, ".jarvis"),
		filepath.Join(home, ".jarvis", "work"),
		filepath.Dir(home),
	} {
		t.Setenv(WorkDirEnv, bad)
		if _, _, err := ResolveWorkDir(home); !errors.Is(err, ErrWorkDirInvalid) {
			t.Errorf("PERSONA_WORK_DIR=%q: got err=%v, want ErrWorkDirInvalid", bad, err)
		}
	}
}

func TestResolveWorkDirRejectsSymlinkAndJunction(t *testing.T) {
	home := realTempDir(t)
	realDir := filepath.Join(realTempDir(t), "real-work")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(realTempDir(t), "link-work")
	if err := os.Symlink(realDir, linkPath); err == nil {
		t.Setenv(WorkDirEnv, linkPath)
		if _, _, err := ResolveWorkDir(home); !errors.Is(err, ErrWorkDirInvalid) {
			t.Errorf("symlink work dir accepted: err=%v", err)
		}
		nested := filepath.Join(linkPath, "nested")
		t.Setenv(WorkDirEnv, nested)
		if _, _, err := ResolveWorkDir(home); !errors.Is(err, ErrWorkDirInvalid) {
			t.Errorf("nested under symlink accepted: err=%v", err)
		}
	} else if runtime.GOOS != "windows" {
		t.Fatalf("symlink failed: %v", err)
	}

	if runtime.GOOS == "windows" {
		junction := filepath.Join(realTempDir(t), "junction-work")
		out, err := exec.Command("cmd", "/c", "mklink", "/J", junction, realDir).CombinedOutput()
		if err != nil {
			t.Fatalf("mklink /J failed: %v: %s", err, out)
		}
		t.Cleanup(func() { _ = os.Remove(junction) })
		t.Setenv(WorkDirEnv, junction)
		if _, _, err := ResolveWorkDir(home); !errors.Is(err, ErrWorkDirInvalid) {
			t.Errorf("NTFS junction work dir accepted: err=%v", err)
		}
		t.Setenv(WorkDirEnv, filepath.Join(junction, "sub"))
		if _, _, err := ResolveWorkDir(home); !errors.Is(err, ErrWorkDirInvalid) {
			t.Errorf("nested under NTFS junction accepted: err=%v", err)
		}
	}
}

func TestValidateWorkDirPathCrossPlatformRules(t *testing.T) {
	winEnv := func(k string) string {
		switch k {
		case "SystemRoot", "WINDIR":
			return `C:\Windows`
		case "ProgramFiles":
			return `C:\Program Files`
		case "ProgramFiles(x86)":
			return `C:\Program Files (x86)`
		case "ProgramData":
			return `C:\ProgramData`
		default:
			return ""
		}
	}
	winOK := []struct{ in, want string }{
		{`D:\persona-work`, `D:\persona-work`},
		{`d:/persona-work/sub/`, `D:\persona-work\sub`},
		{`\\fileserver\share\persona-work`, `\\fileserver\share\persona-work`},
	}
	for _, tc := range winOK {
		got, err := validateWorkDirPathForOS("windows", tc.in, `C:\Users\alice`, `C:\Users\alice\.persona`, winEnv, nil)
		if err != nil || got != tc.want {
			t.Errorf("windows valid %q: got (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}
	winBad := []string{
		"",
		"   ",
		`relative\work`,
		`C:relative`,
		`\rooted\work`,
		`C:\`,
		`D:\`,
		`\\fileserver\share`,
		`\\fileserver\share\`,
		`\\?\C:\persona-work`,
		`\\?\Volume{12345678-1234-1234-1234-1234567890ab}\work`,
		`\\.\pipe\work`,
		`D:\work\..\other`,
		`D:\work.`,
		`D:\work `,
		`D:\pw:ads`,
		`D:\work\stream:hidden`,
		`D:\CON`,
		`D:\con.txt`,
		`D:\PRN`,
		`D:\AUX`,
		`D:\NUL.json`,
		`D:\COM1`,
		`D:\LPT9`,
		`D:\PROGRA~1\persona`,
		`C:\WINDOW~1\work`,
		`C:\Windows\persona`,
		`c:\windows\temp`,
		`C:\Program Files\persona`,
		`C:\Program Files (x86)\persona`,
		`C:\ProgramData\persona`,
		`C:\Users\alice`,
		`C:\Users\alice\.persona`,
		`C:\Users\alice\.persona\work`,
		`C:\Users\alice\.jarvis\work`,
		`C:\Users`,
	}
	for _, bad := range winBad {
		if _, err := validateWorkDirPathForOS("windows", bad, `C:\Users\alice`, `C:\Users\alice\.persona`, winEnv, nil); !errors.Is(err, ErrWorkDirInvalid) {
			t.Errorf("windows invalid %q: got err=%v, want ErrWorkDirInvalid", bad, err)
		}
	}

	// macOS APFS case-insensitive overlap check (P2 #1).
	for _, bad := range []string{"/Users/Alice", "/Users/Alice/.Persona", "/Users/Alice/.Persona/sub"} {
		if _, err := validateWorkDirPathForOS("darwin", bad, "/Users/alice", "/Users/alice/.persona", nil, nil); !errors.Is(err, ErrWorkDirInvalid) {
			t.Errorf("darwin case-alias overlap %q: got err=%v, want ErrWorkDirInvalid", bad, err)
		}
	}

	// Symlinked state/home alias overlap check (P2 #2).
	aliasResolve := func(p string) string {
		if p == "/home/alice/.persona" {
			return "/mnt/state"
		}
		if p == "/home/alice" {
			return "/mnt/home"
		}
		return p
	}
	for _, bad := range []string{"/mnt/state", "/mnt/state/work", "/mnt/home", "/mnt"} {
		if _, err := validateWorkDirPathForOS("linux", bad, "/home/alice", "/home/alice/.persona", nil, aliasResolve); !errors.Is(err, ErrWorkDirInvalid) {
			t.Errorf("symlinked state/home overlap %q: got err=%v, want ErrWorkDirInvalid", bad, err)
		}
	}

	posixOK := []struct{ in, want string }{
		{"/mnt/data/persona-work", "/mnt/data/persona-work"},
		{"/opt/persona-work/", "/opt/persona-work"},
		{"/var/folders/ab/cd/persona-work", "/var/folders/ab/cd/persona-work"},
	}
	for _, tc := range posixOK {
		got, err := validateWorkDirPathForOS("linux", tc.in, "/home/alice", "/home/alice/.persona", nil, nil)
		if err != nil || got != tc.want {
			t.Errorf("posix valid %q: got (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}
	posixBad := []string{
		"",
		"   ",
		"relative/work",
		"/",
		"/etc/persona",
		"/usr/local/work",
		"/var",
		"/var/log/work",
		"/var/lib/work",
		"/private/etc/work",
		"/System/work",
		"/Library/work",
		"/mnt/../etc",
		"/home/alice",
		"/home/alice/.persona",
		"/home/alice/.persona/work",
		"/home/alice/.jarvis/work",
		"/home",
	}
	for _, bad := range posixBad {
		if _, err := validateWorkDirPathForOS("linux", bad, "/home/alice", "/home/alice/.persona", nil, nil); !errors.Is(err, ErrWorkDirInvalid) {
			t.Errorf("posix invalid %q: got err=%v, want ErrWorkDirInvalid", bad, err)
		}
	}

	// UNC detection for remote setting validation.
	for _, unc := range []string{`\\fileserver\share\work`, `//fileserver/share/work`} {
		if !IsUNCWorkDirPath(unc) {
			t.Errorf("IsUNCWorkDirPath(%q) = false, want true", unc)
		}
	}
	for _, local := range []string{`D:\persona-work`, `/mnt/data/work`, `\\?\C:\work`} {
		if IsUNCWorkDirPath(local) {
			t.Errorf("IsUNCWorkDirPath(%q) = true, want false", local)
		}
	}
}

func TestValidateWorkDirPathRejectsRealSymlinkedStateAlias(t *testing.T) {
	home := realTempDir(t)
	realState := filepath.Join(realTempDir(t), "real-state")
	if err := os.MkdirAll(realState, 0o700); err != nil {
		t.Fatal(err)
	}
	stateLink := filepath.Join(home, ".persona")
	if err := os.Symlink(realState, stateLink); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unavailable without privilege: %v", err)
		}
		t.Fatalf("symlink failed: %v", err)
	}
	nested := filepath.Join(realState, "work")
	if _, err := ValidateWorkDirPath(nested, home, stateLink); !errors.Is(err, ErrWorkDirInvalid) {
		t.Fatalf("ValidateWorkDirPath accepted path inside symlinked state target: %v", err)
	}
}
