package claude

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/screen"
)

// PaneCheckOptions are the send-time box/dialog checks a Claude pane asks for.
// PaneCheckOptions is an alias of an unexported record: the node builds it and
// the domain rule counts only named records.
type PaneCheckOptions = paneCheckOptions

type paneCheckOptions struct {
	ClearDraft    string
	ReadBox       bool
	DismissNotice bool
	BoxByCaller   bool
	LockedSession string
}

// PaneCheckPorts are the node-owned terminal, dialog and draft effects the
// check needs. The node builds the refusals with its coded error vocabulary so
// every code, message and delivery marker stays unchanged.
// PaneCheckPorts is an alias of an unexported record; see PaneCheckOptions.
type PaneCheckPorts = paneCheckPorts

type paneCheckPorts struct {
	ReadANSI   func(ctx context.Context, pane, source string, lines int) (string, error)
	ReadPlain  func(ctx context.Context, pane, source string, lines int) (string, error)
	BottomRead func(ctx context.Context, pane string) (text string, colored bool, err error)
	SendKeys   func(ctx context.Context, pane string, keys ...string) error

	UnreadScreen      func(pane string, err error) error
	CloseNotices      func(ctx context.Context, pane, shown string, ansi bool) (string, error)
	CloseEffortPicker func(ctx context.Context, pane string, ansi bool) (string, error)

	OurInput        func(pane, box string) bool
	ClearWithdrawn  func(ctx context.Context, sessionID, pane, shown string) bool
	HoldsSuggestion func(ctx context.Context, pane, lockedSession string) bool
	Logf            func(format string, args ...any)
	ForgetDraft     func(pane string)

	// DialogRefusal builds the dialog refusal from a plain screen and whether
	// only its bottom rows were read.
	DialogRefusal func(plain string, whole bool) error
	// DraftRefusal builds the input_draft refusal with the box text.
	DraftRefusal      func(code, draft, clearable string) error
	PlainBoxRefusal   func(ctx context.Context, pane, shown, clearDraft string) error
	EffortPickerShown func(screenText string) bool
}

// CheckPane runs Claude's send-time box check: notices, the effort picker,
// withdrawn and typed drafts, and the clear-draft agreement. plain selects the
// host that reads screens without colors (Orca); the colored path handles the
// herdr/ConPTY read with colors.
func CheckPane(ctx context.Context, pane string, o PaneCheckOptions, p PaneCheckPorts, plain bool) error {
	if plain {
		return checkPlainPane(ctx, pane, o, p)
	}
	return checkColoredPane(ctx, pane, o, p)
}

func checkPlainPane(ctx context.Context, pane string, o PaneCheckOptions, p PaneCheckPorts) error {
	text, err := p.ReadPlain(ctx, pane, "visible", 60)
	if errors.Is(err, termherdr.ErrTerminalFinished) {
		return err
	}
	if err != nil && o.ReadBox {
		return p.UnreadScreen(pane, err)
	}
	if err == nil && o.DismissNotice {
		if text, err = p.CloseNotices(ctx, pane, text, false); err != nil {
			return err
		}
		// A /effort picker left open is a settings picker, not a question: Esc closes it with nothing changed.
		if p.EffortPickerShown(text) {
			if text, err = p.CloseEffortPicker(ctx, pane, false); err != nil {
				return err
			}
		}
	}
	if err == nil && screen.Choosing(text) {
		return p.DialogRefusal(text, true)
	}
	if !o.BoxByCaller {
		return p.PlainBoxRefusal(ctx, pane, text, o.ClearDraft)
	}
	return nil
}

