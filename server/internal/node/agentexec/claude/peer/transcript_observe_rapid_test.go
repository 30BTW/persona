package peer_test

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"pgregory.net/rapid"
)

func TestObservePluginTranscriptFileFIFOProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		older := rapid.IntRange(0, 6).Draw(rt, "older")
		dequeues := rapid.IntRange(0, 8).Draw(rt, "dequeues")
		initial := make([]string, 0, older)
		for i := range older {
			initial = append(initial, receiptQueueLine("enqueue", fmt.Sprintf("OLDER-%d", i)))
		}
		path := receiptTranscript(t, initial...)
		anchor := peer.NewTranscriptAnchor(path)
		after := []string{receiptQueueLine("enqueue", "needle now")}
		for range dequeues {
			after = append(after, receiptQueueLine("dequeue", ""))
		}
		receiptAppend(t, path, after...)
		got := peer.ObservePluginTranscriptFile(anchor, "needle now")
		wantAlive := dequeues <= older
		if !got.Candidate || !got.Seen || !got.Consistent || !got.SameFile || got.Duplicate || got.Started || got.Alive != wantAlive {
			t.Fatalf("older=%d dequeues=%d observation=%+v, want alive=%v", older, dequeues, got, wantAlive)
		}
	})
}

func TestObservePluginTranscriptFileRemovalProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		older := rapid.IntRange(0, 5).Draw(rt, "older")
		removeOlder := rapid.Bool().Draw(rt, "removeOlder")
		initial := make([]string, 0, older)
		for i := range older {
			initial = append(initial, receiptQueueLine("enqueue", fmt.Sprintf("OLDER-%d", i)))
		}
		path := receiptTranscript(t, initial...)
		anchor := peer.NewTranscriptAnchor(path)
		after := []string{receiptQueueLine("enqueue", "needle now")}
		if removeOlder && older > 0 {
			after = append(after, receiptQueueLine("remove", "OLDER-0"))
		}
		receiptAppend(t, path, after...)
		got := peer.ObservePluginTranscriptFile(anchor, "needle now")
		if !got.Candidate || !got.Alive || !got.Consistent || !got.SameFile || got.Duplicate || got.Started {
			t.Fatalf("older=%d removeOlder=%v observation=%+v", older, removeOlder, got)
		}
	})
}
