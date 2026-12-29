package compactliveness

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/screen"
)

// SkipUpdateKeys returns the keys that skip Codex's update offer on screen
// text. Its "› 1. Update now" row can pass for the input box's prompt, and that
// is how a /compact once picked Update now and quit Codex (#11316). It is the
// pure move of the node path's codexUpdateOfferKeys: an "Update available"
// screen with the three known choices is safe to skip with Esc.
func SkipUpdateKeys(text string) []string {
	if !strings.Contains(screen.Plain(text), "Update available") {
		return nil
	}
	d := screen.ParseDialog(text)
	if d == nil || len(d.Options) != 3 {
		return nil
	}
	if first := d.Options[0].Label; (first == "Update now" || strings.HasPrefix(first, "Update now (")) &&
		d.Options[1].Label == "Skip" && d.Options[2].Label == "Skip until next version" {
		return []string{"escape"}
	}
	return nil
}

// StartupScreen reads a Codex pane's visible text for what stands before its
// input box: the keys that skip its update offer, else the first line of any
// other dialog with numbered options, else neither.
func StartupScreen(text string) (skip []string, dialog string) {
	if keys := SkipUpdateKeys(text); keys != nil {
		return keys, ""
	}
	if d := screen.ParseDialog(text); d != nil && len(d.Options) > 0 {
		head := d.Options[0].Label
		if q := strings.TrimSpace(d.Question); q != "" {
			head = q
		}
		return nil, ClipLine(head, 120)
	}
	return nil, ""
}

// ClipLine is s on one line, at most n runes.
func ClipLine(s string, n int) string {
	if n <= 0 {
		return ""
	}
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// WaitCodexComposerReady waits until a terminal Codex TUI shows an empty
// composer, skipping its update offer or failing closed on open dialogs, drafts,
// or confirmed terminal exit.
func WaitCodexComposerReady(
	ctx context.Context,
	poll, composerWait, dialogPause time.Duration,
	goneTicks int,
	live func() bool,
	observeGone func(context.Context) Observation,
	readVisible func(context.Context) (string, error),
	sendKeys func(context.Context, ...string) error,
	readScreen func(context.Context) (screen.CodexScreen, error),
	onExit func(context.Context) error,
	onSkippedUpdate func(),
	draftErr func(string) error,
) error {
	wait, cancel := context.WithTimeout(ctx, composerWait)
	defer cancel()
	tick := time.NewTicker(poll)
	defer tick.Stop()
	gone := NewTracker(goneTicks)
	for {
		if !live() {
			if gone.Observe(observeGone(wait)) {
				return NewConfirmedQuitError(onExit(ctx))
			}
			select {
			case <-wait.Done():
				return fmt.Errorf("its Codex did not show its input box within %s", composerWait)
			case <-tick.C:
			}
			continue
		}
		gone = NewTracker(goneTicks)
		if text, err := readVisible(wait); err == nil {
			switch skip, dialog := StartupScreen(text); {
			case skip != nil:
				if err := sendKeys(wait, skip...); err != nil {
					return fmt.Errorf("could not skip Codex's update offer: %w", err)
				}
				if onSkippedUpdate != nil {
					onSkippedUpdate()
				}
				sleepCtx(wait, dialogPause)
				continue
			case dialog != "":
				return fmt.Errorf("/compact was not typed: a dialog is open in its terminal (%s)", dialog)
			}
		}
		if sc, err := readScreen(wait); err == nil && sc.View == screen.CodexComposer {
			if sc.Draft != "" {
				return fmt.Errorf("/compact was not typed: %w", draftErr(sc.Draft))
			}
			return nil
		} else if err == nil && (sc.View == screen.CodexApproval || sc.View == screen.CodexQuestion || sc.View == screen.CodexDialog) {
			return fmt.Errorf("/compact was not typed: a dialog is open in its terminal")
		}
		select {
		case <-wait.Done():
			return fmt.Errorf("its Codex did not show its input box within %s", composerWait)
		case <-tick.C:
		}
	}
}

// SettleCodexStartup skips Codex's update offer if it shows shortly after
// start/resume, stopping as soon as the composer appears or startupLook expires.
func SettleCodexStartup(
	ctx context.Context,
	startupLook, step time.Duration,
	readVisible func(context.Context) (string, error),
	sendKeys func(context.Context, ...string) error,
	onSkipped func(),
) {
	look, cancel := context.WithTimeout(ctx, startupLook)
	defer cancel()
	for {
		if text, err := readVisible(look); err == nil {
			if keys := SkipUpdateKeys(text); keys != nil {
				if err := sendKeys(look, keys...); err == nil && onSkipped != nil {
					onSkipped()
				}
				return
			}
			if screen.ReadCodex(text).View == screen.CodexComposer {
				return
			}
		}
		if !sleepCtx(look, step) {
			return
		}
	}
}
