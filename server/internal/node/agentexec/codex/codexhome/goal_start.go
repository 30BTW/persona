package codexhome

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Bounded composer recovery actions when a Persona-typed start goal did not
// confirm on its first submission check.
const (
	GoalActionNone        = ""
	GoalActionSubmitEnter = "enter"
	GoalActionSubmitTab   = "tab"
	GoalActionClearOwned  = "clear"
)

// StartGoalSubmitKey selects the initial submit key for a start-goal paste:
// "tab" when plain text (never a slash command) targets a Codex composer whose
// active-turn footer advertises "tab to queue message", otherwise "enter".
func StartGoalSubmitKey(allowTabToQueue bool, text string, s screen.CodexScreen) string {
	if allowTabToQueue && TextGoalAllowed(text) && s.View == screen.CodexComposer && s.TabToQueue {
		return GoalActionSubmitTab
	}
	return GoalActionSubmitEnter
}

// GoalRecoveryInput is the pure snapshot DecideGoalRecovery evaluates before
// touching a Codex composer after an unconfirmed start-goal send.
type GoalRecoveryInput struct {
	preEmpty         bool
	allowTabToQueue  bool
	rolloutConfirmed bool
	alreadyQueued    bool
	typedText        string
	screen           screen.CodexScreen
	initialKey       string
	submitRecovered  bool
	clearAttempted   bool
}

// NewGoalRecoveryInput builds the composer recovery gate input.
func NewGoalRecoveryInput(
	preEmpty, allowTabToQueue, rolloutConfirmed, alreadyQueued bool,
	typedText string,
	s screen.CodexScreen,
	initialKey string,
	submitRecovered, clearAttempted bool,
) GoalRecoveryInput {
	return GoalRecoveryInput{
		preEmpty:         preEmpty,
		allowTabToQueue:  allowTabToQueue,
		rolloutConfirmed: rolloutConfirmed,
		alreadyQueued:    alreadyQueued,
		typedText:        typedText,
		screen:           s,
		initialKey:       initialKey,
		submitRecovered:  submitRecovered,
		clearAttempted:   clearAttempted,
	}
}

// DecideGoalRecovery chooses at most one bounded submit recovery key ("tab" or
// "enter") and, if Persona's own unsubmitted goal still remains in the composer
// afterwards, at most one clear action so future sends are not deadlocked.
// Every ambiguity fails closed: user drafts, edited drafts, non-composer views,
// already-recorded rollouts, already-queued messages, and unverified pre-send
// screens always return GoalActionNone.
func DecideGoalRecovery(in GoalRecoveryInput) string {
	if in.rolloutConfirmed || in.alreadyQueued || !in.preEmpty || strings.TrimSpace(in.typedText) == "" {
		return GoalActionNone
	}
	if in.screen.View != screen.CodexComposer || in.screen.Draft == "" {
		return GoalActionNone
	}
	if !codexstart.FirstPromptShown(in.screen.Draft, in.typedText) {
		return GoalActionNone
	}
	if !in.submitRecovered {
		if in.allowTabToQueue && TextGoalAllowed(in.typedText) && in.screen.TabToQueue && in.initialKey != GoalActionSubmitTab {
			return GoalActionSubmitTab
		}
		return GoalActionSubmitEnter
	}
	if !in.clearAttempted {
		return GoalActionClearOwned
	}
	return GoalActionNone
}

// GoalQueuedOnScreen reports whether Codex's queued-input preview ("↳ …") added
// an entry after preQueued that matches typedText (verbatim, via paste chips,
// or as a truncated preview prefix).
func GoalQueuedOnScreen(queued []string, preQueued int, typedText string) bool {
	if preQueued < 0 {
		preQueued = 0
	}
	if len(queued) <= preQueued {
		return false
	}
	want := squashSpace(typedText)
	if want == "" {
		return false
	}
	minPrefix := min(12, len([]rune(want)))
	for _, q := range queued[preQueued:] {
		if codexstart.FirstPromptShown(q, typedText) {
			return true
		}
		trimmed := strings.TrimSpace(q)
		trimmed = strings.TrimSuffix(trimmed, "…")
		trimmed = strings.TrimSuffix(trimmed, "...")
		got := squashSpace(trimmed)
		if got != "" && len([]rune(got)) >= minPrefix && strings.HasPrefix(want, got) {
			return true
		}
	}
	return false
}

