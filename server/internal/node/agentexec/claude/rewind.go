package claude

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Restore choices of session.rewind.
const (
	RewindRestoreConversation = "conversation"
	RewindRestoreCodeAndConv  = "code_and_conversation"
)

// Codes of a rewind that did not happen (a dialog_open / input_draft refusal keeps its own).
const (
	RewindBusy        = "rewind_busy"
	RewindUnsupported = "rewind_unsupported"
	RewindNothing     = "rewind_nothing"
	RewindMismatch    = "rewind_mismatch"
	RewindFailed      = "rewind_failed"
)

// options are the rewind request fields the terminal flow uses.
type options struct {
	prompt          string
	occurrence      int
	promptsAfter    *int
	restore         string
	targetItemID    string
	expectedHistory string
}

// How long the steps wait for the TUI. Variables so the tests need not wait.
var (
	rewindTick       = 40 * time.Millisecond
	rewindStepWait   = 900 * time.Millisecond
	rewindOpenWait   = 5 * time.Second
	rewindDoneWait   = 10 * time.Second
	rewindDraftWait  = 3 * time.Second
	rewindMaxSteps   = 2000
	rewindTotalLimit = 90 * time.Second
	rewindCleanWait  = 3 * time.Second
)

// Host is what the node supplies to drive one admitted Claude pane and its transcript.
type Host interface {
	ReadPane(ctx context.Context, pane string) (string, error)
	ReadInput(ctx context.Context, pane string) (string, error)
	SendKeys(ctx context.Context, pane string, keys ...string) error
	SendText(ctx context.Context, pane, text string) error
	Refusal(code, message, draft string) error
	RewindFile(id string) (*transcript.File, error)
	AsListed(id, prompt string, occurrence int, promptsAfter *int) (int, *int)
	ForgetRewound(id, prompt string, occurrence int, targetUUID string)
}

