//go:build unix

package nodecmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
)

const (
	stdioSIGPIPEChildModeEnv   = "PERSONA_TEST_STDIO_SIGPIPE_MODE"
	stdioSIGPIPEMarkerEnv      = "PERSONA_TEST_STDIO_SIGPIPE_MARKER"
	stdioSIGPIPEChildMarkerEnv = "PERSONA_TEST_STDIO_SIGPIPE_CHILD_MARKER"
)

func runStdioSIGPIPETestChild() (int, bool) {
	mode := os.Getenv(stdioSIGPIPEChildModeEnv)
	if mode == "" {
		return 0, false
	}
	switch mode {
	case "control", "grandchild":
		return runBrokenStderrWriterChild(os.Getenv(stdioSIGPIPEMarkerEnv)), true
	case "stdio-shutdown":
		return runStdioShutdownChild(os.Getenv(stdioSIGPIPEMarkerEnv)), true
	case "stdio-spawn-child":
		return runStdioSpawnChild(os.Getenv(stdioSIGPIPEMarkerEnv), os.Getenv(stdioSIGPIPEChildMarkerEnv)), true
	default:
		return 2, true
	}
}

// runBrokenStderrWriterChild writes to stderr without installing any SIGPIPE handler.
// When stderr is a broken pipe, the Go runtime terminates the process with SIGPIPE
// before it can write the marker file.
func runBrokenStderrWriterChild(markerPath string) int {
	log.Printf("broken stderr write")
	_, _ = os.Stderr.WriteString("second broken stderr write\n")
	if markerPath != "" {
		_ = os.WriteFile(markerPath, []byte("survived"), 0o600)
	}
	return 0
}

// runStdioShutdownChild runs the real `node --stdio` entry point with a broken stderr
// pipe and a test serveStandalone hook that writes shutdown logs to stderr after stdin
// closes (mirroring agyCompanion.stop during an SSH disconnect).
func runStdioShutdownChild(markerPath string) int {
	orig := serveStandalone
	serveStandalone = func(_ context.Context, _ *node.Node, _ node.LocalConfig, in io.Reader, out io.Writer) error {
		if _, err := io.WriteString(out, "ready\n"); err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, in)
		log.Printf("stdio shutdown log line 1")
		log.Printf("stdio shutdown log line 2")
		_, writeErr := os.Stderr.WriteString("stdio shutdown direct stderr write\n")
		if !errors.Is(writeErr, syscall.EPIPE) {
			return fmt.Errorf("expected EPIPE on broken stderr, got %v", writeErr)
		}
		if err := os.WriteFile(markerPath, []byte("shutdown-complete"), 0o600); err != nil {
			return err
		}
		return io.EOF
	}
	defer func() { serveStandalone = orig }()

	if _, err := Run(context.Background(), func() {}, []string{"node", "--stdio"}, Build{Version: "test"}); err != nil {
		return 1
	}
	return 0
}

// runStdioSpawnChild runs the real `node --stdio` entry point and spawns a grandchild
// process via exec.Command while stdio SIGPIPE handling is active, proving the child
// keeps the default SIGPIPE disposition instead of inheriting SIG_IGN.
func runStdioSpawnChild(resultPath, grandchildMarkerPath string) int {
	orig := serveStandalone
	serveStandalone = func(ctx context.Context, _ *node.Node, _ node.LocalConfig, in io.Reader, out io.Writer) error {
		if _, err := io.WriteString(out, "ready\n"); err != nil {
			return err
		}
		errR, errW, err := os.Pipe()
		if err != nil {
			return err
		}
		if err := errR.Close(); err != nil {
			_ = errW.Close()
			return err
		}
		childCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(childCtx, os.Args[0], "-test.run=^$")
		cmd.Env = append(filterEnv(os.Environ(), stdioSIGPIPEChildModeEnv, stdioSIGPIPEMarkerEnv, stdioSIGPIPEChildMarkerEnv),
			stdioSIGPIPEChildModeEnv+"=grandchild",
			stdioSIGPIPEMarkerEnv+"="+grandchildMarkerPath,
		)
		cmd.Stderr = errW
		if err := cmd.Start(); err != nil {
			_ = errW.Close()
			return err
		}
		_ = errW.Close()
		waitErr := cmd.Wait()
		if !terminatedBySIGPIPE(waitErr) {
			return fmt.Errorf("spawned child did not die from SIGPIPE (got %v)", waitErr)
		}
		if err := os.WriteFile(resultPath, []byte("child-died-sigpipe"), 0o600); err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, in)
		return io.EOF
	}
	defer func() { serveStandalone = orig }()

	if _, err := Run(context.Background(), func() {}, []string{"node", "--stdio"}, Build{Version: "test"}); err != nil {
		return 1
	}
	return 0
}

func filterEnv(env []string, drop ...string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		skip := false
		for _, k := range drop {
			if strings.HasPrefix(kv, k+"=") {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, kv)
		}
	}
	return out
}

func terminatedBySIGPIPE(err error) bool {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return false
	}
	ws, ok := exitErr.Sys().(syscall.WaitStatus)
	return ok && ws.Signaled() && ws.Signal() == syscall.SIGPIPE
}