func squashSpace(s string) string {
	return strings.Join(strings.Fields(s), "")
}

func composerBlockedView(view string) bool {
	return view == screen.CodexApproval || view == screen.CodexQuestion || view == screen.CodexDialog
}

// StartOutcome is what came of the native /goal step. set means the rollout
// confirmed the goal; fallback means a plain text goal may still be delivered
// (false when the input box may hold the command, the rollout is unknown or the
// terminal cannot be typed into). path and typedAt feed the fallback readback
// and the late-confirmation recheck.
type StartOutcome struct {
	set      bool
	fallback bool
	path     string
	typedAt  time.Time
}

// NewStartOutcome builds a start-goal outcome.
func NewStartOutcome(set, fallback bool, path string, typedAt time.Time) StartOutcome {
	return StartOutcome{set: set, fallback: fallback, path: path, typedAt: typedAt}
}

// Set reports whether the native goal was confirmed.
func (o StartOutcome) Set() bool { return o.set }

// Fallback reports whether a text goal may still be delivered.
func (o StartOutcome) Fallback() bool { return o.fallback }

// Path is the thread rollout path.
func (o StartOutcome) Path() string { return o.path }

// TypedAt is when /goal went in (zero when it never did).
func (o StartOutcome) TypedAt() time.Time { return o.typedAt }

// StartPorts are the node capabilities the start-goal flow needs. Locks, the
// execution input tracker, screen reads and process/host calls stay in node.
type StartPorts struct {
	logf    func(format string, args ...any)
	path    func(id string) string
	version func(path string) string
	// versionMin is the minimum Codex version whose TUI has /goal.
	versionMin [3]int

	checkReady func(ctx context.Context, pane string) error
	readScreen func(ctx context.Context, pane string) (screen.CodexScreen, error)
	prompt     func(ctx context.Context, pane, cmd string) error
	// deliveryRefusal classifies a prompt error as a refusal that typed nothing.
	deliveryRefusal func(err error) error
	// confirmSubmitted runs the bounded composer/rollout confirmation and safe recovery.
	confirmSubmitted func(ctx context.Context, pane, path, cmd string, typedAt time.Time, preEmpty bool) (bool, *proto.GoalInfo, bool, error)
	// recordedGoal reads the background task's goal for the thread.
	recordedGoal func(path string, typedAt time.Time) *proto.GoalInfo
	// typed records the command in the execution input tracker.
	typed func(pane, cmd string)
	// logSet logs a confirmed native goal.
	logSet func(id, goal string, g *proto.GoalInfo)

	goalWait    time.Duration
	verdictPoll time.Duration
}

// NewStartPorts builds the start-goal ports.
func NewStartPorts(
	logf func(format string, args ...any),
	path func(id string) string,
	version func(path string) string,
	versionMin [3]int,
	checkReady func(ctx context.Context, pane string) error,
	readScreen func(ctx context.Context, pane string) (screen.CodexScreen, error),
	prompt func(ctx context.Context, pane, cmd string) error,
	deliveryRefusal func(err error) error,
	confirmSubmitted func(ctx context.Context, pane, path, cmd string, typedAt time.Time, preEmpty bool) (bool, *proto.GoalInfo, bool, error),
	recordedGoal func(path string, typedAt time.Time) *proto.GoalInfo,
	typed func(pane, cmd string),
	logSet func(id, goal string, g *proto.GoalInfo),
	goalWait, verdictPoll time.Duration,
) StartPorts {
	return StartPorts{
		logf: logf, path: path, version: version, versionMin: versionMin,
		checkReady: checkReady, readScreen: readScreen, prompt: prompt, deliveryRefusal: deliveryRefusal,
		confirmSubmitted: confirmSubmitted, recordedGoal: recordedGoal, typed: typed, logSet: logSet,
		goalWait: goalWait, verdictPoll: verdictPoll,
	}
}

func (p StartPorts) log(format string, args ...any) {
	if p.logf != nil {
		p.logf(format, args...)
	}
}

