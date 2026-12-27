package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type blockingProgress struct {
	turns   []activeInvestigatingCase
	started chan string
	release chan struct{}
}

func (f *blockingProgress) ListActiveInvestigatingCases() ([]activeInvestigatingCase, error) {
	return f.turns, nil
}

func (f *blockingProgress) PostProgress(ctx context.Context, _ string, _ string, runID string) (bool, error) {
	select {
	case f.started <- runID:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	select {
	case <-f.release:
		return true, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func TestProgressIndependentCasesOverlapAndSameCaseWaits(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	f := &blockingProgress{started: make(chan string, 8), release: make(chan struct{})}
	s := newProgressSyncer(defaultExtConfig(), f, f, nil)
	s.brainDir = t.TempDir()
	for i, id := range []string{"a", "a", "b", "c", "d"} {
		runID := fmt.Sprintf("turn_%d", i)
		f.turns = append(f.turns, activeInvestigatingCase{CaseID: id, RunID: runID, AgyConversationID: runID})
		writeTestTranscript(t, s.brainDir, runID, "transcript_full.jsonl", makeJSONLine(t, map[string]any{"type": "PLANNER_RESPONSE", "status": "DONE", "content": fmt.Sprintf("核对完成\n<ONCALL_META>{\"run_id\":%q}</ONCALL_META>", runID)}))
	}
	done := make(chan error, 1)
	go func() { done <- s.pollOnce(ctx) }()
	for range 4 {
		select {
		case id := <-f.started:
			if id == "turn_1" {
				t.Fatal("same case overtook an outstanding update")
			}
		case <-ctx.Done():
			t.Fatal("independent cases stalled")
		}
	}
	close(f.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(f.started) != 1 || <-f.started != "turn_1" {
		t.Fatal("lost follow-up")
	}
}

func TestIntermediateTranscriptSymlinkRejected(t *testing.T) {
	dir := t.TempDir()
	other := t.TempDir()
	writeTestTranscript(t, other, "run", "transcript_full.jsonl", makeJSONLine(t, map[string]any{"type": "PLANNER_RESPONSE", "content": "回答<ONCALL_META>{\"run_id\":\"run\"}</ONCALL_META>"}))
	if err := os.Mkdir(filepath.Join(dir, "run"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "run", ".system_generated"), filepath.Join(dir, "run", ".system_generated")); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := readBoundTranscriptLatestReply(dir, "run", "run"); err == nil {
		t.Fatal("accepted a linked transcript directory")
	}
}