func rewindError(code, format string, args ...any) error {
	return &rpc.Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Rewind drives Claude Code's /rewind for one pane: it walks the prompt list, checks the confirmation and presses
// confirm exactly once. Before every key it reads the screen and stops when it is not what the previous key should
// have left. It returns the same result map the node has always sent.
func Rewind(ctx context.Context, host Host, id, pane, prompt string, occurrence int, promptsAfter *int, restore, targetItemID, expectedHistory string) (string, string, bool, bool, error) {
	o := options{prompt: prompt, occurrence: occurrence, promptsAfter: promptsAfter, restore: restore, targetItemID: targetItemID, expectedHistory: expectedHistory}
	var targetUUID string
	needTargetResolve := strings.TrimSpace(o.targetItemID) != "" && (strings.TrimSpace(o.prompt) == "" || o.occurrence < 1)
	if o.expectedHistory != "" || needTargetResolve {
		f, ferr := host.RewindFile(id)
		if ferr == nil {
			if _, _, rerr := f.RefreshSpan(); rerr != nil && needTargetResolve {
				return "", "", false, false, rewindError(RewindFailed, "Could not read the conversation history: %v", rerr)
			}
			if o.expectedHistory != "" {
				if cur := f.End().History; cur != "" && cur != o.expectedHistory {
					return "", "", false, false, rewindError(RewindMismatch, "The conversation changed before rewinding. Reload and try again.")
				}
			}
			if needTargetResolve {
				prompt, occ, after, uuid, listed, found := f.ResolveRewindItem(o.targetItemID)
				if !found {
					return "", "", false, false, rewindError(RewindMismatch, "The selected message was not found in the active conversation.")
				}
				if !listed {
					return "", "", false, false, rewindError(RewindUnsupported, "This message cannot be rewound from the terminal.")
				}
				o.prompt, o.occurrence, o.promptsAfter = prompt, occ, &after
				targetUUID = uuid
			}
		} else if needTargetResolve {
			return "", "", false, false, rewindError(RewindMismatch, "The selected message was not found in the active conversation.")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, rewindTotalLimit)
	defer cancel()
	r := &rewindRun{host: host, pane: pane}

	ansi, err := r.readInput(ctx)
	if err != nil {
		return "", "", false, false, err
	}
	switch code, in := screen.CheckClaude(ansi); {
	case code == screen.DialogOpen:
		return "", "", false, false, host.Refusal(code, "电脑上的终端正开着一个对话框，没有回退：先回答或关掉它。", "")
	case code == screen.InputDraft:
		return "", "", false, false, host.Refusal(code, "电脑上的输入框里有没发出去的内容，没有回退：先发出或清掉它。", in.Text)
	case !in.Box:
		return "", "", false, false, rewindError(RewindFailed, "没在终端上看到 Claude 的输入框，没有回退。")
	}

	if err := host.SendText(ctx, pane, "/rewind"); err != nil {
		return "", "", false, false, err
	}
	if err := r.expectTyped(ctx); err != nil {
		return "", "", false, false, err
	}
	if err := host.SendKeys(ctx, pane, "enter"); err != nil {
		return "", "", false, false, err
	}
	s, found, err := r.until(ctx, rewindOpenWait, func(s string) bool { return screen.ParseRewind(s) != nil })
	if err != nil {
		return "", "", false, false, err
	}
	if !found {
		r.clearBox(ctx)
		return "", "", false, false, rewindError(RewindFailed, "没有打开 Claude 的回退界面，什么都没改。")
	}
	list := panel(s, screen.RewindList)
	if list == nil {
		if p := screen.ParseRewind(s); p != nil && p.Kind == screen.RewindNothing {
			return "", "", false, false, r.abort(ctx, rewindError(RewindNothing, "Claude 里没有可以回退到的消息。"))
		}
		return "", "", false, false, r.abort(ctx, rewindError(RewindFailed, "回退界面和预期的不一样，什么都没改。"))
	}

	if sel := list.Selected(); sel == nil || !sel.Current {
		return "", "", false, false, r.abort(ctx, rewindError(RewindFailed, "回退列表的光标不在最后，什么都没改。"))
	}
	occ, after := host.AsListed(id, o.prompt, o.occurrence, o.promptsAfter)
	walk := options{occurrence: occ, promptsAfter: after}
	steps, seen := 0, 0
	for seen < walk.occurrence {
		if steps >= rewindMaxSteps {
			return "", "", false, false, r.abort(ctx, rewindError(RewindMismatch, "回退列表太长，没有找到这条消息。"))
		}
		next, changed, err := r.press(ctx, s, "up")
		if err != nil {
			return "", "", false, false, r.abort(ctx, err)
		}
		list = panel(next, screen.RewindList)
		if !changed || list == nil || list.Selected() == nil || list.Selected().Current {
			return "", "", false, false, r.abort(ctx, rewindError(RewindMismatch, "Claude 的回退列表里没有找到这条消息（可能已经被回退过）。什么都没改。"))
		}
		s = next
		steps++
		if screen.RewindShows(list.Selected().Text, o.prompt) {
			seen++
		}
	}
	if walk.promptsAfter != nil && steps != *walk.promptsAfter+1 {
		return "", "", false, false, r.abort(ctx, rewindError(RewindMismatch, "回退列表里这条消息的位置和对话里看到的不一致，什么都没改。可以到电脑上回退。"))
	}

	if err := host.SendKeys(ctx, pane, "enter"); err != nil {
		return "", "", false, false, r.abort(ctx, err)
	}
	next, found, err := r.until(ctx, rewindOpenWait, func(s string) bool { return panel(s, screen.RewindOptions) != nil })
	if err != nil {
		return "", "", false, false, r.abort(ctx, err)
	}
	opts := panel(next, screen.RewindOptions)
	if !found || opts == nil {
		return "", "", false, false, r.abort(ctx, rewindError(RewindFailed, "选中这条消息后没出现回退选项，什么都没改。"))
	}
	if !screen.RewindShows(opts.Message, o.prompt) {
		return "", "", false, false, r.abort(ctx, rewindError(RewindMismatch, "确认界面上的消息和要回退到的不是同一条，什么都没改。"))
	}
	s = next

	want, codeRestored := screen.RewindChoiceConversation, false
	if o.restore == RewindRestoreCodeAndConv && opts.Choice(screen.RewindChoiceBoth) != nil {
		want, codeRestored = screen.RewindChoiceBoth, true
	}
	target := opts.Choice(want)
	for moves := 0; ; moves++ {
		cur := opts.SelectedChoice()
		if target == nil || cur == nil || moves > 6 {
			return "", "", false, false, r.abort(ctx, rewindError(RewindFailed, "回退选项里没有「%s」，什么都没改。", want))
		}
		if cur.Number == target.Number {
			break
		}
		key := "down"
		if cur.Number > target.Number {
			key = "up"
		}
		next, _, err := r.press(ctx, s, key)
		if err != nil {
			return "", "", false, false, r.abort(ctx, err)
		}
		opts = panel(next, screen.RewindOptions)
		if opts == nil || !screen.RewindShows(opts.Message, o.prompt) {
			return "", "", false, false, r.abort(ctx, rewindError(RewindFailed, "选择回退方式时界面变了，什么都没改。"))
		}
		target = opts.Choice(want)
		s = next
	}
	if sel := opts.SelectedChoice(); sel == nil || sel.Label != want {
		return "", "", false, false, r.abort(ctx, rewindError(RewindFailed, "光标没停在「%s」上，什么都没改。", want))
	}

	// Confirm exactly once: from here the rewind may have happened whatever goes wrong.
	if err := host.SendKeys(ctx, pane, "enter"); err != nil {
		return "", "", false, false, err
	}
	if _, closed, err := r.until(ctx, rewindDoneWait, func(s string) bool { return screen.ParseRewind(s) == nil && !screen.Choosing(s) }); err != nil {
		return "", "", false, false, err
	} else if !closed {
		return "", "", false, false, rewindError(RewindFailed, "确认之后回退界面还开着：到电脑上看看终端。")
	}
	restore = RewindRestoreConversation
	if codeRestored {
		restore = RewindRestoreCodeAndConv
	}
	inputCleared := r.takePromptOutOfBox(ctx, o.prompt)
	host.ForgetRewound(id, o.prompt, o.occurrence, targetUUID)
	return o.prompt, restore, codeRestored, inputCleared, nil
}

// rewindRun is one pane and its last screen read.
type rewindRun struct {
	host Host
	pane string
}

func (r *rewindRun) read(ctx context.Context) (string, error) {
	return r.host.ReadPane(ctx, r.pane)
}

func (r *rewindRun) readInput(ctx context.Context) (string, error) {
	return r.host.ReadInput(ctx, r.pane)
}

func (r *rewindRun) until(ctx context.Context, wait time.Duration, ok func(plain string) bool) (string, bool, error) {
	end := time.Now().Add(wait)
	for {
		s, err := r.read(ctx)
		if err != nil {
			return "", false, err
		}
		if ok(s) {
			return s, true, nil
		}
		if time.Now().After(end) {
			return s, false, nil
		}
		select {
		case <-ctx.Done():
			return s, false, ctx.Err()
		case <-time.After(rewindTick):
		}
	}
}

func (r *rewindRun) press(ctx context.Context, prev, key string) (string, bool, error) {
	if err := r.host.SendKeys(ctx, r.pane, key); err != nil {
		return "", false, err
	}
	return r.until(ctx, rewindStepWait, func(s string) bool { return s != prev })
}

func panel(plain, kind string) *screen.RewindScreen {
	if p := screen.ParseRewind(plain); p != nil && p.Kind == kind {
		return p
	}
	return nil
}

func (r *rewindRun) close(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rewindCleanWait+time.Second)
	defer cancel()
	for i := 0; i < 3; i++ {
		s, err := r.read(ctx)
		if err != nil || screen.ParseRewind(s) == nil {
			return
		}
		if _, _, err := r.press(ctx, s, "esc"); err != nil {
			return
		}
	}
}

func (r *rewindRun) abort(ctx context.Context, err error) error {
	r.close(ctx)
	return err
}

func (r *rewindRun) expectTyped(ctx context.Context) error {
	end := time.Now().Add(rewindStepWait)
	var in screen.Input
	for {
		s, err := r.readInput(ctx)
		if err != nil {
			return err
		}
		in = screen.ClaudeInput(s)
		if strings.TrimSpace(in.Text) == "/rewind" {
			return nil
		}
		if time.Now().After(end) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(rewindTick):
		}
	}
	if in.Draft && screen.RewindDraftIs(in.Text, "/rewind") {
		r.clearBox(ctx)
	}
	return rewindError(RewindFailed, "输入框里不是 /rewind，没有回退。")
}