// StartGoal types /goal <goal> into the Codex in pane, calls unlock once the
// command is typed (or nothing was), then waits for the rollout to show the
// goal. It never fails the start; the outcome says whether a text fallback may
// follow. The lock is released before it returns either way.
func StartGoal(ctx context.Context, id, pane, goal string, unlock func(), p StartPorts) StartOutcome {
	var once sync.Once
	release := func() { once.Do(unlock) }
	defer release()
	if host.ParsePane(pane).Kind == host.Botmux { // checkStartGoal refuses it; botmux may hand /goal over as a message
		p.log("start %s: goal not set: the terminal cannot be read or typed into", id)
		return StartOutcome{}
	}
	path := p.path(id)
	if path == "" {
		p.log("start %s: goal not set: the thread's rollout is not found", id)
		return StartOutcome{}
	}
	if v := p.version(path); !VersionAtLeast(v, p.versionMin) {
		p.log("start %s: goal not set: Codex %q has no /goal (0.169 or later has)", id, v)
		return NewStartOutcome(false, true, path, time.Time{})
	}
	// The look a send takes first: never type onto a draft (the two would go as one message) or into an approval.
	if err := p.checkReady(ctx, pane); err != nil {
		p.log("start %s: goal not set: the terminal is not ready for it: %v", id, err)
		return NewStartOutcome(false, true, path, time.Time{})
	}
	preEmpty := false
	if p.readScreen != nil {
		if s, err := p.readScreen(ctx, pane); err == nil {
			if composerBlockedView(s.View) || (s.View == screen.CodexComposer && s.Draft != "") {
				p.log("start %s: goal not set: the terminal is no longer ready for it", id)
				return NewStartOutcome(false, true, path, time.Time{})
			}
			preEmpty = s.View == screen.CodexComposer && s.Draft == ""
		}
	}
	cmd := "/goal " + goal
	typedAt := time.Now()
	if err := p.prompt(ctx, pane, cmd); err != nil {
		p.log("start %s: goal not typed: %v", id, err)
		// Only a refusal that typed nothing may be followed by the text: any other error may have left a draft.
		return NewStartOutcome(false, p.deliveryRefusal(err) != nil, path, time.Time{})
	}
	recorded, g, cleared, err := p.confirmSubmitted(ctx, pane, path, cmd, typedAt, preEmpty)
	if err != nil {
		if cleared {
			p.log("start %s: cleared unconfirmed /goal draft from the input box: %v", id, err)
		} else {
			p.log("start %s: the /goal command may still be in the input box: %v", id, err)
		}
		return StartOutcome{} // uncertain or cleared after failed submit: never type a second goal
	}
	p.typed(pane, cmd)
	release() // typed: another message may follow now
	if recorded {
		p.logSet(id, goal, g)
		return NewStartOutcome(true, false, "", time.Time{})
	}
	deadline := time.Now().Add(p.goalWait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			p.log("start %s: the rollout did not show the goal: %v", id, ctx.Err())
			return NewStartOutcome(false, true, path, typedAt)
		case <-time.After(p.verdictPoll):
		}
		if g := p.recordedGoal(path, typedAt); g != nil {
			p.logSet(id, goal, g)
			return NewStartOutcome(true, false, "", time.Time{})
		}
	}
	p.log("start %s: the rollout did not show the goal", id)
	return NewStartOutcome(false, true, path, typedAt)
}

// ConfirmPorts are the node reads ConfirmSubmitted needs.
type ConfirmPorts struct {
	recordedGoal func(path string, typedAt time.Time) *proto.GoalInfo
	readScreen   func(ctx context.Context, pane string) (screen.CodexScreen, error)
	sendKeys     func(ctx context.Context, pane string, keys ...string) error
	isTerminal   func(error) bool
	refreshPane  func(pane string)
	uncertain    func(error) error
	confirmWait  time.Duration
	step         time.Duration
	now          func() time.Time
}

// NewConfirmPorts builds the confirmation ports.
func NewConfirmPorts(
	recordedGoal func(path string, typedAt time.Time) *proto.GoalInfo,
	readScreen func(ctx context.Context, pane string) (screen.CodexScreen, error),
	sendKeys func(ctx context.Context, pane string, keys ...string) error,
	isTerminal func(error) bool,
	refreshPane func(pane string),
	uncertain func(error) error,
	confirmWait, step time.Duration,
) ConfirmPorts {
	return ConfirmPorts{
		recordedGoal: recordedGoal, readScreen: readScreen, sendKeys: sendKeys,
		isTerminal: isTerminal, refreshPane: refreshPane, uncertain: uncertain,
		confirmWait: confirmWait, step: step,
	}
}

