package codexgoal

import (
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// wakeFenceTTL bounds a wake fence when the wait-cleared sync that removes it is lost (a manager
// restart drops the in-memory fence anyway). It covers the bounded wake recovery attempts.
const wakeFenceTTL = 10 * time.Minute

// wakeGenerationBase reduces a resume generation to the bare wait generation the pause sync
// carries. It strips the "wake:" resume namespace and any ":retryN" recovery suffix, so a retried
// wake fences the same underlying wait episode.
func wakeGenerationBase(generation string) string {
	generation = strings.TrimPrefix(generation, "wake:")
	if i := strings.LastIndex(generation, ":retry"); i >= 0 {
		suffix := generation[i+len(":retry"):]
		if suffix != "" && allDigits(suffix) {
			generation = generation[:i]
		}
	}
	return generation
}

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// wakeFence matches late pause syncs to the wake episode that resumed the goal.
type wakeFence struct {
	base    string
	expires time.Time
}

// WakeFenceBook holds the in-memory fences for confirmed wake resumes. A pause sync for the same
// base generation can still be in flight from a task write that raced the resume barrier; without
// the fence it re-pauses the goal 1-3 s into the wake turn (#30468). The zero book is ready to use.
type WakeFenceBook struct {
	mu     sync.Mutex
	fences map[assistantwire.SessionRef]wakeFence
}

// Arm records a confirmed resume for one wake generation.
func (b *WakeFenceBook) Arm(ref assistantwire.SessionRef, generation string, now time.Time) {
	base := wakeGenerationBase(generation)
	if base == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fences == nil {
		b.fences = map[assistantwire.SessionRef]wakeFence{}
	}
	b.fences[ref] = wakeFence{base: base, expires: now.Add(wakeFenceTTL)}
}

// Fenced reports whether a pause generation belongs to a just-resumed wake episode. An expired
// fence is removed and no longer blocks the pause.
func (b *WakeFenceBook) Fenced(ref assistantwire.SessionRef, generation string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	fence, ok := b.fences[ref]
	if !ok {
		return false
	}
	if now.After(fence.expires) {
		delete(b.fences, ref)
		return false
	}
	return fence.base == generation
}

// Clear drops the fence once the task snapshot leaves the wait, so the current wait state can
// re-assert the pause. It reports whether a fence was present.
func (b *WakeFenceBook) Clear(ref assistantwire.SessionRef) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.fences[ref]; !ok {
		return false
	}
	delete(b.fences, ref)
	return true
}

// PausedGoalWakeGuidance is the one-line protocol note appended to a wake that reaches a Codex goal
// still paused by the owner. It is English model-facing protocol text, like the wake wrapper itself.
const PausedGoalWakeGuidance = "Note: the Codex thread goal is paused, but a paused goal does not pause the task or cancel this message: continue the assigned work from its current state unless the owner explicitly asked to stop."

// AppendPausedGoalWakeGuidance adds the note idempotently so a retried/second send never duplicates it.
func AppendPausedGoalWakeGuidance(text string) string {
	if strings.Contains(text, PausedGoalWakeGuidance) {
		return text
	}
	return strings.TrimRight(text, "\n") + "\n" + PausedGoalWakeGuidance
}
