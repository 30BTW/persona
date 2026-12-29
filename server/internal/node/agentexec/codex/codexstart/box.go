package codexstart

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/screen"
)

// WaitBox stops before answering any choice when the user needs to review
// hooks. Only a running Codex with no blocking dialog can return late.
func WaitBox(ctx context.Context, pane string, maxWait time.Duration, p ThreadWaitPorts, answer func(context.Context, string, string) bool, late error, adopted bool, refuse func(string, string, i18n.Args) error) error {
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(time.Until(deadline), p.Poll)):
		}
		text, err := p.ReadPane(ctx, pane)
		if err != nil {
			continue
		}
		if err := p.StartupFailure(ctx, pane, text); err != nil {
			return err
		}
		if SignInScreen(text) { // no input box comes before someone signs in (codex_start.go)
			return p.SignInError
		}
		if screen.CodexHooksReview(text) {
			return PauseReview(text, p.HooksReviewError)
		}
		if answer(ctx, pane, text) {
			continue
		}
		if screen.ReadCodex(text).View == screen.CodexComposer && !codexask.LoadingRE.MatchString(text) {
			return nil
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.PaneIsCodex(ctx, pane) {
		return late
	}
	args := i18n.Args{"seconds": maxWait.Seconds()}
	code := "codex_no_box"
	key := "node-codex-start.no_box"
	if adopted { // Run Agent Here (#5504) leaves the user's pane open.
		code = "codex_no_box_here"
		key = "node-codex-start.no_box_here"
	}
	return refuse(code, i18n.T(i18n.Default, key, args), args)
}
