package claude

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/screen"
)

// A multi-select question of Claude Code's AskUserQuestion read off the screen (screen.Dialog.Multi, 2.1.316):
// check boxes that a digit or enter toggles without moving the cursor — from an option's row: on the Submit row a
// digit does nothing, and on the free-text field ("Type something", which typing checks and clearing unchecks) it is
// typed as text —, a Submit / Next row under them, then
// a review tab ("1. Submit answers") once every question is answered. Keys sent together get lost, so it is answered
// one key at a time, the next only once the screen shows the effect of the one before: boxes ticked at the computer
// meanwhile and a cursor anywhere are taken as they are. A screen that did not change is no reason to press again: while
// herdr reads a full-screen program's history, keys arrive at once and the visible screen stays as it was (#45688). Measured in docs/integrations/claude-integration.md "Screen cards for multiselect questions".

// dialogStep is how long the TUI gets to take a key before the screen is read again.
const dialogStep = 350 * time.Millisecond

// AnswerWait is how long after an answer came in its keys may still wait for an effect that is not on the screen. It
// stays under the 15 s the manager waits for the answer (createScreenInteraction).
const AnswerWait = 14 * time.Second

// DialogPorts are what an answer needs of the terminal. Every one is set.
type DialogPorts = dialogPorts

type dialogPorts struct {
	// Read is the dialog on the screen, nil when there is none, herdr.ErrTruncated when it is too long to read whole.
	Read     func(ctx context.Context, pane string) (*screen.Dialog, error)
	SendKeys func(ctx context.Context, pane string, keys ...string) error
	SendText func(ctx context.Context, pane, text string) error
}

// multiMove is the next thing to do to bring a multi-select question to the answer: keys to press one by one, text
// to type into the free-text field (the cursor is on it), or submit (the cursor is on the Submit / Next row: enter).
type multiMove struct {
	keys   []string
	text   string
	submit bool
}

// nextMultiMove works out the next move from the dialog as it is now: want are the option keys to have checked, text
// what the free-text field should hold (empty: unchecked). An error when the dialog is not one it can answer.
func nextMultiMove(d *screen.Dialog, want map[string]bool, text string) (multiMove, error) {
	var field *screen.Option
	rows := []string{} // the cursor's rows top down: the options, the field, the Submit row
	for i := range d.Options {
		o := &d.Options[i]
		switch o.Kind {
		case screen.KindTypeSomething:
			field = o
		case screen.KindChat:
			continue
		}
		rows = append(rows, o.Key)
	}
	rows = append(rows, screen.CursorSubmit)
	at := slices.Index(rows, d.Cursor)
	if d.Cursor == "" {
		return multiMove{}, fmt.Errorf("没在终端上找到光标")
	}
	if at < 0 { // on "Chat about this", below the Submit row
		return multiMove{keys: []string{"up"}}, nil
	}
	onField := field != nil && d.Cursor == field.Key
	// A digit toggles its option only from an option's row: the field would take it as text, the Submit row ignores it.
	offOptions := onField || d.Cursor == screen.CursorSubmit
	for _, o := range d.Options {
		if o.Kind == "" && o.Checked != want[o.Key] {
			if offOptions {
				return multiMove{keys: []string{"up"}}, nil
			}
			return multiMove{keys: []string{o.Key}}, nil
		}
	}
	if field != nil {
		switch {
		case field.Text == text && field.Checked == (text != ""):
		case field.Text == "" && text == "": // ticked with nothing in it: untick
			if offOptions {
				return multiMove{keys: []string{"up"}}, nil
			}
			return multiMove{keys: []string{field.Key}}, nil
		case !onField:
			return multiMove{keys: []string{toward(at, slices.Index(rows, field.Key))}}, nil
		case field.Text != "":
			return multiMove{keys: []string{"ctrl+e", "ctrl+u"}}, nil // clearing unchecks it
		default:
			return multiMove{text: text}, nil // typing checks it
		}
	} else if text != "" {
		return multiMove{}, fmt.Errorf("这道题没有可以自己填写的一项")
	}
	if d.Cursor != screen.CursorSubmit {
		return multiMove{keys: []string{toward(at, len(rows)-1)}}, nil
	}
	return multiMove{submit: true}, nil
}

func toward(from, to int) string {
	if from < to {
		return "down"
	}
	return "up"
}

