//go:build unix

package tuisubmit

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

func TestQueueReportScanAfterRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "conversation.json")
	lines := []json.RawMessage{
		json.RawMessage(`{"client_msg_id":"first","uuid":"one","sent_at":"2020-01-01T00:00:00Z","text":"OK"}`),
		json.RawMessage(`{"client_msg_id":"second","uuid":"two","sent_at":"2020-01-01T00:00:00Z","text":"OK"}`),
	}
	finish, err := StageQueueChange(t.Context(), QueuePath(path), lines)
	if err != nil {
		t.Fatal(err)
	}
	if err := finish([]string{"first", "second"}); err != nil {
		t.Fatal(err)
	}
	offline := errors.New("offline")
	notice, err := FlushInputReports(t.Context(), path, func(_ context.Context, r devicewire.ModelInputReport) error {
		if r.ClientMsgID == "first" {
			return nil
		}
		return offline
	})
	if notice || !errors.Is(err, offline) {
		t.Fatalf("exit warning %v, error %v", notice, err)
	}
	inputs, err := readTUIInputs(QueuePath(path))
	if err != nil || len(inputs) != 1 || inputs[0].ID != "second" {
		t.Fatalf("pending after partial acknowledgement: %+v, %v", inputs, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	sent := 0
	RunInputReports(ctx, dir, func(_ context.Context, r devicewire.ModelInputReport) error {
		if r.ClientMsgID != "second" || r.State != devicewire.ModelInputUnconfirmed {
			t.Fatalf("report %+v", r)
		}
		sent++
		cancel()
		return nil
	}, func(id string, notice bool, err error) {
		t.Fatalf("unexpected exit notice %q %v %v", id, notice, err)
	})
	inputs, err = readTUIInputs(QueuePath(path))
	if err != nil || len(inputs) != 0 || sent != 1 {
		t.Fatalf("scan sent %d reports, %d remain: %v", sent, len(inputs), err)
	}
}

func TestQueueCleanupFailureReportsOriginalAfterSameTextEdit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "journals")
	path := filepath.Join(dir, "session.json")
	stage := func(id string) func([]string) error {
		t.Helper()
		line, err := json.Marshal(map[string]any{"client_msg_id": id, "uuid": id, "sent_at": time.Now(), "text": "OK"})
		if err != nil {
			t.Fatal(err)
		}
		finish, err := StageQueueChange(t.Context(), QueuePath(path), []json.RawMessage{line})
		if err != nil {
			t.Fatal(err)
		}
		return finish
	}
	// The rewrite succeeded, but the node could not commit the cleanup.
	finish := stage("original")
	if err := os.Rename(dir, dir+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := finish(nil); err == nil {
		t.Fatal("cleanup unexpectedly succeeded")
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir+".saved", dir); err != nil {
		t.Fatal(err)
	}
	if err := stage("different")(nil); err != nil {
		t.Fatal(err)
	}
	sent := 0
	for range 2 {
		notice, err := FlushInputReports(t.Context(), path, func(_ context.Context, r devicewire.ModelInputReport) error {
			if r.ClientMsgID != "original" || r.State != devicewire.ModelInputUnconfirmed {
				t.Fatalf("report %+v", r)
			}
			sent++
			return nil
		})
		if notice || err != nil {
			t.Fatalf("exit warning %v, error %v", notice, err)
		}
	}
	inputs, err := readTUIInputs(QueuePath(path))
	if err != nil || len(inputs) != 0 || sent != 1 {
		t.Fatalf("sent %d reports, %d remain: %v", sent, len(inputs), err)
	}
}
