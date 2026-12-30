package modelpool

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// The keys that change the permission mode and the effort of a running Claude Code. What to press, when to wait, what a
// screen means and which refusal it makes is decided here; the terminal itself is the caller's.

// ModeKeys is the terminal a change of mode presses keys in. An error it returns is the answer to the change as it is.
type ModeKeys interface {
	ReadPane(ctx context.Context, pane string) (string, error)
	SendKeys(ctx context.Context, pane string, keys ...string) error
	// AwaitingInput says that the session in pane waits for its user: a key would answer for them.
	AwaitingInput(pane string) bool
	Logf(format string, args ...any)
}

// EffortKeys is the terminal the /effort picker is driven in.
type EffortKeys interface {
	ModeKeys
	SendText(ctx context.Context, pane, text string) error
	HostPrompt(ctx context.Context, pane, text string) error
	ReadBox(ctx context.Context, pane string) (Box, error)
	// DialogRefusal is how the node refuses for the dialog that a plain screen shows.
	DialogRefusal(plain string) error
}

// ErrEffortPickerNotOpen reports that the /effort picker never appeared on screen.
var ErrEffortPickerNotOpen = errors.New("没打开思考强度的选择器（这个 Claude Code 版本可能不支持 /effort）")

// ErrEffortPickerStuck reports that the /effort picker stayed on screen after confirming or cancelling.
var ErrEffortPickerStuck = errors.New("思考强度的选择器没有关闭，已取消")

// Box is the typed state of Claude Code's input box as the TUI effort/mode
// engines need it. Its fields stay unexported: node builds it through NewBox
// and the engine reads it through accessors, so no raw box shape crosses the
// port as an exported record.
type Box struct {
	text    string
	draft   bool
	seen    bool
	plain   bool
	unclear bool
}

// NewBox builds a Box from the node's box probe result.
func NewBox(text string, draft, seen, plain, unclear bool) Box {
	return Box{text: text, draft: draft, seen: seen, plain: plain, unclear: unclear}
}

// Text is the box's shown text.
func (b Box) Text() string { return b.text }

// Draft reports that the box holds text the command must not be typed over.
func (b Box) Draft() bool { return b.draft }

// Seen reports the box was read with colors and identified directly.
func (b Box) Seen() bool { return b.seen }

// Plain reports the box was read without colors and judged by its words.
func (b Box) Plain() bool { return b.plain }

// Unclear reports the probe could not tell a draft from a suggestion.
func (b Box) Unclear() bool { return b.unclear }

// refuse is a refusal of a change of settings. It says that nothing of the change was delivered; a request that had
// changed something before it says so itself (PartialModesErr).
func refuse(code, message string, data refusalData) error {
	data.Delivered = "none"
	return &rpc.Error{Code: code, Message: message, Data: rawJSON(data)}
}

func draftRefusal(key, text string) error {
	text = ClipDraft(text)
	return &rpc.Error{Code: screen.InputDraft, Message: i18n.T(i18n.Default, key, i18n.Args{"draft": text}), Data: rawJSON(struct {
		Delivered string `json:"delivered"`
		Draft     string `json:"draft"`
	}{"none", text})}
}

// InputDraftRefusal refuses to type what ("effort", "speed") over the text in box.
func InputDraftRefusal(what string, box Box) error {
	if box.unclear {
		return UnclearBoxRefusal(box.text)
	}
	return draftRefusal(InputDraftRefusalKey(what, box.plain), box.text)
}

// UnclearBoxRefusal refuses to type over text that may be a draft or Claude's own suggestion.
func UnclearBoxRefusal(text string) error { return draftRefusal("rpc-errors.input_box_unclear", text) }

// EffortPickerDefaultHint is the hint under the /effort picker's marker when it
// sits on the model's default level.
const EffortPickerDefaultHint = "The default effort for this model"

// tuiModeLook is the wait before each look at the footer after shift+tab. Claude Code has usually redrawn it by then.
const tuiModeLook = 350 * time.Millisecond

// tuiModeUnseen is how long one change of mode waits, beyond the look after each key, for effects not on the screen yet.
// herdr reads a full-screen program's history by scrolling it, for up to about 15 s, and until then the visible screen
// reads as it was before, though keys arrive at once (#45688): one such read is waited out. The caller that waits the
// shortest is the watch of a plan approved in the terminal, 20 s (planThenSet; the iOS app 30 s, a queued pick a
// minute, the hub and agent_modes 90 s), and the looks after a whole cycle of keys, 2.1 s, are in that too.
const tuiModeUnseen = 16 * time.Second