func (r *rewindRun) clearBox(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rewindCleanWait)
	defer cancel()
	s, err := r.readInput(ctx)
	if err != nil {
		return
	}
	if in := screen.ClaudeInput(s); in.Draft && strings.TrimSpace(in.Text) == "/rewind" {
		_ = r.host.SendKeys(ctx, r.pane, screen.ClearKeys...)
	}
}

func (r *rewindRun) takePromptOutOfBox(ctx context.Context, prompt string) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rewindDraftWait+rewindCleanWait)
	defer cancel()
	end := time.Now().Add(rewindDraftWait)
	pressed := false
	var emptySince time.Time
	for {
		s, err := r.readInput(ctx)
		if err != nil {
			return false
		}
		now := time.Now()
		switch in := screen.ClaudeInput(s); {
		case !in.Box:
			emptySince = time.Time{}
		case !in.Draft:
			if pressed {
				return true
			}
			if emptySince.IsZero() {
				emptySince = now
			}
			if now.Sub(emptySince) >= rewindStepWait {
				return true
			}
		case !pressed && screen.RewindDraftIs(in.Text, prompt):
			emptySince = time.Time{}
			keys := []string{"ctrl+c"}
			if in.Clearable != "" {
				keys = screen.ClearKeys
			}
			if err := r.host.SendKeys(ctx, r.pane, keys...); err != nil {
				return false
			}
			pressed = true
		case !pressed:
			return false
		}
		if now.After(end) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(rewindTick):
		}
	}
}
