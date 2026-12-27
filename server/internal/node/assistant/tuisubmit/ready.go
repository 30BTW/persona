package tuisubmit

import (
	"context"
	"fmt"
	"time"
)

type refusalFn func(ctx context.Context) (code string, err error)

// waitTypeable waits until the pane's input box may take a paste, bounded by
// timeout. A draft already in the box is a previous message whose Enter was
// lost: after it has held for grace, Enter sends it first (the legacy
// recovery behaviour, kept so a stuck pre-existing draft is not pasted over).
func waitTypeable(ctx context.Context, p Pane, target string, check refusalFn, timeout, grace, poll time.Duration) error {
	return waitTypeableWithClock(ctx, p, target, check, timeout, grace, poll, time.Now, func(ctx context.Context, d time.Duration) error {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			return nil
		}
	})
}

func waitTypeableWithClock(
	ctx context.Context,
	p Pane,
	target string,
	check refusalFn,
	timeout, grace, poll time.Duration,
	now func() time.Time,
	wait func(context.Context, time.Duration) error,
) error {
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	if grace <= 0 {
		grace = 3 * time.Second
	}
	if poll <= 0 {
		poll = 300 * time.Millisecond
	}
	deadline := now().Add(timeout)
	draftSince := time.Time{}
	for {
		code, err := check(ctx)
		if err != nil {
			return err
		}
		if code == "" {
			return nil
		}
		if code == "input_draft" {
			cur := now()
			if draftSince.IsZero() {
				draftSince = cur
			} else if cur.Sub(draftSince) > grace {
				_ = p.Keys(ctx, target, "enter")
				draftSince = time.Time{}
			}
		} else {
			draftSince = time.Time{}
		}
		if now().After(deadline) {
			return fmt.Errorf("the input box did not take a message within %s (%s)", timeout, code)
		}
		if err := wait(ctx, poll); err != nil {
			return err
		}
	}
}