// DriveTuiMode presses shift+tab until the footer shows target. A key goes in only once the effect of the one before it
// was seen: a screen that did not change is no reason to press again. It reports whether any key was pressed and the
// mode last shown, which after a failure need not be the terminal's.
func DriveTuiMode(ctx context.Context, d ModeKeys, pane, target string, wait func(time.Duration)) (changed bool, shown string, err error) {
	unseen := tuiModeUnseen
	for keys := 0; ; {
		text, err := d.ReadPane(ctx, pane)
		if err != nil {
			return changed, shown, err
		}
		switch step, dialogHead := decideTuiModeStep(text, target); step {
		case tuiModeStepDone:
			return changed, target, nil
		case tuiModeStepDialog:
			return changed, shown, refuse(screen.DialogOpen, "终端里没看到 Claude Code 的输入框（可能有对话框挡着）", refusalData{Dialog: dialogHead})
		case tuiModeStepNoComposer:
			return changed, shown, refuse(proto.CodeModesNoComposer, "终端里没看到 Claude Code 的输入框（可能有对话框挡着）", refusalData{Retryable: boolPtr(true)})
		}
		if cur := TuiMode(text); !changed || cur != shown {
			shown = cur
		} else if unseen > 0 {
			unseen -= tuiModeLook
			wait(tuiModeLook)
			continue
		} else {
			d.Logf("pane %s: still shows %s after shift+tab, no more keys", pane, shown)
			return changed, shown, refuse(proto.CodeModesTUIFailed, i18n.T(i18n.From(ctx), "rpc-errors.modes_partial_failed"), refusalData{Mode: target, Retryable: boolPtr(false)})
		}
		if keys > len(tuiModeCycle) {
			break
		}
		if d.AwaitingInput(pane) {
			return changed, shown, refuse(screen.DialogOpen, i18n.T(i18n.From(ctx), "model-queue.busy"), refusalData{})
		}
		if err := d.SendKeys(ctx, pane, "shift+tab"); err != nil {
			return changed, shown, err
		}
		changed = true
		keys++
		wait(tuiModeLook)
	}
	if target == proto.ModeBypass {
		return changed, shown, refuse(proto.CodeModesBypassUnavailable, "「全部放行」只能在新开 Agent 时选，运行中切不过去", refusalData{})
	}
	return changed, shown, refuse(proto.CodeModesTUIFailed, fmt.Sprintf("切换权限模式没成功：终端里循环一圈也没出现 %s", target), refusalData{Mode: target, Retryable: boolPtr(true)})
}

func effortDialog(ctx context.Context) error {
	return refuse(screen.DialogOpen, i18n.T(i18n.From(ctx), "model-queue.busy"), refusalData{})
}

// DriveEffort opens /effort, moves to level and follows the picker's
// confirmation hints. A picker left open is closed first; once /effort is
// typed, every failure path that leaves the picker on screen closes it. canType is false for a host that types only
// whole submissions (herdr-core): the command is one.
func DriveEffort(ctx context.Context, d EffortKeys, pane, effort string, canType bool, wait func(time.Duration)) (err error) {
	box, err := d.ReadBox(ctx, pane)
	if err != nil || box.Draft() && !box.Seen() {
		// No box seen with colors: a picker left open may hide it. Closed, the box is read again.
		if closed, cerr := CloseStrayPicker(ctx, d, pane); cerr != nil {
			return cerr
		} else if closed {
			box, err = d.ReadBox(ctx, pane)
		}
	}
	if err != nil {
		return err
	}
	if box.Draft() {
		return InputDraftRefusal("effort", box)
	}
	if d.AwaitingInput(pane) {
		return effortDialog(ctx)
	}
	if !canType {
		if err := d.HostPrompt(ctx, pane, "/effort"); err != nil {
			return err
		}
	} else {
		if err := d.SendText(ctx, pane, "/effort"); err != nil {
			return err
		}
		wait(300 * time.Millisecond)
		s, err := d.ReadPane(ctx, pane)
		if err != nil {
			return err
		}
		if d.AwaitingInput(pane) || screen.Choosing(s) || screen.ParseDialog(s) != nil {
			return effortDialog(ctx)
		}
		if err := d.SendKeys(ctx, pane, "enter"); err != nil {
			return err
		}
	}
	// From here the picker may be on the screen, or come up late: whatever went wrong, it is not left there.
	pickerGone := false // seen closed after the confirm: what went wrong came after it
	defer func() {
		if err == nil || pickerGone {
			return
		}
		if cerr := CloseEffortPicker(ctx, d, pane); cerr != nil {
			d.Logf("pane %s: the /effort picker may still be open after %v: %v", pane, err, cerr)
		}
	}()
	var picker string
	var levels []string
	for range 15 {
		wait(200 * time.Millisecond)
		if s, err := d.ReadPane(ctx, pane); err == nil {
			if picker = effortPicker(s); picker != "" {
				levels = pickerLevels(s)
				break
			}
		}
	}
	if picker == "" {
		return ErrEffortPickerNotOpen
	}
	if d.AwaitingInput(pane) {
		return effortDialog(ctx)
	}
	if effort == EffortAuto {
		if err := pickDefaultEffort(ctx, d, pane, wait); err != nil {
			return err
		}
	} else if !slices.Contains(levels, effort) {
		return refuse("bad_request", i18n.T(i18n.From(ctx), "assistant-execution.refusal_effort_unsupported", i18n.Args{"runtime": "Claude Code", "effort": effort, "supported": strings.Join(levels, ", ")}), refusalData{})
	} else if err := d.SendKeys(ctx, pane, pickerKeys(levels, effort)...); err != nil {
		return err
	}
	wait(150 * time.Millisecond)
	s, err := d.ReadPane(ctx, pane)
	if err != nil {
		return err
	}
	if d.AwaitingInput(pane) {
		return effortDialog(ctx)
	}
	selected := effortPicker(s)
	if selected == "" || selected != picker && (selected == "list" || picker == "list") {
		return ErrEffortPickerNotOpen
	}
	confirm, _ := effortConfirmKey(selected, false, "")
	if err := d.SendKeys(ctx, pane, confirm); err != nil {
		return err
	}
	for range 15 {
		wait(200 * time.Millisecond)
		s, err := d.ReadPane(ctx, pane)
		if err == nil && effortPicker(s) == "" {
			pickerGone = true
			return EffortOutcome(s, effort)
		}
	}
	return ErrEffortPickerStuck
}

