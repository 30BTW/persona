package node

import (
	"context"
	"errors"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/screen"
)

// A message to a Codex in a terminal on Windows (#19710). The terminal there (ConPTY, under Orca and herdr alike)
// hands Codex a paste as key presses, and Codex gathers them into one paste only once they stop coming: an Enter that
// comes among them goes into the paste instead of submitting it. The pure paste/wait/BoxShows state machine lives in
// agentexec/codex/codexstart; this file binds the node's terminal, clock and localization ports.

// codexWaitsForPaste: a Codex send pastes and presses Enter itself, once the box shows the paste (Windows:
// keysPaste). Elsewhere a terminal delivers the paste whole and the host's prompt goes in as before. A var for tests.
var codexWaitsForPaste = keysPaste

// keysPaste: this system's terminals hand a program a paste as key presses (Windows' ConPTY).
func keysPaste() bool { return runtime.GOOS == "windows" }

// codexPasteShowBase is how long the box may take to show a paste, and codexPastePerRune the time added for each
// character of it: Windows took about 0.8 ms a character to show a paste of 800 (Orca 1.4.287, Codex 0.164); twice
// that keeps room for a busier machine. Vars for tests.
var (
	codexPasteShowBase = 2 * time.Second
	codexPastePerRune  = 2 * time.Millisecond
)

// codexPasteSubmit pastes text into Codex's box (checked empty by codexReady) and presses Enter once, when two looks in
// a row show all of it there (codexstart.BoxShows): the keys have stopped coming, so the Enter is not taken into the
// paste. If the box does not show the text in time, nothing is pressed and delivery is unknown.
func (n *Node) codexPasteSubmit(ctx context.Context, pane, text string) error {
	return codexstart.PasteSubmit(ctx, pane, text, codexstart.PasteSubmitPorts{
		SendText:      n.sendText,
		SendKeys:      n.sendKeys,
		Paste:         func(s string) string { return pasteStart + s + pasteEnd },
		InertControls: inertControls,
		Screen:        n.codexScreen,
		OnError: func(pane string, err error) {
			if errors.Is(err, errTerminalFinished) {
				n.refreshFinishedHerdrPane(pane)
			}
		},
		Uncertain: uncertain,
		PasteUnseen: func(ctx context.Context, wait time.Duration) error {
			return errors.New(i18n.T(i18n.From(ctx), "node-terminal-input.codex_paste_unseen",
				i18n.Args{"seconds": max(1, int(wait.Round(time.Second).Seconds()))}))
		},
		Wait:     sleepCtx,
		ShowWait: codexstart.PasteShowWait(text, codexPasteShowBase, codexPastePerRune),
		Step:     codexStep,
	})
}

// typeCodexFirst handles only startup, including a waiting row's first message.
// The skip/replay state machine lives in codexstart.FirstInput; this method
// binds the node's pane, screen and localization boundaries.
func (n *Node) typeCodexFirst(ctx context.Context, pane, prompt string) error {
	return codexstart.FirstInput(ctx, pane, prompt, codexstart.FirstInputPorts{
		Ready: func(ctx context.Context, pane string) error { return n.codexReady(ctx, pane, true) },
		ReadVisible: func(ctx context.Context, pane string) (string, error) {
			return n.readPane(ctx, pane, "visible", screen.DialogLines)
		},
		SkipUpdateKeys: codexask.SkipUpdateKeys,
		SendKeys:       n.sendKeys,
		SendText:       n.sendText,
		Paste:          func(prompt string) string { return pasteStart + prompt + pasteEnd },
		InertControls:  inertControls,
		Screen:         n.codexScreen,
		Uncertain:      uncertain,
		PromptUnconfirmed: func(view string) error {
			return uncertain(errors.New(i18n.T(i18n.Default, "node-codex-start.paste_unconfirmed", i18n.Args{"view": view})))
		},
		Wait:           sleepCtx,
		ConfirmTimeout: 4*time.Second + codexDialogPause,
		DialogPause:    codexDialogPause,
		Step:           codexStep,
	})
}

// The refusal cadence constant and line renderer live in
// agentexec/codex/codexdaemon (RejectEvery / RejectLine, W10-1a2). This file
// keeps the registry mutex-owned entry points; the transition book is the
// codexdaemon.RejectLog held by codexRegistry.

// noteRejected records that a handshake to endpoint was refused with status at at, and returns the lines to log:
// the first refusal of an (endpoint, status) at once; then one line on the first refusal at least
// codexdaemon.RejectEvery after the previous line; on a status change, a flush of the old status's pending count
// (with its own last_at) and the new status's first line. Callers hold r.mu.
func (r *codexRegistry) noteRejected(endpoint string, status int, at time.Time) []string {
	return r.rejectLog.NoteRejected(endpoint, status, at)
}

// noteReached forgets endpoint's refusals: its handshake went through. Callers hold r.mu.
func (r *codexRegistry) noteReached(endpoint string) {
	r.rejectLog.NoteReached(endpoint)
}