// ConfirmSubmitted confirms that /goal typed at typedAt went in: the composer
// emptied, or the rollout recorded a goal updated since. The rollout is the
// stronger proof and needs no screen. When preEmpty is true and Persona's exact
// command stays unsubmitted in the composer with no rollout record, it attempts
// at most one Enter recovery and, if still stuck, clears only that verified
// command so future sends are not blocked.
func ConfirmSubmitted(ctx context.Context, pane, path, cmd string, typedAt time.Time, preEmpty bool, p ConfirmPorts) (recorded bool, g *proto.GoalInfo, cleared bool, err error) {
	rolloutFast := func() (bool, *proto.GoalInfo) {
		if p.recordedGoal != nil {
			if info := p.recordedGoal(path, typedAt); info != nil {
				return true, info
			}
		}
		return false, nil
	}
	rolloutDirect := func() (bool, *proto.GoalInfo) {
		if ok, info := rolloutFast(); ok {
			return true, info
		}
		if GoalSet(path, typedAt) {
			return true, nil
		}
		return false, nil
	}
	return confirmGoalSubmission(
		ctx, pane, cmd, preEmpty, 0, false, GoalActionSubmitEnter,
		rolloutFast, rolloutDirect,
		p.readScreen, p.sendKeys, p.isTerminal, p.refreshPane, p.uncertain,
		p.confirmWait, p.step, p.now,
	)
}

func wrapUncertain(fn func(error) error, err error) error {
	if err == nil || fn == nil {
		return err
	}
	return fn(err)
}

func confirmGoalSubmission(
	ctx context.Context,
	pane, typedText string,
	preEmpty bool,
	preQueued int,
	allowTabToQueue bool,
	initialKey string,
	rolloutFast func() (bool, *proto.GoalInfo),
	rolloutDirect func() (bool, *proto.GoalInfo),
	readScreen func(ctx context.Context, pane string) (screen.CodexScreen, error),
	sendKeys func(ctx context.Context, pane string, keys ...string) error,
	isTerminal func(error) bool,
	refreshPane func(pane string),
	uncertain func(error) error,
	confirmWait, step time.Duration,
	now func() time.Time,
) (recorded bool, g *proto.GoalInfo, cleared bool, err error) {
	nowFn := now
	if nowFn == nil {
		nowFn = time.Now
	}
	if step <= 0 {
		step = 10 * time.Millisecond
	}
	if confirmWait <= 0 {
		confirmWait = time.Second
	}
	recoveryGrace := min(confirmWait/2, 2*time.Second)
	recoveryWindow := min(max(recoveryGrace, 2*step), confirmWait)
	clearWindow := min(max(min(confirmWait/4, time.Second), 2*step), confirmWait)

	lastLook := func(cause error) (bool, *proto.GoalInfo, bool, error) {
		if ok, info := rolloutDirect(); ok {
			return true, info, false, nil
		}
		return false, nil, false, wrapUncertain(uncertain, cause)
	}

	startedAt := nowFn()
	deadline := startedAt.Add(confirmWait)
	stageStartedAt := startedAt
	stuckLooks := 0
	submitRecovered := false
	clearAttempted := false

	for {
		remaining := deadline.Sub(nowFn())
		if remaining <= 0 {
			return lastLook(fmt.Errorf("Codex submission was not confirmed; check the computer before sending again: %w", context.DeadlineExceeded))
		}
		timer := time.NewTimer(min(step, remaining))
		select {
		case <-ctx.Done():
			timer.Stop()
			return lastLook(fmt.Errorf("Codex submission was not confirmed; check the computer before sending again: %w", ctx.Err()))
		case <-timer.C:
		}

		if ok, info := rolloutFast(); ok {
			return true, info, false, nil
		}
		if readScreen == nil {
			continue
		}
		readCtx, cancelRead := context.WithTimeout(ctx, max(step*2, 2*time.Second))
		s, readErr := readScreen(readCtx, pane)
		cancelRead()
		if readErr != nil {
			if isTerminal != nil && isTerminal(readErr) && refreshPane != nil {
				refreshPane(pane)
			}
			return lastLook(readErr)
		}

		if s.View == screen.CodexComposer && s.Draft == "" {
			if clearAttempted {
				if ok, info := rolloutDirect(); ok {
					return true, info, false, nil
				}
				return false, nil, true, wrapUncertain(uncertain, errors.New("Codex submission was not confirmed; cleared Persona's unsubmitted start-goal draft"))
			}
			return false, nil, false, nil
		}

		queued := allowTabToQueue && GoalQueuedOnScreen(s.Queued, preQueued, typedText)
		if queued {
			return false, nil, false, nil
		}

		if clearAttempted {
			continue
		}

		if s.View == screen.CodexComposer && s.Draft != "" && codexstart.BoxShows(s.Draft, typedText) {
			stuckLooks++
		} else {
			stuckLooks = 0
		}

		if !preEmpty || sendKeys == nil || stuckLooks < 2 {
			continue
		}
		elapsedStage := nowFn().Sub(stageStartedAt)
		if !submitRecovered && elapsedStage < recoveryGrace {
			continue
		}
		if submitRecovered && elapsedStage < recoveryWindow {
			continue
		}

		if ok, info := rolloutDirect(); ok {
			return true, info, false, nil
		}

		action := DecideGoalRecovery(NewGoalRecoveryInput(
			preEmpty, allowTabToQueue, false, queued,
			typedText, s, initialKey, submitRecovered, clearAttempted,
		))
		switch action {
		case GoalActionSubmitTab, GoalActionSubmitEnter:
			keyCtx, cancelKey := context.WithTimeout(ctx, max(step*2, 2*time.Second))
			keyErr := sendKeys(keyCtx, pane, action)
			cancelKey()
			if keyErr != nil {
				if isTerminal != nil && isTerminal(keyErr) && refreshPane != nil {
					refreshPane(pane)
				}
				return lastLook(keyErr)
			}
			submitRecovered = true
			stuckLooks = 0
			stageStartedAt = nowFn()
			if nextDeadline := stageStartedAt.Add(recoveryWindow + step); nextDeadline.After(deadline) {
				deadline = nextDeadline
			}
		case GoalActionClearOwned:
			keyCtx, cancelKey := context.WithTimeout(ctx, max(step*2, 2*time.Second))
			keyErr := sendKeys(keyCtx, pane, "ctrl+k", "ctrl+u")
			cancelKey()
			if keyErr != nil {
				if isTerminal != nil && isTerminal(keyErr) && refreshPane != nil {
					refreshPane(pane)
				}
				return lastLook(keyErr)
			}
			clearAttempted = true
			stuckLooks = 0
			stageStartedAt = nowFn()
			deadline = stageStartedAt.Add(clearWindow)
		}
	}
}