// pickDefaultEffort walks the open /effort picker from the left until its
// marker is on the model's default level (the picker shows
// EffortPickerDefaultHint under it). That is auto for this session.
func pickDefaultEffort(ctx context.Context, d ModeKeys, pane string, wait func(time.Duration)) error {
	if err := d.SendKeys(ctx, pane, EffortPickerKeys(effortPickerLevels[0])...); err != nil {
		return err
	}
	for i := range effortPickerLevels {
		if i > 0 {
			if err := d.SendKeys(ctx, pane, "right"); err != nil {
				return err
			}
		}
		wait(200 * time.Millisecond)
		s, err := d.ReadPane(ctx, pane)
		if err != nil {
			return err
		}
		if d.AwaitingInput(pane) || effortPicker(s) == "" {
			return ErrEffortPickerNotOpen
		}
		if strings.Contains(s, EffortPickerDefaultHint) {
			return nil
		}
	}
	return fmt.Errorf("思考强度的选择器里没找到模型的默认档位（可能被组织设置覆盖了），已取消")
}

// Claude Code's /effort picker is a settings picker: Esc closes it ("Cancelled") and nothing changes. Persona opens it
// to change a running session's effort (DriveEffort). When the picker is drawn late (a loaded computer), or a step
// after it is opened fails, the picker can be left open. It then holds the terminal: herdr calls the agent blocked,
// sends are refused as dialog_open and a later effort change takes the blocked agent for a working one. So every way out
// of DriveEffort after /effort was typed closes it and checks that it stayed closed. A picker that one of Persona's
// earlier changes left behind (or the user opened and walked away from) is closed before the next effort change, and
// by a send that asked to close notices (dismiss_notice).

// effortPickerSettle is how long a closed picker must stay off the screen before it counts as closed: a picker drawn
// after the Esc meant for it would otherwise stay. effortPickerPoll is the interval between reads.
const (
	effortPickerSettle = time.Second
	effortPickerPoll   = 200 * time.Millisecond
)

// CloseEffortPicker presses Esc on the /effort picker in pane and waits until it stays off the screen for
// effortPickerSettle, within a few seconds of its own: the caller's context may be the one that ran out mid-change. Only a
// picker at the bottom of the screen (EffortPickerShown) gets Esc, and another one only once it was seen gone
// and came back: a second Esc on Claude's empty box would open its rewind, and a screen that still shows the picker may
// be the picture from before the first (#45688). A screen that cannot be read is an error; a picker still there after that is
// ErrEffortPickerStuck. Nothing but Esc is pressed, and only while a picker is on the screen.
func CloseEffortPicker(ctx context.Context, d EffortKeys, pane string) error {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var gone time.Time // when the picker was last seen gone, zero while it is shown
	pressed := false   // Esc went in, and the picker was not seen gone since
	for {
		s, err := d.ReadPane(cctx, pane)
		if err != nil {
			return err
		}
		if EffortPickerShown(screen.Plain(s)) {
			gone = time.Time{}
			if !pressed {
				if d.AwaitingInput(pane) {
					return d.DialogRefusal(screen.Plain(s))
				}
				if err := d.SendKeys(cctx, pane, "esc"); err != nil {
					return err
				}
				pressed = true
			}
		} else if gone.IsZero() {
			gone, pressed = time.Now(), false
		} else if time.Since(gone) >= effortPickerSettle {
			return nil
		}
		select {
		case <-cctx.Done():
			return ErrEffortPickerStuck
		case <-time.After(effortPickerPoll):
		}
	}
}

// CloseStrayPicker reports whether pane's screen shows a /effort picker that holds it, and closes it when it does:
// closed true once it is gone (err nil). A screen with no picker leaves closed false and presses nothing.
func CloseStrayPicker(ctx context.Context, d EffortKeys, pane string) (closed bool, err error) {
	s, err := d.ReadPane(ctx, pane)
	if err != nil || !EffortPickerShown(screen.Plain(s)) {
		return false, err
	}
	d.Logf("pane %s: closing a /effort picker left open", pane)
	if err := CloseEffortPicker(ctx, d, pane); err != nil {
		return false, err
	}
	return true, nil
}
