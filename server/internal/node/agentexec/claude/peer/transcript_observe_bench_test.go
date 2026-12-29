package peer_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
)

func largeHistoryTranscript(b *testing.B, historyBytes int, trailing ...string) (string, peer.TranscriptAnchor, int64) {
	b.Helper()
	path := filepath.Join(b.TempDir(), "large-session.jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		b.Fatal(err)
	}
	// Multi-MB base64/API-style history lines before the send anchor.
	blob := strings.Repeat("A", 1<<20)
	line := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool-big","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + blob + `"}}]}]}}` + "\n"
	written := 0
	for written < historyBytes {
		n, err := f.WriteString(line)
		if err != nil {
			f.Close()
			b.Fatal(err)
		}
		written += n
	}
	if err := f.Close(); err != nil {
		b.Fatal(err)
	}
	anchor := peer.NewTranscriptAnchor(path)
	if err := receiptWriteFile(path, trailing...); err != nil {
		b.Fatal(err)
	}
	return path, anchor, anchor.Offset
}

func BenchmarkObserveTranscriptFileColdLargeHistory(b *testing.B) {
	_, anchor, enqueueOff := largeHistoryTranscript(b, 8<<20, receiptQueueLine("enqueue", "needle now"))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		obs := peer.ObserveTranscriptFile(anchor, func(offset int64, content string) bool {
			return offset == enqueueOff && content == "needle now"
		}, nil)
		if !obs.Candidate || !obs.Alive || obs.Started || obs.Consistent || !obs.SameFile || obs.Checkpoint() != nil {
			b.Fatalf("unexpected observation: %+v", obs)
		}
	}
}

func BenchmarkObservePluginTranscriptFileColdLargeHistory(b *testing.B) {
	_, anchor, _ := largeHistoryTranscript(b, 8<<20, receiptQueueLine("enqueue", "needle now"))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		obs := peer.ObservePluginTranscriptFile(anchor, "needle now")
		if !obs.Candidate || !obs.Seen || !obs.Alive || obs.Started || obs.Consistent || !obs.SameFile || obs.Checkpoint() != nil {
			b.Fatalf("unexpected observation: %+v", obs)
		}
	}
}

func BenchmarkObservePeerTranscriptFileColdLargeHistory(b *testing.B) {
	wire, err := peer.Message("session", "needle now")
	if err != nil {
		b.Fatal(err)
	}
	var msg struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(wire, &msg); err != nil {
		b.Fatal(err)
	}
	_, anchor, _ := largeHistoryTranscript(b, 8<<20, receiptQueueLine("enqueue", msg.Message.Content))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		obs := peer.ObservePeerTranscriptFile(anchor, "needle now")
		if !obs.Candidate || !obs.Seen || !obs.Alive || obs.Started || obs.Consistent || !obs.SameFile || obs.Checkpoint() != nil {
			b.Fatalf("unexpected observation: %+v", obs)
		}
	}
}

func BenchmarkPluginTranscriptCursorFirstPollLargeHistory(b *testing.B) {
	_, anchor, _ := largeHistoryTranscript(b, 8<<20, receiptQueueLine("enqueue", "needle now"))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		cursor := peer.NewPluginTranscriptCursor("needle now")
		obs := cursor.Observe(anchor)
		if !obs.Candidate || !obs.Seen || !obs.Alive || obs.Started || obs.Consistent || !obs.SameFile || obs.Checkpoint() != nil {
			b.Fatalf("unexpected observation: %+v", obs)
		}
	}
}

func BenchmarkObserveTranscriptFileCheckpointedLargeHistory(b *testing.B) {
	path := filepath.Join(b.TempDir(), "large-checkpointed.jsonl")
	if err := receiptWriteFile(path, receiptQueueLine("enqueue", "seed")); err != nil {
		b.Fatal(err)
	}
	// Grow the transcript to 8 MiB in bounded steps while advancing a verified checkpoint from byte 0.
	stepLine := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool-step","content":"` + strings.Repeat("A", 256<<10) + `"}]}}` + "\n"
	anchor := peer.NewTranscriptAnchor(path)
	if err := receiptWriteFile(path, stepLine); err != nil {
		b.Fatal(err)
	}
	seedObs := peer.ObservePluginTranscriptFile(anchor, "seed-noop")
	cp := seedObs.Checkpoint()
	if cp == nil || !seedObs.Consistent {
		b.Fatalf("expected seed checkpoint from %+v", seedObs)
	}
	for cp.Offset() < 8<<20 {
		stepAnchor := peer.NewTranscriptAnchor(path)
		stepAnchor.Checkpoint = cp
		if err := receiptWriteFile(path, stepLine); err != nil {
			b.Fatal(err)
		}
		stepObs := peer.ObservePluginTranscriptFile(stepAnchor, "step-noop")
		cp = stepObs.Checkpoint()
		if cp == nil || !stepObs.Consistent {
			b.Fatalf("expected stepped checkpoint from %+v", stepObs)
		}
	}
	nextAnchor := peer.NewTranscriptAnchor(path)
	nextAnchor.Checkpoint = cp
	enqueueOff := nextAnchor.Offset
	if err := receiptWriteFile(path, receiptQueueLine("enqueue", "needle now")); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		obs := peer.ObserveTranscriptFile(nextAnchor, func(offset int64, content string) bool {
			return offset == enqueueOff && content == "needle now"
		}, nil)
		if !obs.Candidate || !obs.Alive || obs.Started || !obs.Consistent || !obs.SameFile || obs.Checkpoint() == nil {
			b.Fatalf("unexpected observation: %+v", obs)
		}
	}
}
