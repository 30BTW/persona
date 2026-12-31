package sessionops_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/errreport"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// heldCheckpoint is a Codex in a pane whose turn just ended in a repository, with the turn's checkpoint held in its ref
// write by a Git hook until release. logged is what the node logs.
func heldCheckpoint(t *testing.T) (n *testNode, h *terminal, logged *lockedLog, release func()) {
	t.Helper()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git not found in PATH: %v", err)
	}
	logged = &lockedLog{}
	stderr := errreport.Stderr
	errreport.Stderr = logged
	t.Cleanup(func() { errreport.Stderr = stderr })
	n = startNode(t, nil)
	// Restore git, and sleep for its hook, onto PATH because startNode isolates PATH to an empty temp dir.
	t.Setenv("PATH", strings.Join([]string{filepath.Dir(gitBin), "/usr/bin", "/bin", os.Getenv("PATH")}, string(os.PathListSeparator)))
	repo, marks := filepath.Join(os.Getenv("HOME"), "proj"), t.TempDir()
	if out, err := exec.Command(gitBin, "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	hook := fmt.Sprintf(`#!/bin/sh
[ "$1" = prepared ] && grep -q ' refs/persona/checkpoints/' || exit 0
: > '%[1]s/held'; while [ ! -f '%[1]s/go' ]; do sleep 0.02; done
`, marks)
	for path, body := range map[string]string{
		filepath.Join(repo, "a.txt"): "one\n", filepath.Join(repo, ".git", "hooks", "reference-transaction"): hook,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	release = func() {
		if err := os.WriteFile(filepath.Join(marks, "go"), nil, 0o644); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(release)

	h = n.startTerminal()
	turn := func(status string) {
		h.mu.Lock()
		h.agentKind, h.agentStatus, h.agentCwd = "codex", status, repo
		h.mu.Unlock()
	}
	turn(proto.StatusWorking)
	n.configure()
	turn(proto.StatusIdle)
	n.must("sessions.list", map[string]any{})
	n.until("the ended turn's checkpoint to reach its ref write", func() bool {
		_, err := os.Stat(filepath.Join(marks, "held"))
		return err == nil
	})
	return n, h, logged, release
}

// sending sends a message, and fails the test if it is answered or typed while the checkpoint is held.
func sending(t *testing.T, n *testNode, h *terminal) <-chan reply {
	t.Helper()
	done := make(chan reply, 1)
	go func() { done <- n.ask(send, thread, message("m-1")) }()
	select {
	case got := <-done:
		t.Fatalf("send returned before the capture finished: %+v", got)
	case <-time.After(20 * time.Millisecond):
	}
	if got := h.got(); len(got) != 0 {
		t.Fatalf("the pane was typed into before the capture finished: %v", got)
	}
	return done
}

func TestCheckpointSendWaitsForThePreviousCapture(t *testing.T) {
	n, h, _, release := heldCheckpoint(t)
	n.hub.Cancels = map[string]bool{send: true}
	ctx, cancel := context.WithCancel(n.ctx)
	params := message("m-1")
	params["session_id"] = thread
	done := make(chan error, 1)
	go func() {
		var result json.RawMessage
		done <- n.hub.CallWithCancelGrace(ctx, send, params, &result, patience)
	}()
	select {
	case err := <-done:
		t.Fatalf("send returned before the capture finished: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	// The node's own answer, with the checkpoint still held.
	if answered, ok := errors.AsType[*rpc.Error](<-done); !ok || !strings.Contains(answered.Message, context.Canceled.Error()) {
		t.Fatalf("send error = %v, want the capture wait to stop it", answered)
	}
	release()
	read(t, n.ask(send, thread, map[string]any{"text": "next", "client_msg_id": "m-2"}), delivered)
	if got := h.typedMethods("agent.prompt"); len(got) != 1 || !strings.Contains(got[0], `"next"`) {
		t.Errorf("agent.prompt params %v, want only the message sent after the canceled one", got)
	}
}

func TestCheckpointSendContinuesAfterCapture(t *testing.T) {
	n, h, _, release := heldCheckpoint(t)
	h.setError("agent.prompt", "internal", "the host failed")
	done := sending(t, n, h)
	release()
	got := <-done
	if strings.Contains(got.message, context.Canceled.Error()) || strings.Contains(got.message, context.DeadlineExceeded.Error()) {
		t.Fatalf("send did not continue after the capture: %+v", got)
	}
	if typed := h.typedMethods("agent.prompt"); len(typed) != 1 {
		t.Fatalf("agent.prompt params %v, want the message to reach the host once", typed)
	}
}

func TestCheckpointSendSucceedsAfterCapture(t *testing.T) {
	n, h, logged, release := heldCheckpoint(t)
	done := sending(t, n, h)
	release()
	read(t, <-done, delivered)
	want := []string{"phase=checkpoint_waited ", "phase=typing_locked ", "phase=preflight_done ", "phase=input_written "}
	if got := regexp.MustCompile(`phase=\w+ `).FindAllString(logged.String(), -1); !slices.Equal(got, want) {
		t.Errorf("phases %q", got)
	}
}
