package assistant

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/transcript"
)

func writeImpossibleUsageTranscript(t *testing.T, path string) {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"type": "assistant", "isSidechain": false, "uuid": "a1",
		"message": map[string]any{
			"id": "msg_a1", "role": "assistant", "model": "claude-opus-5-5",
			"content": []map[string]any{{"type": "text", "text": "done"}},
			"usage": map[string]any{
				"input_tokens": 1_700_000, "output_tokens": 25,
				"iterations": []map[string]any{{"input_tokens": 1_700_000}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestUsageRetryCooldownDue(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	if !UsageRetryCooldownDue(time.Time{}, now) {
		t.Fatal("zero lastRetry must allow retry")
	}
	if UsageRetryCooldownDue(now.Add(-UsageRetryEvery), now) {
		t.Fatal("retry at exact UsageRetryEvery boundary must still be suppressed")
	}
	if !UsageRetryCooldownDue(now.Add(-UsageRetryEvery-time.Second), now) {
		t.Fatal("retry after UsageRetryEvery must be allowed")
	}
}

// The next look goes on where this one ended: what was repaired, or is fine, is not read again.
func TestRepairUsageGoesOnFromTheLastLook(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	writeImpossibleUsageTranscript(t, path)
	p := newProcess(agentexec.ProcessStart{ID: "s1"})
	lines, largest, backup, err := p.RepairUsage(path)
	if err != nil || lines != 1 || largest != 1_700_000 || backup == "" {
		t.Fatalf("%d lines, largest %d, copy %q (%v)", lines, largest, backup, err)
	}
	writeImpossibleUsageTranscript(t, path) // as if the lines read already had it again
	if lines, _, _, err := p.RepairUsage(path); err != nil || lines != 0 {
		t.Fatalf("read again from the start: %d lines (%v)", lines, err)
	}
}

// The message sent again shows no bubble in the apps: it is only a <persona-context> block.
func TestUsageRetryShowsNoBubble(t *testing.T) {
	line, _ := json.Marshal(map[string]any{"type": "user", "uuid": "u1",
		"message": map[string]any{"role": "user", "content": []map[string]any{{"type": "text", "text": prompts.RenderUsageRetry()}}}})
	var meta transcript.Meta
	if items := transcript.ParseLine(1, line, &meta); len(items) != 0 {
		t.Errorf("items %+v", items)
	}
}
