package identity

import (
	"errors"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func winTestEnv(key string) string {
	switch key {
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

// TestRapidValidateWorkDirPathInvariants checks normalization idempotence,
// separator/case folding, overlap rejection with home/state/system roots and
// traversal rejection for generated paths on every supported OS family.
func TestRapidValidateWorkDirPathInvariants(t *testing.T) {
	name := rapid.StringMatching(`w[a-z0-9]{1,8}`)
	rapid.Check(t, func(t *rapid.T) {
		goos := rapid.SampledFrom([]string{"linux", "darwin", "windows"}).Draw(t, "goos")
		a := name.Draw(t, "a")
		b := name.Draw(t, "b")
		if goos == "windows" {
			home, state := `C:\Users\alice`, `C:\Users\alice\.persona`
			want := `D:\work\` + a + `\` + b
			got, err := validateWorkDirPathForOS(goos, want, home, state, winTestEnv, nil)
			if err != nil || got != want {
				t.Fatalf("valid windows path %q: got (%q, %v), want (%q, nil)", want, got, err, want)
			}
			again, err := validateWorkDirPathForOS(goos, got, home, state, winTestEnv, nil)
			if err != nil || again != got {
				t.Fatalf("windows normalization not idempotent: first=%q second=%q err=%v", got, again, err)
			}
			alt := `d:/work//` + strings.ToUpper(a) + `/./` + b + `/`
			altGot, err := validateWorkDirPathForOS(goos, alt, home, state, winTestEnv, nil)
			if err != nil || altGot != `D:\work\`+strings.ToUpper(a)+`\`+b {
				t.Fatalf("windows alternate spelling %q: got (%q, %v)", alt, altGot, err)
			}
			for _, bad := range []string{
				"",
				"   ",
				`relative\` + a,
				`C:relative`,
				`\rooted\` + a,
				`C:\`,
				`\\server\share`,
				`\\server\share\`,
				`\\?\D:\` + a,
				`\\.\pipe\` + a,
				`D:\work\..\` + b,
				`D:\` + a + `.`,
				`D:\` + a + ` `,
				`D:\` + a + `:` + b,
				`D:\` + a + `~1`,
				`D:\CON`,
				home,
				state,
				state + `\` + a,
				strings.ToUpper(state) + `\` + a,
				`C:\Windows\` + a,
				`C:\Program Files\` + a,
				`C:\ProgramData\` + a,
				`C:\Users`,
			} {
				if _, err := validateWorkDirPathForOS(goos, bad, home, state, winTestEnv, nil); !errors.Is(err, ErrWorkDirInvalid) {
					t.Errorf("windows invalid %q: got err=%v, want ErrWorkDirInvalid", bad, err)
				}
			}
			return
		}

		home, state := "/home/alice", "/home/alice/.persona"
		if goos == "darwin" {
			home, state = "/Users/alice", "/Users/alice/.persona"
		}
		want := "/mnt/data/" + a + "/" + b
		got, err := validateWorkDirPathForOS(goos, want, home, state, nil, nil)
		if err != nil || got != want {
			t.Fatalf("valid %s path %q: got (%q, %v), want (%q, nil)", goos, want, got, err, want)
		}
		again, err := validateWorkDirPathForOS(goos, got, home, state, nil, nil)
		if err != nil || again != got {
			t.Fatalf("%s normalization not idempotent: first=%q second=%q err=%v", goos, got, again, err)
		}
		alt := "/mnt/data//" + a + "/./" + b + "/"
		altGot, err := validateWorkDirPathForOS(goos, alt, home, state, nil, nil)
		if err != nil || altGot != want {
			t.Fatalf("%s alternate spelling %q: got (%q, %v), want %q", goos, alt, altGot, err, want)
		}
		for _, bad := range []string{
			"",
			"   ",
			"relative/" + a,
			"/",
			"/mnt/../etc/" + a,
			"/mnt/data/" + a + "/..",
			"/mnt/data/" + a + " ",
			" /mnt/data/" + a,
			home,
			state,
			state + "/" + a,
			"/etc/" + a,
			"/usr/local/" + a,
			"/var/log/" + a,
			"/System/" + a,
			strings.TrimSuffix(home, "/alice"),
		} {
			if _, err := validateWorkDirPathForOS(goos, bad, home, state, nil, nil); !errors.Is(err, ErrWorkDirInvalid) {
				t.Errorf("%s invalid %q: got err=%v, want ErrWorkDirInvalid", goos, bad, err)
			}
		}
		if goos == "darwin" {
			for _, bad := range []string{
				strings.ToUpper(home),
				strings.ToUpper(state),
				strings.ToUpper(state) + "/" + a,
				"/Users/Alice/.Persona/" + a,
			} {
				if _, err := validateWorkDirPathForOS(goos, bad, home, state, nil, nil); !errors.Is(err, ErrWorkDirInvalid) {
					t.Errorf("darwin case-alias %q accepted: %v", bad, err)
				}
			}
		}
	})
}

// TestRapidPathWithinContainment checks containment reflexivity, transitivity,
// ancestor/descendant direction, and case folding for POSIX and Windows forms.
func TestRapidPathWithinContainment(t *testing.T) {
	name := rapid.StringMatching(`w[a-z0-9]{1,6}`)
	rapid.Check(t, func(t *rapid.T) {
		a := name.Draw(t, "a")
		b := name.Draw(t, "b")
		c := name.Draw(t, "c")
		root := "/" + a
		child := root + "/" + b
		grand := child + "/" + c
		if !pathWithin(root, root, false, false) || !pathWithin(child, root, false, false) || !pathWithin(grand, root, false, false) {
			t.Fatalf("expected %q, %q within %q", child, grand, root)
		}
		if pathWithin(root, child, false, false) || pathWithin(child, grand, false, false) {
			t.Fatalf("ancestor wrongly reported within descendant (%q, %q, %q)", root, child, grand)
		}
		if !pathWithin(grand, root, false, true) || !pathWithin(strings.ToUpper(grand), root, false, true) {
			t.Fatalf("darwin case-fold containment failed for %q under %q", grand, root)
		}
		winRoot := `C:\` + a
		winChild := winRoot + `\` + b
		if !pathWithin(winChild, winRoot, true, true) || !pathWithin(strings.ToUpper(winChild), winRoot, true, true) {
			t.Fatalf("windows containment failed for %q under %q", winChild, winRoot)
		}
		if pathWithin(winRoot, winChild, true, true) {
			t.Fatalf("windows ancestor wrongly within descendant")
		}
		if pathWithin("", root, false, false) || pathWithin("", root, true, true) {
			t.Fatal("empty path must not be within any root")
		}
	})
}

// TestRapidUNCWorkDirPathClassification checks UNC detection across share
// spellings and that local, device, and extended paths are not classified UNC.
func TestRapidUNCWorkDirPathClassification(t *testing.T) {
	name := rapid.StringMatching(`w[a-z0-9]{1,8}`)
	rapid.Check(t, func(t *rapid.T) {
		host := name.Draw(t, "host")
		share := name.Draw(t, "share")
		sub := name.Draw(t, "sub")
		for _, raw := range []string{
			`\\` + host + `\` + share + `\` + sub,
			`//` + host + `/` + share + `/` + sub,
			`  \\` + host + `\` + share + `\` + sub + `  `,
		} {
			if !IsUNCWorkDirPath(raw) {
				t.Fatalf("IsUNCWorkDirPath(%q) = false, want true", raw)
			}
		}
		for _, raw := range []string{
			`\\?\C:\` + sub,
			`\\.\pipe\` + sub,
			`C:\` + sub,
			`/` + sub,
			``,
		} {
			if IsUNCWorkDirPath(raw) {
				t.Fatalf("IsUNCWorkDirPath(%q) = true, want false", raw)
			}
		}
	})
}