func checkColoredPane(ctx context.Context, pane string, o PaneCheckOptions, p PaneCheckPorts) error {
	clearDraft := o.ClearDraft
	var unread error // why the last read failed (nil: it did not): it says nothing of the box
	cut := false     // … because herdr cut its every answer (herdr.ErrTruncated): it is there, the screen is not
	colored := false // the last read had colors: only they tell Claude's grey suggestion from a draft
	partial := false // the last read is the screen's bottom rows only (bottomRead): a dialog's head may be above them
	read := func() (string, error) {
		s, err := p.ReadANSI(ctx, pane, "visible", 60) // a big one in two smaller reads (spliceRead, #6039)
		colored = err == nil
		if err != nil && !errors.Is(err, termherdr.ErrTerminalFinished) {
			s, err = p.ReadPlain(ctx, pane, "visible", 60) // no colors: any text in the box counts as a draft
		}
		if errors.Is(err, termherdr.ErrTerminalFinished) {
			return "", err
		}
		partial = false
		if errors.Is(err, herdr.ErrTruncated) {
			// Cut without colors too: the bottom rows, when they show the box or a dialog (bottomRead).
			if b, c, readErr := p.BottomRead(ctx, pane); b != "" {
				s, err, colored, partial = b, nil, c, true
			} else if errors.Is(readErr, termherdr.ErrTerminalFinished) {
				return "", readErr
			}
		}
		unread, cut = err, errors.Is(err, herdr.ErrTruncated)
		return s, nil
	}
	shown, err := read()
	if err != nil {
		return err
	}
	if unread != nil && (o.ReadBox || cut) {
		return p.UnreadScreen(pane, unread)
	}
	// Only a whole screen tells a notice from a dialog whose head is above the bottom rows: Enter there would answer it.
	if o.DismissNotice && !partial {
		if shown, err = p.CloseNotices(ctx, pane, shown, true); err != nil {
			return err
		}
		// A /effort picker left open is a settings picker, not a question: Esc closes it with nothing changed.
		if p.EffortPickerShown(screen.Plain(shown)) {
			if _, err = p.CloseEffortPicker(ctx, pane, true); err != nil {
				return err
			}
			if shown, err = read(); err != nil {
				return err
			}
		}
	}
	code, in := screen.CheckClaude(shown)
	// What we typed a moment ago may still show while Claude takes it: wait for the box to empty rather than call our
	// own message a draft.
	for wait := time.Now().Add(2 * time.Second); code == screen.InputDraft && p.OurInput(pane, in.Text) && time.Now().Before(wait); {
		time.Sleep(100 * time.Millisecond)
		if shown, err = read(); err != nil {
			return err
		}
		code, in = screen.CheckClaude(shown)
	}
	// The words of a message Claude took back, still in its box: emptied first, or they would be glued to this one
	// (withdrawn.go). A draft edited at the computer is not those words, and is refused below as before.
	if code == screen.InputDraft && colored && !partial && p.ClearWithdrawn(ctx, o.LockedSession, pane, shown) {
		time.Sleep(150 * time.Millisecond)
		if shown, err = read(); err != nil {
			return err
		}
		code, in = screen.CheckClaude(shown)
		if unread != nil || partial || !colored || code == "" && !in.Box {
			return p.UnreadScreen(pane, errors.New("cannot verify empty input after withdrawal"))
		}
		if code == "" {
			p.Logf("session %s: emptied Claude's input box of the words it took back, before a send", o.LockedSession)
		}
	}
	// Read or drawn without colors (NO_COLOR), the box is asked: for a message only, never for a check of the node's own (#46483).
	if code == screen.InputDraft && (!colored || in.Colorless) && p.HoldsSuggestion(ctx, pane, o.LockedSession) {
		return nil
	}
	if code == screen.InputDraft && clearDraft != "" && in.Clearable == clearDraft {
		if err := p.SendKeys(ctx, pane, screen.ClearKeys...); err != nil {
			return p.DraftRefusal(code, in.Text, "")
		}
		p.ForgetDraft(pane) // the suggestion that comes back may read the same as the draft
		time.Sleep(150 * time.Millisecond)
		if shown, err = read(); err != nil {
			return err
		}
		code, in = screen.CheckClaude(shown)
		// The keys empty a draft and do nothing to a suggestion: the same text still there may be one in a style unknown here.
		same := in.Clearable == clearDraft
		if code == screen.InputDraft && (same || !colored || in.Colorless) && p.HoldsSuggestion(ctx, pane, o.LockedSession) {
			return nil
		}
		if same {
			in.Clearable = "" // a clear that has just failed is not offered again
		}
	}
	if unread != nil && (o.ReadBox || cut) {
		return p.UnreadScreen(pane, unread)
	}
	switch code {
	case screen.DialogOpen:
		if partial {
			return p.DialogRefusal(screen.Plain(shown), false)
		}
		return p.DialogRefusal(screen.Plain(shown), true)
	case screen.InputDraft:
		// What the box was drawn with, never its text: a style the reader takes for typed words shows here.
		p.Logf("send to %s refused: text in the box, read %s: %s", pane, map[bool]string{true: "with colors", false: "without colors"}[colored], screen.BoxStyle(shown))
		return p.DraftRefusal(code, in.Text, in.Clearable)
	}
	return nil
}