// AnswerMulti answers the multi-select question d, as just read from pane: the options in want checked and the rest not,
// the free-text field holding text, then Submit / Next; a review page that follows with every question answered is
// submitted too. Each key goes in once: when its effect is not on the screen by until, nothing more is pressed. pressed
// says that keys went in, or may have.
func AnswerMulti(ctx context.Context, pane string, d *screen.Dialog, want map[string]bool, text string, until time.Time, p DialogPorts) (pressed bool, err error) {
	for range 4*len(d.Options) + 8 { // each option, the field, the moves: never this many
		m, err := nextMultiMove(d, want, text)
		if err != nil {
			return pressed, err
		}
		pressed = true
		switch {
		case m.submit:
			if err := p.SendKeys(ctx, pane, "enter"); err != nil {
				return true, err
			}
			return true, p.submitReview(ctx, pane, d, until)
		case m.text != "":
			err = p.SendText(ctx, pane, m.text)
		default: // ctrl+e shows nothing by itself: the pair that clears the field is one move
			for i, k := range m.keys {
				if i > 0 {
					time.Sleep(dialogStep)
				}
				if err = p.SendKeys(ctx, pane, k); err != nil {
					break
				}
			}
		}
		if err != nil {
			return true, err
		}
		next, err := p.after(ctx, pane, until, func(now *screen.Dialog) bool { return !sameAnswer(now, d) })
		if errors.Is(err, errUnseen) {
			break
		}
		if err != nil {
			return true, err
		}
		if next == nil || next.Rev != d.Rev {
			return true, errors.New("作答到一半，终端上的对话框变了（电脑上有人在操作？），已经按下的键没有撤回：在电脑上看看")
		}
		d = next
	}
	return true, errors.New("没能在终端上勾好这些选项，停在了半路：在电脑上看看")
}

// sameAnswer: now is still the question d with the same boxes, text and cursor.
func sameAnswer(now, d *screen.Dialog) bool {
	return now != nil && now.Rev == d.Rev && now.Cursor == d.Cursor && slices.EqualFunc(now.Options, d.Options,
		func(a, b screen.Option) bool { return a.Checked == b.Checked && a.Text == b.Text })
}

// AfterAnswer follows the keys that picked option key of dialog d in pane: the last one of several questions brings up
// the review page, which is submitted. No other dialog has one, and the pick on the review page itself is the last key.
func AfterAnswer(ctx context.Context, pane string, d *screen.Dialog, key string, until time.Time, p DialogPorts) error {
	if o := d.Option(key); d.Review || len(d.Steps) == 0 || o == nil || o.Kind == screen.KindChat {
		return nil
	}
	return p.submitReview(ctx, pane, d, until)
}

// submitReview: after the last question of an AskUserQuestion with a tab bar is answered, Claude shows a review tab;
// with every question answered it is submitted ("1. Submit answers"), the answers having been given on the phone.
// One with a question left unanswered stays for its own card (it says which), and so does the next question. While
// neither was seen in place of answered, nothing is submitted and nothing says the answer arrived: an error.
func (p dialogPorts) submitReview(ctx context.Context, pane string, answered *screen.Dialog, until time.Time) error {
	d, err := p.after(ctx, pane, until, func(now *screen.Dialog) bool { return now != nil && now.Rev != answered.Rev })
	if errors.Is(err, herdr.ErrTruncated) { // a review page too long to read: not submitted unseen
		return errors.New("答案都选好了，但终端上的确认页太长，读不全，没有替你提交：在电脑上按「Submit answers」")
	}
	if err == nil && !d.Review && answered.Submit != "Submit" {
		return nil // the next question
	}
	if err != nil || !d.Review {
		return errors.New(i18n.T(i18n.From(ctx), "rpc-errors.dialog_review_unseen"))
	}
	if d.Incomplete || len(d.Options) == 0 || d.Options[0].Label != "Submit answers" {
		return nil
	}
	if err := p.SendKeys(ctx, pane, d.Options[0].Key); err != nil {
		return err
	}
	if _, err := p.after(ctx, pane, until, func(now *screen.Dialog) bool { return now == nil || !now.Review }); err != nil {
		return errors.New("按了「Submit answers」，确认页还在：在电脑上看看")
	}
	return nil
}

// errUnseen: the effect of a key was not on the screen in time.
var errUnseen = errors.New("the key's effect is not on the screen")

// after reads the dialog in pane every dialogStep after a key until seen says it shows the key's effect, and once at
// least. errUnseen when it does not by until.
func (p dialogPorts) after(ctx context.Context, pane string, until time.Time, seen func(now *screen.Dialog) bool) (*screen.Dialog, error) {
	for {
		select {
		case <-ctx.Done():
			return nil, errUnseen
		case <-time.After(dialogStep):
		}
		d, err := p.Read(ctx, pane)
		if err != nil {
			return nil, err
		}
		if seen(d) {
			return d, nil
		}
		if !time.Now().Before(until) {
			return nil, errUnseen
		}
	}
}
