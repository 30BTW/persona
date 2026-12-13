package weeklyreview

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
)

func TestRunStopsWithStdinOpen(test *testing.T) {
	if runtime.GOOS == "windows" {
		test.Skip("no SIGTERM")
	}
	if os.Getenv("PERSONA_WEEKLY_REVIEW_TEST_CHILD") == "1" {
		must(test, Run(test.Context(), "1.0.0"))
		return
	}
	dir, err := os.MkdirTemp("", "weekly-")
	must(test, err)
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "http.sock")
	ctx, cancel := context.WithTimeout(test.Context(), 8*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRunStopsWithStdinOpen$")
	child.Env = append(os.Environ(), "PERSONA_WEEKLY_REVIEW_TEST_CHILD=1", "PERSONA_EXTENSION_SOCKET="+socket)
	child.Stderr = os.Stderr
	stdin, err := child.StdinPipe()
	must(test, err)
	defer stdin.Close()
	must(test, child.Start())
	for ctx.Err() == nil {
		conn, err := net.DialTimeout("unix", socket, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			must(test, child.Process.Signal(syscall.SIGTERM))
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	must(test, child.Wait())
}
