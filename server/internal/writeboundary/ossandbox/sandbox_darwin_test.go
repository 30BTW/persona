//go:build darwin

package ossandbox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

func assertForeignPTYBlocked(t *testing.T, foreignPath string) {
	t.Helper()
	for _, mode := range []struct {
		name  string
		flags int
	}{
		{"O_WRONLY", unix.O_WRONLY | unix.O_NOCTTY},
		{"O_RDWR", unix.O_RDWR | unix.O_NOCTTY},
	} {
		fd, err := unix.Open(foreignPath, mode.flags, 0)
		if err == nil {
			_ = unix.Close(fd)
			t.Fatalf("sandbox opened foreign PTY %s with %s", foreignPath, mode.name)
		}
		if !errors.Is(err, unix.EPERM) {
			t.Fatalf("open foreign PTY %s with %s = %v, want EPERM", foreignPath, mode.name, err)
		}
	}
}

func TestSeatbeltAllowsOwnPTYAndBlocksForeignPTY(t *testing.T) {
	if os.Getenv("PERSONA_TEST_SEATBELT_PTY_HELPER") == "1" {
		foreignPath := os.Getenv("PERSONA_TEST_FOREIGN_TTY")
		allowedDir := os.Getenv("PERSONA_TEST_ALLOWED_DIR")
		outsideDir := os.Getenv("PERSONA_TEST_OUTSIDE_DIR")
		if foreignPath == "" || allowedDir == "" || outsideDir == "" {
			t.Fatal("missing helper environment variables")
		}

		// 1. Foreign PTY must be blocked before allocating any PTY inside the sandbox.
		assertForeignPTYBlocked(t, foreignPath)

		// 2. Spawning a child process attached to a newly allocated PTY must succeed.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "printf 'pty-ok\\n' && tty")
		ptmx, err := pty.Start(cmd)
		if err != nil {
			t.Fatalf("pty.Start: %v", err)
		}
		var buf bytes.Buffer
		doneRead := make(chan struct{})
		go func() {
			defer close(doneRead)
			_, _ = io.Copy(&buf, ptmx)
		}()
		waitErr := cmd.Wait()
		_ = ptmx.Close()
		<-doneRead
		if waitErr != nil {
			t.Fatalf("pty child Wait: %v (output=%q)", waitErr, buf.String())
		}
		out := buf.String()
		if !strings.Contains(out, "pty-ok") || !strings.Contains(out, "/dev/ttys") {
			t.Fatalf("unexpected PTY child output: %q", out)
		}

		// 3. Holding an own PTY must not grant chmod on it or access to foreign PTYs.
		ownMaster, ownSlave, err := pty.Open()
		if err != nil {
			t.Fatalf("pty.Open (own): %v", err)
		}
		defer func() {
			_ = ownSlave.Close()
			_ = ownMaster.Close()
		}()
		if err := os.Chmod(ownSlave.Name(), 0o620); !errors.Is(err, unix.EPERM) {
			t.Fatalf("chmod own PTY slave %s = %v, want EPERM", ownSlave.Name(), err)
		}
		assertForeignPTYBlocked(t, foreignPath)

		// 4. Configured write boundary must still hold.
		if err := os.WriteFile(filepath.Join(allowedDir, "ok.txt"), []byte("ok"), 0o600); err != nil {
			t.Fatalf("write inside allowed dir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(outsideDir, "denied.txt"), []byte("nope"), 0o600); !errors.Is(err, unix.EPERM) {
			t.Fatalf("write outside allowed dir = %v, want EPERM", err)
		}
		return
	}

	foreignMaster, foreignSlave, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open (foreign): %v", err)
	}
	defer func() {
		_ = foreignSlave.Close()
		_ = foreignMaster.Close()
	}()
	foreignPath := foreignSlave.Name()

	allowed := t.TempDir()
	outside := t.TempDir()
	prefix, err := Prefix("", []string{allowed})
	if err != nil {
		t.Fatalf("Prefix: %v", err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	args := append(prefix[1:], self, "-test.v", "-test.run=^TestSeatbeltAllowsOwnPTYAndBlocksForeignPTY$")
	cmd := exec.Command(prefix[0], args...)
	cmd.Env = append(os.Environ(),
		"PERSONA_TEST_SEATBELT_PTY_HELPER=1",
		"PERSONA_TEST_FOREIGN_TTY="+foreignPath,
		"PERSONA_TEST_ALLOWED_DIR="+allowed,
		"PERSONA_TEST_OUTSIDE_DIR="+outside,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sandboxed PTY test failed: %v\n%s", err, out)
	}
	if got, err := os.ReadFile(filepath.Join(allowed, "ok.txt")); err != nil || string(got) != "ok" {
		t.Fatalf("allowed write = %q, %v; want %q", got, err, "ok")
	}
	if _, err := os.Stat(filepath.Join(outside, "denied.txt")); !os.IsNotExist(err) {
		t.Fatalf("outside write unexpectedly exists: %v", err)
	}
}

func TestSeatbeltAllowsLiteralWriteDataFileAndBlocksSiblingsAndWorkspace(t *testing.T) {
	if os.Getenv("PERSONA_TEST_SEATBELT_WRITE_DATA_HELPER") == "1" {
		allowedDir := os.Getenv("PERSONA_TEST_ALLOWED_DIR")
		cacheDir := os.Getenv("PERSONA_TEST_CACHE_DIR")
		mdsDir := os.Getenv("PERSONA_TEST_MDS_DIR")
		lockFile := os.Getenv("PERSONA_TEST_LOCK_FILE")
		siblingDB := os.Getenv("PERSONA_TEST_SIBLING_DB")
		workspaceDir := os.Getenv("PERSONA_TEST_WORKSPACE_DIR")
		workspaceFile := os.Getenv("PERSONA_TEST_WORKSPACE_FILE")
		if allowedDir == "" || cacheDir == "" || mdsDir == "" || lockFile == "" || siblingDB == "" || workspaceDir == "" || workspaceFile == "" {
			t.Fatal("missing helper environment variables")
		}

		// 1. Existing literal target allows file-write-data (O_RDWR open, flock, and write).
		fd, err := unix.Open(lockFile, unix.O_RDWR, 0)
		if err != nil {
			t.Fatalf("open allowed literal file %s with O_RDWR: %v", lockFile, err)
		}
		if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
			_ = unix.Close(fd)
			t.Fatalf("flock allowed literal file %s: %v", lockFile, err)
		}
		if _, err := unix.Pwrite(fd, []byte("locked"), 0); err != nil {
			_ = unix.Flock(fd, unix.LOCK_UN)
			_ = unix.Close(fd)
			t.Fatalf("pwrite allowed literal file %s: %v", lockFile, err)
		}
		_ = unix.Flock(fd, unix.LOCK_UN)
		if err := unix.Close(fd); err != nil {
			t.Fatalf("close allowed literal file %s: %v", lockFile, err)
		}

		// 2. Non-data mutations on the literal file itself must stay denied.
		if err := os.Remove(lockFile); !errors.Is(err, unix.EPERM) {
			t.Fatalf("remove allowed literal file %s = %v, want EPERM", lockFile, err)
		}
		if err := os.Chmod(lockFile, 0o644); !errors.Is(err, unix.EPERM) {
			t.Fatalf("chmod allowed literal file %s = %v, want EPERM", lockFile, err)
		}

		// 3. Sibling files in mds/ and parent cache dir must stay denied.
		if fd, err := unix.Open(siblingDB, unix.O_RDWR, 0); err == nil {
			_ = unix.Close(fd)
			t.Fatalf("sandbox opened sibling file %s for writing", siblingDB)
		} else if !errors.Is(err, unix.EPERM) {
			t.Fatalf("open sibling file %s = %v, want EPERM", siblingDB, err)
		}
		if err := os.WriteFile(filepath.Join(mdsDir, "new.db"), []byte("nope"), 0o600); !errors.Is(err, unix.EPERM) {
			t.Fatalf("create sibling file in mds/ = %v, want EPERM", err)
		}
		if err := os.WriteFile(filepath.Join(cacheDir, "other.txt"), []byte("nope"), 0o600); !errors.Is(err, unix.EPERM) {
			t.Fatalf("create file in cache parent = %v, want EPERM", err)
		}

		// 4. Workspace writes (existing and new) must stay denied.
		if fd, err := unix.Open(workspaceFile, unix.O_RDWR, 0); err == nil {
			_ = unix.Close(fd)
			t.Fatalf("sandbox opened workspace file %s for writing", workspaceFile)
		} else if !errors.Is(err, unix.EPERM) {
			t.Fatalf("open workspace file %s = %v, want EPERM", workspaceFile, err)
		}
		if err := os.WriteFile(filepath.Join(workspaceDir, "denied.txt"), []byte("nope"), 0o600); !errors.Is(err, unix.EPERM) {
			t.Fatalf("create file in workspace = %v, want EPERM", err)
		}

		// 5. Configured writable root remains writable.
		if err := os.WriteFile(filepath.Join(allowedDir, "ok.txt"), []byte("ok"), 0o600); err != nil {
			t.Fatalf("write inside allowed dir: %v", err)
		}
		return
	}

	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	allowed := filepath.Join(base, "allowed")
	cacheDir := filepath.Join(base, "cache")
	mdsDir := filepath.Join(cacheDir, "mds")
	workspace := filepath.Join(base, "workspace")
	for _, dir := range []string{allowed, mdsDir, workspace} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	lockFile := filepath.Join(mdsDir, "mds.lock")
	if err := os.WriteFile(lockFile, []byte("init  "), 0o600); err != nil {
		t.Fatal(err)
	}
	siblingDB := filepath.Join(mdsDir, "mdsDirectory.db")
	if err := os.WriteFile(siblingDB, []byte("original-db"), 0o600); err != nil {
		t.Fatal(err)
	}
	workspaceFile := filepath.Join(workspace, "existing.txt")
	if err := os.WriteFile(workspaceFile, []byte("original-ws"), 0o600); err != nil {
		t.Fatal(err)
	}

	prefix, err := PrefixWithDarwinWriteDataFiles("", []string{allowed}, []string{lockFile})
	if err != nil {
		t.Fatalf("PrefixWithDarwinWriteDataFiles: %v", err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	args := append(prefix[1:], self, "-test.v", "-test.run=^TestSeatbeltAllowsLiteralWriteDataFileAndBlocksSiblingsAndWorkspace$")
	cmd := exec.Command(prefix[0], args...)
	cmd.Env = append(os.Environ(),
		"PERSONA_TEST_SEATBELT_WRITE_DATA_HELPER=1",
		"PERSONA_TEST_ALLOWED_DIR="+allowed,
		"PERSONA_TEST_CACHE_DIR="+cacheDir,
		"PERSONA_TEST_MDS_DIR="+mdsDir,
		"PERSONA_TEST_LOCK_FILE="+lockFile,
		"PERSONA_TEST_SIBLING_DB="+siblingDB,
		"PERSONA_TEST_WORKSPACE_DIR="+workspace,
		"PERSONA_TEST_WORKSPACE_FILE="+workspaceFile,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sandboxed write-data test failed: %v\n%s", err, out)
	}

	if got, err := os.ReadFile(lockFile); err != nil || string(got) != "locked" {
		t.Fatalf("lockFile content = %q, %v; want %q", got, err, "locked")
	}
	if got, err := os.ReadFile(siblingDB); err != nil || string(got) != "original-db" {
		t.Fatalf("siblingDB content changed = %q, %v; want %q", got, err, "original-db")
	}
	if got, err := os.ReadFile(workspaceFile); err != nil || string(got) != "original-ws" {
		t.Fatalf("workspaceFile content changed = %q, %v; want %q", got, err, "original-ws")
	}
	if got, err := os.ReadFile(filepath.Join(allowed, "ok.txt")); err != nil || string(got) != "ok" {
		t.Fatalf("allowed write = %q, %v; want %q", got, err, "ok")
	}
	for _, absent := range []string{
		filepath.Join(mdsDir, "new.db"),
		filepath.Join(cacheDir, "other.txt"),
		filepath.Join(workspace, "denied.txt"),
	} {
		if _, err := os.Stat(absent); !os.IsNotExist(err) {
			t.Fatalf("denied path %s unexpectedly exists: %v", absent, err)
		}
	}
}
