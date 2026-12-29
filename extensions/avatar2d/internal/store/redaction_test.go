package store

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func assertNoHostPath(t *testing.T, text string, forbidden ...string) {
	t.Helper()
	for _, f := range forbidden {
		if f != "" && strings.Contains(text, f) {
			t.Fatalf("message leaked host path %q: %s", f, text)
		}
	}
}

func TestStoreErrorsRedactHostPaths(t *testing.T) {
	t.Run("validate local missing pack json", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "localavatars")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		err := ValidateLocal(dir)
		if err == nil {
			t.Fatal("ValidateLocal accepted an empty directory")
		}
		msg := err.Error()
		assertNoHostPath(t, msg, dir, filepath.Dir(dir), filepath.Base(dir))
		if !strings.Contains(msg, "no pack.json") {
			t.Fatalf("error lost its reason: %s", msg)
		}
	})

	t.Run("validate local under a file ancestor", func(t *testing.T) {
		base := t.TempDir()
		blocker := filepath.Join(base, "blocker")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(blocker, "nested", "pack")
		err := ValidateLocal(dir)
		if err == nil {
			t.Fatal("ValidateLocal accepted a path under a file")
		}
		assertNoHostPath(t, err.Error(), base, blocker, "nested", filepath.Base(base))
	})

	t.Run("new store under a file ancestor", func(t *testing.T) {
		base := t.TempDir()
		blocker := filepath.Join(base, "blocker")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(blocker, "nested", "data")
		_, err := New(dir, "")
		if err == nil {
			t.Fatal("New accepted a data directory under a file")
		}
		msg := err.Error()
		assertNoHostPath(t, msg, base, blocker, "nested", filepath.Base(base))
		if runtime.GOOS != "windows" && !strings.Contains(msg, "not a directory") {
			t.Fatalf("error lost its reason: %s", msg)
		}
	})

	t.Run("explain redacts ancestors and keeps the reason", func(t *testing.T) {
		base := t.TempDir()
		data := filepath.Join(base, "data")
		staging := filepath.Join(data, "imports", "0123456789abcdef")
		err := errors.New("mkdir " + base + ": not a directory")
		p := Explain(err, "pack", []string{staging, data}, "")
		assertNoHostPath(t, p.Message, base, filepath.Base(base))
		if !strings.Contains(p.Message, "not a directory") {
			t.Fatalf("explain lost its reason: %s", p.Message)
		}
	})

	t.Run("explain redacts escaped Windows paths and ancestors", func(t *testing.T) {
		root := `C:\Users\person\AppData\persona\avatar2d\data`
		msg := `open "C:\\Users\\person\\AppData\\persona\\avatar2d\\data\\nested\\file.png": device busy`
		p := Explain(errors.New(msg), "pack", []string{root}, "")
		assertNoHostPath(t, p.Message, "Users", "person", "AppData", "avatar2d", "data")
		if !strings.Contains(p.Message, "device busy") {
			t.Fatalf("explain lost its reason: %s", p.Message)
		}
		ancestor := `mkdir "C:\\Users\\person": access denied`
		p = Explain(errors.New(ancestor), "pack", []string{root}, "")
		assertNoHostPath(t, p.Message, "Users", "person")
		if !strings.Contains(p.Message, "access denied") {
			t.Fatalf("explain lost its reason: %s", p.Message)
		}
	})

	t.Run("root paths are not replaced", func(t *testing.T) {
		msg := `open C:\: permission denied`
		p := Explain(errors.New(msg), "pack", []string{`C:\`, "C:"}, "")
		if !strings.Contains(p.Message, msg) {
			t.Fatalf("root path redaction changed the message: %s", p.Message)
		}
	})
}
