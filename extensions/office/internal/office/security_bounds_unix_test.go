//go:build unix

package office

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

func TestProbeOutputTargetUnixSafety(t *testing.T) {
	dir := t.TempDir()

	// Missing output returns nil mode, nil error.
	if keep, err := probeOutputTarget(filepath.Join(dir, "missing.docx")); err != nil || keep != nil {
		t.Fatalf("missing target = (%v, %v), want (nil, nil)", keep, err)
	}

	// Directory returns error.
	sub := filepath.Join(dir, "sub.docx")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := probeOutputTarget(sub); err == nil || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("directory target err = %v, want directory error", err)
	}

	// Symlink returns (nil, nil) and never opens or checks the target.
	secret := filepath.Join(dir, "secret.txt")
	if err := os.WriteFile(secret, []byte("keep"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(secret, 0o600) })
	link := filepath.Join(dir, "link.docx")
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}
	if keep, err := probeOutputTarget(link); err != nil || keep != nil {
		t.Fatalf("symlink target = (%v, %v), want (nil, nil)", keep, err)
	}

	// FIFO does not block and returns (nil, nil) so replaceFile can unlink/replace it.
	fifo := filepath.Join(dir, "pipe.docx")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if keep, err := probeOutputTarget(fifo); err != nil || keep != nil {
		t.Fatalf("fifo target = (%v, %v), want (nil, nil)", keep, err)
	}

	// Regular writable file preserves its mode.
	reg := filepath.Join(dir, "doc.docx")
	if err := os.WriteFile(reg, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	keep, err := probeOutputTarget(reg)
	if err != nil || keep == nil || *keep != 0o640 {
		t.Fatalf("regular target = (%v, %v), want (0640, nil)", keep, err)
	}

	// Concurrent Main replacement against an output symlink never touches the link target.
	md := filepath.Join(dir, "in.md")
	if err := os.WriteFile(md, []byte("# Title\n\nBody.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			out := filepath.Join(dir, "out-"+string(rune('a'+id))+".docx")
			_ = os.Symlink(secret, out)
			var stderr bytes.Buffer
			if code := Main([]string{"docx", md, "-o", out}, &bytes.Buffer{}, &stderr); code != 0 {
				errs <- os.ErrInvalid
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if err := os.Chmod(secret, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(secret)
	if err != nil || string(got) != "keep" {
		t.Fatalf("secret target modified: %q, %v", got, err)
	}
}
