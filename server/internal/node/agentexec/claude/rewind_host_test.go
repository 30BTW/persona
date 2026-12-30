package claude

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

type simRewindHost struct {
	sim  *claudeSim
	file *transcript.File
}

func (h *simRewindHost) ReadPane(_ context.Context, _ string) (string, error) {
	return h.sim.screen(), nil
}

func (h *simRewindHost) ReadInput(_ context.Context, _ string) (string, error) {
	return h.sim.screen(), nil
}

func (h *simRewindHost) SendKeys(_ context.Context, _ string, keys ...string) error {
	for _, key := range keys {
		h.sim.key(key)
	}
	return nil
}

func (h *simRewindHost) SendText(_ context.Context, _ string, text string) error {
	h.sim.mu.Lock()
	h.sim.text = append(h.sim.text, text)
	if h.sim.mode == "idle" {
		h.sim.box += text
	}
	h.sim.mu.Unlock()
	return nil
}

func (h *simRewindHost) Refusal(code, message, draft string) error {
	data := map[string]any{"delivered": "none"}
	if draft != "" {
		data["draft"] = draft
	}
	b, _ := json.Marshal(data)
	return &rpc.Error{Code: code, Message: message, Data: b}
}

func (h *simRewindHost) RewindFile(string) (*transcript.File, error) { return h.file, nil }
func (h *simRewindHost) AsListed(_, _ string, occurrence int, after *int) (int, *int) {
	return occurrence, after
}
func (h *simRewindHost) ForgetRewound(_, _ string, _ int, _ string) {}

func fastRewindTimings(t *testing.T) {
	t.Helper()
	tick, step, open, done, draft := rewindTick, rewindStepWait, rewindOpenWait, rewindDoneWait, rewindDraftWait
	rewindTick, rewindStepWait, rewindOpenWait, rewindDoneWait, rewindDraftWait =
		time.Millisecond, 60*time.Millisecond, 400*time.Millisecond, 400*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() {
		rewindTick, rewindStepWait, rewindOpenWait, rewindDoneWait, rewindDraftWait = tick, step, open, done, draft
	})
}

func threePrompts() []simPrompt {
	return []simPrompt{
		{"Append the line \"alpha\" to notes.txt. Reply with only: done", "No code changes"},
		{"Use the Edit tool (not Bash) to replace the line \"alpha\" in notes.txt with \"beta\". Reply with only: ok2", "notes.txt +1 -1"},
		{"Reply with only: ok5", "No code changes"},
	}
}

// The last prompt, conversation only: /rewind typed, opened, one Up, enter on the prompt and enter on the first
// restore choice; the restored prompt is cleared once.
func TestRewindConversationFlow(t *testing.T) {
	fastRewindTimings(t)
	sim := newClaudeSim(threePrompts()...)
	host := &simRewindHost{sim: sim}
	prompt, restore, codeRestored, inputCleared, err := Rewind(context.Background(), host, "s1", "w1:p1",
		"Reply with only: ok5", 1, intPtr(0), RewindRestoreConversation, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if prompt != "Reply with only: ok5" || restore != RewindRestoreConversation || codeRestored || !inputCleared {
		t.Fatalf("result %q %q %v %v", prompt, restore, codeRestored, inputCleared)
	}
	if got := sim.pressed(); got != "enter up enter enter ctrl+k ctrl+u" {
		t.Fatalf("keys %q", got)
	}
}

// When Claude restores nothing, an empty box is a successful end after the key-effect grace, without pressing clear.
func TestRewindEmptyBoxGrace(t *testing.T) {
	fastRewindTimings(t)
	sim := newClaudeSim(threePrompts()...)
	sim.restoreNothing = true
	host := &simRewindHost{sim: sim}
	started := time.Now()
	_, _, _, inputCleared, err := Rewind(context.Background(), host, "s1", "w1:p1",
		"Reply with only: ok5", 1, intPtr(0), RewindRestoreConversation, "", "")
	if err != nil || !inputCleared {
		t.Fatalf("inputCleared=%v err %v", inputCleared, err)
	}
	if elapsed := time.Since(started); elapsed < rewindStepWait {
		t.Fatalf("accepted the first empty read after %v, before the %v grace", elapsed, rewindStepWait)
	}
	if sim.box != "" || strings.Contains(sim.pressed(), "ctrl+k") {
		t.Fatalf("an empty box was cleared: box %q keys %q", sim.box, sim.pressed())
	}
}

// Once the final confirm leaves the panel open, the confirm key is never pressed again.
func TestRewindConfirmPressedOnceWhenPanelStaysOpen(t *testing.T) {
	fastRewindTimings(t)
	sim := newClaudeSim(threePrompts()...)
	sim.stuck = true
	host := &simRewindHost{sim: sim}
	_, _, _, _, err := Rewind(context.Background(), host, "s1", "w1:p1",
		"Reply with only: ok5", 1, intPtr(0), RewindRestoreConversation, "", "")
	if code := rewindErrorCode(t, err); code != RewindFailed {
		t.Fatalf("code %q err %v", code, err)
	}
	if got := sim.pressed(); got != "enter up enter enter" {
		t.Fatalf("keys %q", got)
	}
}

func intPtr(n int) *int { return &n }

func rewindErrorCode(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) {
		t.Fatalf("err is not *rpc.Error: %T %v", err, err)
	}
	return rpcErr.Code
}
