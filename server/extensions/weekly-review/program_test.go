package weeklyreview

import (
	"context"
	"encoding/json"
	"errors"
	"io"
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
	stdout, err := child.StdoutPipe()
	must(test, err)
	must(test, child.Start())
	_, err = io.WriteString(stdin, `{"id":"init","method":"initialize","params":{"protocol":1,"hub":{"timezone":"Invalid/Zone"}}}`+"\n")
	must(test, err)
	decoder := json.NewDecoder(stdout)
	for {
		var frame struct {
			ID     string          `json:"id"`
			Result json.RawMessage `json:"result"`
		}
		must(test, decoder.Decode(&frame))
		if frame.ID == "init" {
			if len(frame.Result) == 0 {
				test.Fatal("initialization failed")
			}
			break
		}
	}
	conn, err := net.DialTimeout("unix", socket, time.Second)
	must(test, err)
	conn.Close()
	must(test, child.Process.Signal(syscall.SIGTERM))
	must(test, child.Wait())
}

func TestRunRefusesOccupiedSocket(test *testing.T) {
	dir, err := os.MkdirTemp("", "weekly-")
	must(test, err)
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "http.sock")
	listener, err := net.Listen("unix", socket)
	must(test, err)
	defer listener.Close()
	test.Setenv("PERSONA_EXTENSION_SOCKET", socket)
	if err := Run(test.Context(), ""); !errors.Is(err, syscall.EADDRINUSE) {
		test.Fatalf("bind: %v", err)
	}
}
