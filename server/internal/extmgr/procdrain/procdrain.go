// Package procdrain asks an extension's running program to finish what it is doing: for a drain the owner or the
// manager's shutdown asks for, and before a program is replaced by a new run of the same extension.
//
//persona:layer application
package procdrain

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
)

// Program is a running program; *host.Proc is one. Drain answers supported false, at once, for a program that does not
// run or does not know the call.
type Program interface {
	Drain(context.Context, extension.DrainParams) (res extension.DrainResult, supported bool, err error)
}

// RestartReason is the reason a program is told when it drains before a new run of it.
const RestartReason = "restart"

// RestartWait is how long a program may take to finish before a new run of it. The longest known need is a meeting's
// last sentences: the built-in voice job hears 3 seconds more and waits up to 5 for its replies (trSettle, trReplyWait),
// and the recording extension gives its jobs three quarters of the time it is given. A program that is done sooner is
// not waited for. A variable for the tests.
var RestartWait = 12 * time.Second

// Run sends the program req's action and, for a drain, asks for its status until it is safe to stop or ctx, which has a
// deadline, ends. What it answered is in item.
func Run(ctx context.Context, p Program, req extwire.ExtensionDrainRequest, item *extwire.ExtensionDrainItem) {
	deadline, _ := ctx.Deadline()
	params := extension.DrainParams{Action: req.Action, Reason: req.Reason}
	for {
		params.TimeoutMS = max(1, int(time.Until(deadline).Milliseconds()))
		result, supported, err := p.Drain(ctx, params)
		if err != nil {
			item.Supported = supported
			item.Error = err.Error()
			item.TimedOut = errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded)
			return
		}
		if !supported {
			if item.Supported {
				item.Error = "drain status unavailable"
			}
			return
		}
		item.Result, item.Supported = result, true
		if req.Action != extension.DrainActionDrain || result.SafeToCutover && !result.Committing {
			return
		}
		params.Action = extension.DrainActionStatus
		select {
		case <-ctx.Done():
			item.Error = ctx.Err().Error()
			item.TimedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// BeforeRestart lets p, the program of the extension as it was started, finish before a run of the extension as it is
// now replaces it, at most RestartWait. Whatever comes of it, the caller goes on: it returns why it did not finish, ""
// when it did or was not asked. The caller holds no lock and has revoked nothing yet.
//
// A program that drained takes no more work until it is told to resume, so p must be stopped then, by the caller or by
// whoever takes p over meanwhile. An extension whose program the caller may keep after all, because something else it
// does first can fail, must therefore not declare writer_drain: it is not asked, and nothing here knows it by name.
func BeforeRestart(ctx context.Context, p Program, started, now *extension.Extension) string {
	if !mayFinish(started, now) {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, RestartWait)
	defer cancel()
	var item extwire.ExtensionDrainItem
	Run(ctx, p, extwire.ExtensionDrainRequest{Action: extension.DrainActionDrain, Reason: RestartReason}, &item)
	return item.Error
}

// mayFinish says whether the running program keeps what it was given while it finishes: only one that declares that it
// drains (upgrade.writer_drain), and only when the extension is still on with all it had. One that was switched off,
// uninstalled, or lost a permission or a contribution stops at once.
func mayFinish(started, now *extension.Extension) bool {
	return started != nil && now != nil && started.Manifest.WriterDrainRequired() &&
		now.Record.Enabled && now.Problem == "" &&
		now.Record.Granted.Covers(started.Record.Granted) &&
		!slices.ContainsFunc(now.Record.DisabledContributions, func(c string) bool {
			return !slices.Contains(started.Record.DisabledContributions, c)
		})
}