// TextPorts are the node capabilities TextGoal needs.
type TextPorts struct {
	logf          func(format string, args ...any)
	takeWrite     func(id string) func()
	sessionOfPane func(pane string) string
	checkReady    func(ctx context.Context, pane string) error
	readScreen    func(ctx context.Context, pane string) (screen.CodexScreen, error)
	prompt        func(ctx context.Context, pane, goal string, tabToQueue bool) (string, error)
	sendKeys      func(ctx context.Context, pane string, keys ...string) error
	isTerminal    func(error) bool
	refreshPane   func(pane string)
	uncertain     func(error) error
	typed         func(pane, goal string)
	goalSet       func(path string, since time.Time) bool
	userMessage   func(path, text string, since time.Time) bool
	confirmWait   time.Duration
	confirmStep   time.Duration
	goalWait      time.Duration
	verdictPoll   time.Duration
}

// NewTextPorts builds the text-fallback ports.
func NewTextPorts(
	logf func(format string, args ...any),
	takeWrite func(id string) func(),
	sessionOfPane func(pane string) string,
	checkReady func(ctx context.Context, pane string) error,
	readScreen func(ctx context.Context, pane string) (screen.CodexScreen, error),
	prompt func(ctx context.Context, pane, goal string, tabToQueue bool) (string, error),
	sendKeys func(ctx context.Context, pane string, keys ...string) error,
	isTerminal func(error) bool,
	refreshPane func(pane string),
	uncertain func(error) error,
	typed func(pane, goal string),
	confirmWait, confirmStep, goalWait, verdictPoll time.Duration,
) TextPorts {
	return TextPorts{
		logf: logf, takeWrite: takeWrite, sessionOfPane: sessionOfPane, checkReady: checkReady,
		readScreen: readScreen, prompt: prompt, sendKeys: sendKeys,
		isTerminal: isTerminal, refreshPane: refreshPane, uncertain: uncertain, typed: typed,
		goalSet: GoalSet, userMessage: UserMessage,
		confirmWait: confirmWait, confirmStep: confirmStep, goalWait: goalWait, verdictPoll: verdictPoll,
	}
}

