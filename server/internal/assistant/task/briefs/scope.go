package briefs

import "context"

// ScopeStepResult is what the root's post-commit step reports.
type ScopeStepResult struct {
	titleFailed bool
	err         error
}

// NewScopeStepResult reports the post-commit step outcome; a failed title edit asks the book to roll back the event.
func NewScopeStepResult(titleFailed bool, err error) ScopeStepResult {
	return ScopeStepResult{titleFailed: titleFailed, err: err}
}

// RunScope is the single ordered transition for a scope/estimate change: it holds the transition lock from the
// moment open finds the brief through the durable append and the caller's post-commit step (title edit, reopen,
// supervision propagation). A concurrent scope cannot commit between another's commit and propagation.
//
// open reads the to-do again and returns its brief, creating a missing one: under the lock, two scope changes at once
// share one brief. prepare builds the event from that brief and performs root-only validation; proceed=false means
// "nothing to change" (the caller owns its own sentinel). step performs root side effects while the lock is held.
// The callbacks may read the book, Create and Link. They must not start another transition (a Record method, SetResult,
// MarkOverdue, RunScope or Unlink with an event): the transition lock is not reentrant.
func (b *Book) RunScope(
	ctx context.Context, h Host,
	open func() (TaskBrief, error),
	prepare func(current TaskBrief) (ev BriefEvent, proceed bool, err error),
	step func(v TaskBrief, todoIDs []string) ScopeStepResult,
) (TaskBrief, bool, error) {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()

	current, err := open()
	if err != nil {
		return TaskBrief{}, false, err
	}
	ev, proceed, err := prepare(current)
	if err != nil {
		return current, false, err
	}
	if !proceed {
		return current, false, nil
	}

	v, changed, err := b.changeLocked(ctx, h, current.ID, func(tb *Entry) bool {
		tb.st.Log = append(tb.st.Log, ev)
		return true
	})
	if err != nil {
		return v, false, err
	}

	result := step(v, b.Todos(v.ID))
	if result.titleFailed {
		_, _, rbErr := b.changeLocked(ctx, h, v.ID, func(tb *Entry) bool {
			n := len(tb.st.Log)
			if n > 0 {
				last := tb.st.Log[n-1]
				if last.At.Equal(ev.At) && last.Todo == ev.Todo && last.TitleTo == ev.TitleTo {
					tb.st.Log = tb.st.Log[:n-1]
					return true
				}
			}
			return false
		})
		if rbErr != nil {
			h.BriefLogf("task %s: scope: rollback brief after title update failure: %v", ev.Todo, rbErr)
		}
		return v, false, result.err
	}
	if result.err != nil {
		return v, changed, result.err
	}
	return v, changed, nil
}