func stdioSIGPIPEChildEnv(t *testing.T, more ...string) []string {
	t.Helper()
	// Keep Unix socket paths well under macOS's 104-byte sun_path limit.
	home, err := os.MkdirTemp("", "pnc-sp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	blocker := filepath.Join(home, "no-herdr")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return append([]string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"PERSONA_HOME=" + filepath.Join(home, ".persona"),
		"HERDR_SOCKET_PATH=" + filepath.Join(blocker, "herdr.sock"),
	}, more...)
}

func startWithBrokenStderr(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stderr pipe: %v", err)
	}
	if err := errR.Close(); err != nil {
		_ = errW.Close()
		t.Fatalf("close stderr pipe reader: %v", err)
	}
	cmd.Stderr = errW
	if err := cmd.Start(); err != nil {
		_ = errW.Close()
		t.Fatalf("start child: %v", err)
	}
	_ = errW.Close()
}

func startWithStderrPipe(t *testing.T, cmd *exec.Cmd) *os.File {
	t.Helper()
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stderr pipe: %v", err)
	}
	cmd.Stderr = errW
	if err := cmd.Start(); err != nil {
		_ = errR.Close()
		_ = errW.Close()
		t.Fatalf("start child: %v", err)
	}
	_ = errW.Close()
	t.Cleanup(func() { _ = errR.Close() })
	return errR
}

func TestNodeStdioHandlesBrokenStderrSIGPIPE(t *testing.T) {
	t.Run("control_unhandled_stderr_dies_on_sigpipe", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "control-marker")
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
		cmd.Env = stdioSIGPIPEChildEnv(t,
			stdioSIGPIPEChildModeEnv+"=control",
			stdioSIGPIPEMarkerEnv+"="+marker,
		)
		startWithBrokenStderr(t, cmd)
		waitErr := cmd.Wait()
		if !terminatedBySIGPIPE(waitErr) {
			t.Fatalf("control child wait err = %v, want termination by SIGPIPE", waitErr)
		}
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("control child wrote marker despite broken stderr (stat err = %v)", err)
		}
	})

	t.Run("stdio_node_completes_shutdown_on_broken_stderr", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "shutdown-marker")
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
		cmd.Env = stdioSIGPIPEChildEnv(t,
			stdioSIGPIPEChildModeEnv+"=stdio-shutdown",
			stdioSIGPIPEMarkerEnv+"="+marker,
		)
		inW, err := cmd.StdinPipe()
		if err != nil {
			t.Fatalf("stdin pipe: %v", err)
		}
		outR, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatalf("stdout pipe: %v", err)
		}
		errR := startWithStderrPipe(t, cmd)

		line, err := bufio.NewReader(outR).ReadString('\n')
		if err != nil || strings.TrimSpace(line) != "ready" {
			_ = errR.Close()
			_ = inW.Close()
			waitErr := cmd.Wait()
			t.Fatalf("waiting for stdio ready: line=%q err=%v wait=%v", line, err, waitErr)
		}
		// Simulate SSH channel teardown: break stderr first, then close stdin to trigger shutdown.
		if err := errR.Close(); err != nil {
			t.Fatalf("close stderr reader: %v", err)
		}
		if err := inW.Close(); err != nil {
			t.Fatalf("close stdin: %v", err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatalf("stdio node failed to exit cleanly on broken stderr: %v", err)
		}
		got, err := os.ReadFile(marker)
		if err != nil {
			t.Fatalf("read shutdown marker: %v", err)
		}
		if string(got) != "shutdown-complete" {
			t.Fatalf("shutdown marker = %q, want %q", got, "shutdown-complete")
		}
	})

	t.Run("stdio_node_child_keeps_default_sigpipe", func(t *testing.T) {
		dir := t.TempDir()
		resultMarker := filepath.Join(dir, "child-result")
		grandchildMarker := filepath.Join(dir, "grandchild-marker")
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
		cmd.Env = stdioSIGPIPEChildEnv(t,
			stdioSIGPIPEChildModeEnv+"=stdio-spawn-child",
			stdioSIGPIPEMarkerEnv+"="+resultMarker,
			stdioSIGPIPEChildMarkerEnv+"="+grandchildMarker,
		)
		inW, err := cmd.StdinPipe()
		if err != nil {
			t.Fatalf("stdin pipe: %v", err)
		}
		outR, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatalf("stdout pipe: %v", err)
		}
		errR := startWithStderrPipe(t, cmd)

		line, err := bufio.NewReader(outR).ReadString('\n')
		if err != nil || strings.TrimSpace(line) != "ready" {
			_ = errR.Close()
			_ = inW.Close()
			waitErr := cmd.Wait()
			t.Fatalf("waiting for stdio ready: line=%q err=%v wait=%v", line, err, waitErr)
		}
		if err := errR.Close(); err != nil {
			t.Fatalf("close stderr reader: %v", err)
		}
		if err := inW.Close(); err != nil {
			t.Fatalf("close stdin: %v", err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatalf("stdio node child-disposition check failed: %v", err)
		}
		got, err := os.ReadFile(resultMarker)
		if err != nil {
			t.Fatalf("read child-result marker: %v", err)
		}
		if string(got) != "child-died-sigpipe" {
			t.Fatalf("child-result marker = %q, want %q", got, "child-died-sigpipe")
		}
		if _, err := os.Stat(grandchildMarker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("grandchild survived broken stderr write (SIGPIPE was ignored); stat err = %v", err)
		}
	})
}
