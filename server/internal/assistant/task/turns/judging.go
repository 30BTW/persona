package turns

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
)

// Judgments counts the done judgments of a task being made and holds the follow-ups that run once the last one has
// ended. Its mutex is a leaf: nothing is locked and no I/O is done while it is held. The gate is the service's own
// roundbind.Judging, shared with the task state; it is used only after the mutex is released.
type Judgments struct {
	mu  sync.Mutex
	out map[string]*judgmentOut
}

// judgmentOut counts the done judgments of a task being made, and what runs once the last one has ended.
type judgmentOut struct {
	n     int
	after []func()
}

// Begin marks a done judgment of todo as being made and returns the action that ends this one (the original defer). The
// mark is released before the gate runs the queued after-callbacks.
func (b *Judgments) Begin(todo string, gate *roundbind.Judging) func() {
	b.mu.Lock()
	o := b.out[todo]
	if o == nil {
		o = &judgmentOut{}
		roundbind.SetMapEntry(&b.out, todo, o)
	}
	o.n++
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		o.n--
		var after []func()
		if o.n == 0 {
			after, o.after = o.after, nil
			if b.out[todo] == o {
				delete(b.out, todo)
			}
		}
		b.mu.Unlock()
		if len(after) > 0 { // counted for the drain, and none run once stopped for good (stopTasks)
			gate.Go(context.Background(), todo, func(context.Context) {
				for _, f := range after {
					f()
				}
			})
		}
	}
}

// After leaves f to run once the done judgments of todo being made now have ended, and says whether one is; false: none
// is, and f is not kept.
func (b *Judgments) After(todo string, f func()) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	o := b.out[todo]
	if o == nil {
		return false
	}
	o.after = append(o.after, f)
	return true
}
