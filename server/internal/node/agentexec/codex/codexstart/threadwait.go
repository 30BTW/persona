package codexstart

import (
	"context"
	"fmt"
	"iter"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/screen"
)

// ThreadWaitPorts are the node boundaries the first-thread waiter needs. The
// node binds its rollout index, pane reads, key sending and claim registry.
type ThreadWaitPorts = threadWaitPorts

type threadWaitPorts struct {
	Poll        time.Duration
	MaxWait     time.Duration
	DialogPause time.Duration

	HomeBudget  func() time.Duration
	Homes       func(pane string) []string
	Rollouts    func(home string, by time.Time) []Rollout
	ThreadStart func(path string) (time.Time, string)
	PublicID    func(home, rawID string) string
	Claim       func(pane, id string) bool

	ReadPane       func(ctx context.Context, pane string) (string, error)
	StartupFailure func(ctx context.Context, pane, text string) error
	SendKeys       func(ctx context.Context, pane string, keys ...string) error
	SkipUpdateKeys func(text string) []string
	Sleep          func(ctx context.Context, d time.Duration) bool

	Now          func() time.Time
	EvalSymlinks func(path string) (string, error)
	// SameDir reports whether two cwd values identify the same directory. The node
	// supplies the OS-backed implementation so this core remains injectable.
	SameDir     func(left, right string) bool
	PaneIsCodex func(ctx context.Context, pane string) bool

	// SignInError is the coded refusal returned when the pane shows sign-in.
	SignInError error
	// HooksReviewError is the coded refusal returned when the pane pauses on
	// Codex's "Hooks need review" prompt before the composer or first turn.
	HooksReviewError error
	// StallError builds the coded stalled error for a Codex pane.
	StallError func(message string) error
}

// Rollout is the subset of the node's indexed rollout row the waiter compares.
// It is an alias over an unexported struct (codexdiscovery.Process pattern) so
// the library adds no exported-field record while the node builds keyed values.
type Rollout = rollout

type rollout struct {
	Path  string
	ID    string
	Cwd   string
	Mtime time.Time
}

// WaitThread polls rollouts and the pane screen until the launch's own thread
// is claimed, the screen reports a terminal failure/sign-in, or the budget
// expires. Cwd matches use the raw and symlink-resolved strings first, then the
// injected directory identity port. It is the faithful move of node waitCodexThread.
func WaitThread(ctx context.Context, pane, cwd, prompt string, began time.Time, p ThreadWaitPorts) (string, error) {
	now := p.Now
	if now == nil {
		now = time.Now
	}
	deadline := now().Add(p.MaxWait)
	matches := matchingRollouts(pane, cwd, prompt, began, p)
	// Use one clock for both the deadline and the next poll. Mixing in
	// wall time can leave the waiter spinning without observing cancellation.
	for left := deadline.Sub(now()); left > 0; left = deadline.Sub(now()) {
		wait := min(left, p.Poll)
		if wait > 0 && !p.Sleep(ctx, wait) {
			return "", ctx.Err()
		}
		// A matching rollout in this directory can belong to a concurrent
		// launch. Never adopt one over a live startup review.
		text, err := p.ReadPane(ctx, pane)
		if err == nil && screen.CodexHooksReview(text) {
			if p.HooksReviewError != nil {
				return "", PauseReview(text, p.HooksReviewError)
			}
			msg := i18n.T(i18n.Default, "node-codex-start.hooks_review")
			if p.StallError != nil {
				return "", p.StallError(msg)
			}
			return "", fmt.Errorf("%s", msg)
		}
		for id := range matches {
			if p.Claim(pane, id) {
				return id, nil
			}
		}
		if err != nil {
			continue
		}
		if err := p.StartupFailure(ctx, pane, text); err != nil {
			return "", err
		}
		if SignInScreen(text) {
			return "", p.SignInError
		}
		if keys := TrustKeys(text); keys != nil {
			_ = p.SendKeys(ctx, pane, keys...)
			if !p.Sleep(ctx, time.Second) {
				return "", ctx.Err()
			}
			continue
		}
		if keys := p.SkipUpdateKeys(text); keys != nil {
			_ = p.SendKeys(ctx, pane, keys...)
			_ = p.Sleep(ctx, p.DialogPause)
		}
	}
	message := i18n.T(i18n.From(ctx), "node-codex-start.thread_claim_timeout", i18n.Args{"seconds": p.MaxWait.Seconds()})
	if p.PaneIsCodex(ctx, pane) {
		return "", p.StallError(message)
	}
	return "", fmt.Errorf("%s", message)
}

func sameCwd(candidate, requested, resolved string, sameDir func(left, right string) bool) bool {
	if candidate == requested || candidate == resolved {
		return true
	}
	return sameDir != nil && (sameDir(candidate, requested) || sameDir(candidate, resolved))
}

func matchingRollouts(pane, cwd, prompt string, began time.Time, p ThreadWaitPorts) iter.Seq[string] {
	resolved := cwd
	if r, err := p.EvalSymlinks(cwd); err == nil {
		resolved = r
	}
	now := p.Now
	if now == nil {
		now = time.Now
	}
	return func(yield func(string) bool) {
		scanBy := now().Add(p.HomeBudget())
		for _, home := range p.Homes(pane) {
			for _, r := range p.Rollouts(home, scanBy) {
				if r.Mtime.Before(began.Add(-time.Second)) || !sameCwd(r.Cwd, cwd, resolved, p.SameDir) {
					continue
				}
				// A thread begun by this launch (not one resumed in the same
				// directory) whose first message is ours.
				at, first := p.ThreadStart(r.Path)
				if !at.Before(began.Add(-2*time.Second)) && strings.TrimSpace(first) == strings.TrimSpace(prompt) {
					id := p.PublicID(home, r.ID)
					if !yield(id) {
						return
					}
				}
			}
		}
	}
}