func (p TextPorts) log(format string, args ...any) {
	if p.logf != nil {
		p.logf(format, args...)
	}
}

// TextGoal delivers a start goal as an ordinary message when the native /goal
// could not be set, confirmed from the rollout's user messages. It never fails
// the start. native carries the native outcome's path and late timestamp.
func TextGoal(ctx context.Context, id, pane, goal string, native StartOutcome, p TextPorts) {
	if !TextGoalAllowed(goal) { // Codex would take a leading slash for a command, not for text
		p.log("start %s: text goal not sent: it starts with / and would run as a command", id)
		return
	}
	unlock := p.takeWrite(id) // the native step released the lock; this message takes it again
	var once sync.Once
	release := func() { once.Do(unlock) }
	defer release()
	if err := ctx.Err(); err != nil {
		p.log("start %s: text goal not sent: %v", id, err)
		return
	}
	if current := p.sessionOfPane(pane); current != id { // an engine switch may have replaced the agent in the pane
		p.log("start %s: text goal not sent: the pane is no longer this session (%q)", id, current)
		return
	}
	// The same look a send takes first: a draft or an approval is still the user's, for this message too.
	if err := p.checkReady(ctx, pane); err != nil {
		p.log("start %s: text goal not sent: the terminal is not ready for it: %v", id, err)
		return
	}
	if !native.typedAt.IsZero() { // /goal may have landed after its wait ran out: never restate a goal that is set
		// Read the rollout itself, not a background scan that may not have caught up with a late confirmation. This
		// look and the send below are not atomic: a native goal recorded in between still gets the text too. That
		// leaves both the native goal and the same condition as a message, which is harmless, never a second command.
		if p.goalSet(native.path, native.typedAt) {
			p.log("start %s: goal set, confirmed after its wait; no text goal sent", id)
			return
		}
	}
	preEmpty := false
	preQueued := 0
	tabToQueue := false
	if p.readScreen != nil {
		if s, err := p.readScreen(ctx, pane); err == nil {
			if composerBlockedView(s.View) || (s.View == screen.CodexComposer && s.Draft != "") {
				p.log("start %s: text goal not sent: the terminal is no longer ready for it", id)
				return
			}
			preEmpty = s.View == screen.CodexComposer && s.Draft == ""
			preQueued = len(s.Queued)
			tabToQueue = preEmpty && s.TabToQueue
		}
	}
	typedAt := time.Now()
	initialKey, err := p.prompt(ctx, pane, goal, tabToQueue)
	if err != nil {
		p.log("start %s: text goal not typed: %v", id, err)
		return
	}
	if initialKey == "" {
		initialKey = GoalActionSubmitEnter
	}
	rolloutHasText := func() (bool, *proto.GoalInfo) {
		return p.userMessage != nil && p.userMessage(native.path, goal, typedAt), nil
	}
	recorded, _, cleared, err := confirmGoalSubmission(
		ctx, pane, goal, preEmpty, preQueued, true, initialKey,
		rolloutHasText, rolloutHasText,
		p.readScreen, p.sendKeys, p.isTerminal, p.refreshPane, p.uncertain,
		p.confirmWait, p.confirmStep, nil,
	)
	if err != nil {
		if cleared {
			p.log("start %s: cleared unconfirmed text goal draft from the input box: %v", id, err)
		} else {
			p.log("start %s: the text goal may still be in the input box: %v", id, err)
		}
		return
	}
	p.typed(pane, goal)
	release() // typed: another message may follow now, behind this one
	if recorded {
		p.log("start %s: goal delivered as text, confirmed in the rollout", id)
		return
	}
	deadline := time.Now().Add(p.goalWait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			p.log("start %s: the rollout did not show the text goal: %v", id, ctx.Err())
			return
		case <-time.After(p.verdictPoll):
		}
		if p.userMessage(native.path, goal, typedAt) {
			p.log("start %s: goal delivered as text, confirmed in the rollout", id)
			return
		}
	}
	p.log("start %s: the rollout did not show the text goal", id)
}
