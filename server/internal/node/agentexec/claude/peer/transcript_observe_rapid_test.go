package peer_test

import (
	"encoding/json"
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

func TestObserveTranscriptFileAbsorptionAttributionProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		olderCount := rapid.IntRange(0, 5).Draw(rt, "olderCount")
		initial := make([]string, 0, olderCount)
		for i := range olderCount {
			initial = append(initial, receiptQueueLine("enqueue", fmt.Sprintf("OLDER-%d", i)))
		}
		path := receiptTranscript(t, initial...)
		anchor := peer.NewTranscriptAnchor(path)

		type modelSlot struct {
			key     string
			cand    bool
			started bool
		}
		slots := make([]modelSlot, 0, olderCount+1)
		for i := range olderCount {
			slots = append(slots, modelSlot{key: fmt.Sprintf("OLDER-%d", i)})
		}
		slots = append(slots, modelSlot{key: "needle now", cand: true})
		var popped []modelSlot

		after := []string{receiptQueueLine("enqueue", "needle now")}
		wantStarted := false

		steps := rapid.IntRange(1, 10).Draw(rt, "steps")
		for step := range steps {
			op := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("op-%d", step))
			switch op {
			case 0: // dequeue front
				after = append(after, receiptQueueLine("dequeue", ""))
				if len(slots) > 0 {
					front := slots[0]
					slots = slots[1:]
					if !front.started {
						popped = append(popped, front)
					}
				}
			case 1: // absorb an older entry via queued_command or user
				if olderCount == 0 {
					continue
				}
				idx := rapid.IntRange(0, olderCount-1).Draw(rt, fmt.Sprintf("olderIdx-%d", step))
				key := fmt.Sprintf("OLDER-%d", idx)
				asUser := rapid.Bool().Draw(rt, fmt.Sprintf("asUser-%d", step))
				after = append(after, rapidStartLine(key, asUser))
				matched := false
				for i, p := range popped {
					if p.key == key {
						popped = append(popped[:i], popped[i+1:]...)
						if p.cand {
							wantStarted = true
						}
						matched = true
						break
					}
				}
				if !matched {
					for i := range slots {
						if !slots[i].started && slots[i].key == key {
							slots[i].started = true
							if slots[i].cand {
								wantStarted = true
							}
							matched = true
							break
						}
					}
				}
				if !matched {
					wantStarted = true
				}
			case 2: // absorb candidate itself
				asUser := rapid.Bool().Draw(rt, fmt.Sprintf("candUser-%d", step))
				after = append(after, rapidStartLine("needle now", asUser))
				wantStarted = true
				for i, p := range popped {
					if p.cand {
						popped = append(popped[:i], popped[i+1:]...)
						break
					}
				}
				for i := range slots {
					if slots[i].cand {
						slots[i].started = true
						break
					}
				}
			case 3: // unattributable start record fails closed
				after = append(after, rapidStartLine("UNTRACKED-PROMPT", false))
				wantStarted = true
			case 4: // task notification or tool_result noise
				if rapid.Bool().Draw(rt, fmt.Sprintf("noiseKind-%d", step)) {
					after = append(after, `{"type":"attachment","attachment":{"type":"queued_command","commandMode":"task-notification","prompt":"<task-notification>done</task-notification>"}}`+"\n")
				} else {
					after = append(after, `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`+"\n")
				}
			}
		}

		receiptAppend(t, path, after...)
		got := peer.ObservePluginTranscriptFile(anchor, "needle now")
		wantAlive := false
		for _, s := range slots {
			if s.cand {
				wantAlive = true
				break
			}
		}
		if !got.Candidate || !got.Seen || !got.Consistent || !got.SameFile || got.Duplicate {
			t.Fatalf("unexpected observation metadata: %+v", got)
		}
		if got.Alive != wantAlive || got.Started != wantStarted {
			t.Fatalf("got alive=%v started=%v, want alive=%v started=%v (obs=%+v)", got.Alive, got.Started, wantAlive, wantStarted, got)
		}
	})
}

func TestObserveTranscriptFileCheckpointEquivalenceProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		preCount := rapid.IntRange(0, 4).Draw(rt, "preCount")
		initial := make([]string, 0, preCount*2)
		for i := range preCount {
			initial = append(initial,
				`{"type":"progress","note":"filler"}`+"\n",
				receiptQueueLine("enqueue", fmt.Sprintf("PRE-%d", i)),
			)
		}
		path := receiptTranscript(t, initial...)
		anchor1 := peer.NewTranscriptAnchor(path)
		midOps := rapid.IntRange(1, 5).Draw(rt, "midOps")
		mid := []string{receiptQueueLine("enqueue", "mid-send")}
		for i := range midOps {
			switch rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("midOp-%d", i)) {
			case 0:
				mid = append(mid, receiptQueueLine("dequeue", ""))
			case 1:
				mid = append(mid, receiptQueueLine("enqueue", fmt.Sprintf("MID-%d", i)))
			case 2:
				mid = append(mid, `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"ok"}]}}`+"\n")
			}
		}
		receiptAppend(t, path, mid...)
		obs1 := peer.ObservePluginTranscriptFile(anchor1, "mid-send")
		cp := obs1.Checkpoint()
		if cp == nil {
			t.Fatalf("expected non-nil checkpoint from obs1=%+v", obs1)
		}

		anchor2 := peer.NewTranscriptAnchor(path)
		tail := []string{receiptQueueLine("enqueue", "final-needle")}
		tailDequeues := rapid.IntRange(0, 4).Draw(rt, "tailDequeues")
		for range tailDequeues {
			tail = append(tail, receiptQueueLine("dequeue", ""))
		}
		receiptAppend(t, path, tail...)

		cold := peer.ObservePluginTranscriptFile(anchor2, "final-needle")
		warmAnchor := anchor2
		warmAnchor.Checkpoint = cp
		warm := peer.ObservePluginTranscriptFile(warmAnchor, "final-needle")
		if warm.Candidate != cold.Candidate || warm.Seen != cold.Seen || warm.Alive != cold.Alive ||
			warm.Started != cold.Started || warm.Duplicate != cold.Duplicate ||
			warm.Consistent != cold.Consistent || warm.SameFile != cold.SameFile {
			t.Fatalf("checkpointed obs %+v != cold obs %+v", warm, cold)
		}
	})
}

func rapidStartLine(text string, asUser bool) string {
	if asUser {
		raw, _ := json.Marshal(map[string]any{
			"type":    "user",
			"origin":  map[string]any{"kind": "human"},
			"message": map[string]any{"role": "user", "content": text},
		})
		return string(raw) + "\n"
	}
	raw, _ := json.Marshal(map[string]any{
		"type": "attachment",
		"attachment": map[string]any{
			"type":        "queued_command",
			"commandMode": "prompt",
			"prompt":      text,
		},
	})
	return string(raw) + "\n"
}
