package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/compactliveness"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Compacting a nearly full Agent before a message goes in (#11137). The assistant's agent_send asks for it
// (sendOpts.CompactIfFull): rather than starting a replacement that knows nothing of the Agent's work, the Agent's own
// runtime compacts its context (Claude Code's and Codex's /compact; a joined Codex's thread/compact/start, which
// sendLocked picks for /compact, codex_remote_compact.go) and the message goes in after it.
//
//   - Decided at delivery: an Agent mid-turn whose context is already nearly full keeps the message here, not in the
//     runtime's own queue (where nothing could come between the turn and the message), and the node looks again once
//     the turn has ended. One that is not nearly full gets the message as before.
//   - Done when the transcript gains a compaction record after the /compact (Claude Code's compact_boundary, a Codex
//     rollout's compacted / context_compacted) and the Agent no longer works: the runtime's own signals, no fixed
//     wait. Failed when the Agent went back to rest without one, wrote an error, never began (compactStartGrace), its
//     terminal went away, or no record came within compactBeforeSendDeadline; the message is then not sent and the
//     refusal says why.
//   - This terminal and Codex path is separate from idle ACP tasks (compactIdleAgyTask).

var (
	// compactBeforeSendDeadline bounds one compaction: a long conversation's summary takes a few minutes at most.
	compactBeforeSendDeadline = 10 * time.Minute
	// compactStartGrace: how long a /compact (whose submission sendLocked has confirmed) may take to show as work or
	// write its record before it counts as not taken. A failure the runtime wrote ends the wait at once.
	compactStartGrace = 3 * time.Minute
	// compactPoll: how often the transcript and the Agent's status are read while it compacts or finishes a turn.
	compactPoll = 500 * time.Millisecond
	// codexComposerWait bounds how long a resumed Codex may take to show its input box before /compact goes in.
	codexComposerWait = 3 * time.Minute
	// codexStartupLook bounds how long a Codex just resumed is watched for its update offer.
	codexStartupLook = 8 * time.Second
	// compactTurnWait bounds how long a message held for a compaction waits for the Agent's turn to end.
	compactTurnWait = 6 * time.Hour
)

const compactLiveProbeTimeout = 2 * time.Second

// compactNote is what a send asking for compaction did, for session.send's answer: held behind the turn for a
// compaction (held), or compacted before it went in (done).
type compactNote struct{ held, done bool }

type compactNoteKey struct{}

func withCompactNote(ctx context.Context) (context.Context, *compactNote) {
	c := new(compactNote)
	return context.WithValue(ctx, compactNoteKey{}, c), c
}

func noteCompact(ctx context.Context, held, done bool) {
	if c, ok := ctx.Value(compactNoteKey{}).(*compactNote); ok {
		c.held, c.done = c.held || held, c.done || done
	}
}

// compactableRuntime says whether Persona can compact session id with the runtime's own command: Codex on its
// app-server, and Claude Code or Codex in one of Persona's terminals. Otherwise why not, for the log and refusals.
func (n *Node) compactableRuntime(id string) (bool, string) {
	if n.externalCodex(id) || n.codexJoined(id) {
		if _, _, err := n.codexOwner(id); errors.Is(err, errCodexNoOwner) {
			if src, ok := n.codexSource(id); ok && codexDesktopChat(src) {
				// The Codex App's chat: its messages go in as the App's turns (codex_desktop_queue.go), which run no
				// slash command, and the App offers no compaction call: the App compacts on its own.
				return false, "the Codex App runs it, which takes no /compact from Persona"
			}
		}
		return true, ""
	}
	a, ok := n.agent(id)
	if !ok {
		return false, "it does not run in one of Persona's terminals"
	}
	if host.ParsePane(a.PaneID).Kind == host.Botmux {
		return false, "botmux runs it"
	}
	switch a.Agent {
	case "claude", "codex":
		return true, ""
	case "":
		return false, "its runtime is not known"
	}
	return false, a.Agent + " has no compaction Persona can run"
}

// compactBusy reports whether session id is in a turn (working, or held by a dialog inside it) and whether it still
// runs at all.
func (n *Node) compactBusy(id string) (busy, live bool) {
	if n.externalCodex(id) || n.codexJoined(id) {
		if _, t, err := n.codexOwner(id); err == nil {
			return t.status == proto.StatusWorking || t.status == proto.StatusBlocked, true
		}
	}
	a, ok := n.agent(id)
	if !ok {
		return false, false
	}
	return a.AgentStatus == proto.StatusWorking || a.AgentStatus == proto.StatusBlocked, true
}

// contextUse is session id's context as its transcript says it now: what the latest reply saw and the model's window
// (0 when either is unknown, as after a compaction until the next reply).
func (n *Node) contextUse(id string) (tokens, window int) {
	path := n.transcriptPath(id)
	if path == "" {
		return 0, 0
	}
	st, err := os.Stat(path)
	if err != nil {
		return 0, 0
	}
	m := n.metaNow(path, st)
	if m.contextTokens <= 0 {
		return 0, 0
	}
	return m.contextTokens, n.sessionContextWindow(id, "", nil, m)
}

// A task can move to a terminal after advertising idle compaction. Direct pane
// and outside-terminal sends bypass sendCompacting, so they check this too.
func (o sendOpts) checkTerminalCompact(ctx context.Context) error {
	if o.CompactIfFull && o.RequireIdleCompact {
		return agyCompactFailed(ctx, "terminal sessions cannot compact before input")
	}
	return nil
}

// sendCompacting is session.send with CompactIfFull: compacted first when nearly full, else n.send.
func (n *Node) sendCompacting(ctx context.Context, id, text string, images []proto.Image, opts sendOpts) error {
	if err := opts.checkTerminalCompact(ctx); err != nil {
		return err
	}
	compactable, why := n.compactableRuntime(id)
	busy, _ := n.compactBusy(id)
	if n.execution().CompactHeld().Pending(id) {
		busy = true
	}
	tokens, window := n.contextUse(id)
	full := proto.ContextNearlyFull(tokens, window)
	switch compactliveness.DecidePlan(true, compactable, busy, full) {
	case compactliveness.PlanHold:
		n.logf("session %s: context %d of %d, mid-turn: the message waits for the turn, then a compaction", short(id), tokens, window)
		markSendQueued(ctx)
		noteCompact(ctx, true, false)
		n.enqueueSendAfterTurn(id, text, images, opts)
		return nil
	case compactliveness.PlanThenSend:
		unlock, err := n.inputTurn(ctx, id)
		if err != nil {
			return err
		}
		defer unlock()
		return n.compactThenSend(ctx, id, text, images, opts, true)
	}
	if full && !compactable {
		n.logf("session %s: context %d of %d, but %s: sent without compacting", short(id), tokens, window, why)
	}
	return n.send(ctx, id, text, images, opts)
}

// compactThenSend holds the input lock. Only the initial attempt may start a holder on a turn collision.
func (n *Node) compactThenSend(ctx context.Context, id, text string, images []proto.Image, opts sendOpts, allowHold bool) error {
	return n.compactThenSendWithHold(ctx, id, text, images, opts, allowHold, -1)
}

func (n *Node) compactThenSendWithHold(ctx context.Context, id, text string, images []proto.Image, opts sendOpts, allowHold bool, heldOff int64) error {
	held := !allowHold // held behind a turn (sendAfterTurn), or behind the compaction's own turn: the next turn is its own
	if tokens, window := n.contextUse(id); proto.ContextNearlyFull(tokens, window) {
		if ok, _ := n.compactableRuntime(id); ok {
			if compactliveness.SupportsNativeCompaction(n.compactRuntimeAgent(id)) && n.claudeRecentlyCompacted(id, heldOff) {
				n.logf("session %s: Claude already auto-compacted natively; skipping redundant /compact", short(id))
				noteCompact(ctx, false, true)
				held = true
			} else {
				began := time.Now()
				n.logf("session %s: context %d of %d tokens: compacting before the message goes in", short(id), tokens, window)
				if err := n.compactLocked(ctx, id); err != nil {
					cls := compactliveness.ClassifyError(err)
					if cls == compactliveness.ClassHoldTurn {
						if !allowHold {
							return err
						}
						// The turn (often a goal resume) started in the same instant: never force /compact into it. Hold the
						// message behind the turn and compact once it ends (#33691).
						n.logf("session %s: a turn is active before /compact; holding the message until it ends", short(id))
						markSendQueued(ctx)
						noteCompact(ctx, true, false)
						n.enqueueSendAfterTurn(id, text, images, opts)
						return nil
					}
					n.logf("session %s: compaction before the message failed after %s: %v", short(id), time.Since(began).Round(time.Second), err)
					extra := map[string]any{}
					if cls == compactliveness.ClassQuit {
						// A definite exit on a step of Persona's, not the user's: the assistant may resume it again (#11441).
						n.state.Stopped(id, proto.StopCompactFailed)
						extra["agent_quit"] = true
					}
					return refusal(proto.CodeCompactFailed, fmt.Sprintf("its context is nearly full (%d of %d tokens) and compacting it failed: %v. The message was not sent", tokens, window, err), extra)
				}
				n.logf("session %s: compacted in %s; the message goes in now", short(id), time.Since(began).Round(time.Second))
				noteCompact(ctx, false, true)
				held = true
			}
		}
	}
	if held { // whatever ran meanwhile, the manager gives the message's mark to the next turn
		runtimeextras.HeldInput(id, runtimeextras.InputNamed(opts.ClientMsgID, opts.OnceID)).Send(n.peer)
	}
	return n.sendLocked(ctx, id, text, images, opts)
}

func (n *Node) enqueueSendAfterTurn(id, text string, images []proto.Image, opts sendOpts) {
	wait, release := n.execution().CompactHeld().Reserve(id)
	go func() {
		defer release()
		if err := wait(context.Background()); err != nil {
			return
		}
		n.sendAfterTurnLocked(id, text, images, opts)
	}()
}

// sendAfterTurn is a held message: once the Agent's turn has ended, compacted if still nearly full, then
// sent. One that cannot go in leaves the session waiting for the user with why (lostFirst) and notifies the Hub
// immediately so supervised tasks do not sit silently until a periodic poll.
func (n *Node) sendAfterTurn(id, text string, images []proto.Image, opts sendOpts) {
	release := n.execution().CompactHeld().Take(id)
	defer release()
	n.sendAfterTurnLocked(id, text, images, opts)
}

func (n *Node) sendAfterTurnLocked(id, text string, images []proto.Image, opts sendOpts) {
	ctx, cancel := context.WithTimeout(context.Background(), compactTurnWait+compactBeforeSendDeadline)
	defer cancel()
	_, heldOff := n.transcriptSize(id)
	err := compactliveness.RunHeldSend(ctx, func(wctx context.Context) error {
		return n.waitTurnEnd(wctx, id)
	}, func(actx context.Context) error {
		unlock, err := n.inputTurn(actx, id)
		if err != nil {
			return err
		}
		defer unlock()
		return n.compactThenSendWithHold(actx, id, text, images, opts, false, heldOff)
	}, func() {
		n.logf("session %s: another turn started before the held compaction; waiting for it to end", short(id))
	})
	if err != nil {
		n.logf("session %s: the message held for a compaction did not go in: %v", short(id), err)
		n.lostFirst.set(id, fmt.Sprintf(lostCompact, err), time.Now())
	} else {
		n.lostFirst.clear(id)
	}
	if n.peer != nil {
		_ = n.peer.Notify(nodeproto.EventCompactDelivery, compactliveness.CompactDeliveryEvent(id, opts.ClientMsgID, err))
	}
	n.notifySessionsSoon()
}

// lostCompact is why a session waits for the user when a message held for a compaction did not go in.
const lostCompact = "上下文快满了，消息要等压缩完再送，但没有送进去（%v）：看看电脑上的终端，再把消息重发一遍。" // i18n-ignore: node status text, as the other lostFirst reasons

// waitTurnEnd waits until session id is no longer in a turn (compactTurnWait at most).
func (n *Node) waitTurnEnd(ctx context.Context, id string) error {
	return compactliveness.WaitTurnEnd(ctx, compactPoll, compactTurnWait, compactliveness.GoneTicks, func(pctx context.Context) (busy, live, collision bool) {
		busy, live = n.compactBusy(id)
		if live && !busy {
			collision = n.compactTurnCollisionNow(pctx, id, "")
		}
		return busy, live, collision
	})
}

// compactLocked types /compact into session id (sendLocked: a joined Codex's thread/compact/start) and waits for it
// to finish, as compactProgress reads it; with its input lock held.
func (n *Node) compactLocked(ctx context.Context, id string) error {
	path, size := n.transcriptSize(id)
	off := max(int64(0), size)
	before, _ := n.contextUse(id)
	if err := n.codexComposerReady(ctx, id); err != nil {
		return err
	}
	pane := n.paneOf(id)
	if a, ok := n.agent(id); ok && a.PaneID != "" {
		pane = a.PaneID
	}
	// A goal resume or another turn can start in the same instant the send is decided. Typing /compact into a live
	// turn is not taken (the rollout records no command) and used to be misread as the Agent quitting (#33691):
	// hand the message back to the hold-for-turn-end path instead.
	if n.compactTurnCollisionNow(ctx, id, pane) {
		return compactliveness.ErrTurnActive
	}
	if err := n.sendLocked(ctx, id, "/compact", nil, sendOpts{}); err != nil {
		if !maybeDelivered(err) {
			return fmt.Errorf("/compact was not taken: %w", err)
		}
		// Typed, but its screen did not confirm it in time (a Codex busy compacting a large context shows no empty box):
		// what the transcript and the agent's status say decides, as for any compaction.
		n.logf("session %s: /compact typed, not confirmed on screen (%v): waiting for its record", short(id), err)
	}
	err := compactliveness.WaitForRecord(
		ctx, path, off, before, compactPoll, compactStartGrace, compactBeforeSendDeadline, compactliveness.GoneTicks,
		func() (bool, compactliveness.Observation) {
			busy, registered := n.compactBusy(id)
			return busy, n.compactLivenessObservation(ctx, id, pane, registered)
		},
		func() string { return n.transcriptPath(id) },
		func() int { now, _ := n.contextUse(id); return now },
	)
	if errors.Is(err, compactliveness.ErrGone) {
		// The gone result already passed the debounce and live-evidence cross-check in the probe. Attach the terminal's
		// last lines when a pane is known; without one keep the generic gone wording but still mark it a confirmed quit.
		if pane == "" {
			return compactliveness.NewConfirmedQuitError(compactliveness.ErrGone)
		}
		return compactliveness.NewConfirmedQuitError(n.agentExited(ctx, pane, "after /compact was typed, before any compaction was recorded"))
	}
	return err
}

func (n *Node) transcriptSize(id string) (string, int64) {
	path := n.transcriptPath(id)
	if st, err := os.Stat(path); path != "" && err == nil {
		return path, st.Size()
	}
	return path, -1
}

func (n *Node) compactMeta(id string, bg bool) (string, quickMeta, bool) {
	path := n.transcriptPath(id)
	st, err := os.Stat(path)
	if path == "" || err != nil {
		return "", quickMeta{}, false
	}
	if bg {
		return path, n.metaNow(path, st), true
	}
	return path, n.metaQuick(path, st), true
}

func (n *Node) compactRuntimeAgent(id string) string {
	if n.externalCodex(id) || n.codexJoined(id) {
		return "codex"
	}
	if a, ok := n.agent(id); ok && a.Agent != "" {
		return a.Agent
	}
	if _, m, ok := n.compactMeta(id, false); ok {
		return map[bool]string{true: "codex", false: "claude"}[m.codex]
	}
	return ""
}

func (n *Node) claudeRecentlyCompacted(id string, heldOff int64) bool {
	path, m, ok := n.compactMeta(id, true)
	return ok && compactliveness.ClaudeRecentlyCompacted(path, heldOff, m.contextCompacted, m.lastCompactAt, time.Now(), compactliveness.ClaudeRecentCompactWindow)
}

func (n *Node) claudeRolloutFresh(id string) bool {
	_, m, ok := n.compactMeta(id, false)
	return ok && compactliveness.ClaudeRolloutFresh(m.claudeTurn, m.turnClosed, m.contentAt, time.Now(), hooks.ClaudeFresh)
}

// compactRolloutFresh reports whether id's rollout tail has an open turn with activity inside codexFreshWorking.
func (n *Node) compactRolloutFresh(_ context.Context, id string) bool {
	_, m, ok := n.compactMeta(id, false)
	return ok && compactliveness.FreshOpenTurn(m.turnOpen, m.turnActivityAt, time.Now(), codexFreshWorking)
}

// compactTurnCollisionNow checks host/TUI/fresh-rollout signs; a stale turn or an under-way Codex compaction is no collision.
func (n *Node) compactTurnCollisionNow(ctx context.Context, id, pane string) bool {
	busy, _ := n.compactBusy(id)
	pctx, cancel := context.WithTimeout(ctx, compactLiveProbeTimeout)
	defer cancel()
	a, hasAgent := n.agent(id)
	if pane == "" {
		if pane = n.paneOf(id); pane == "" && hasAgent {
			pane = a.PaneID
		}
	}
	return compactliveness.ProbeRuntimeTurnCollision(
		pctx, n.compactRuntimeAgent(id), busy, n.claudeRolloutFresh(id), n.compactRolloutFresh(pctx, id),
		func(c context.Context) bool {
			_, compacting := n.ccPlugins.compaction(id)
			if (hasAgent && claude.SpinnerTitle(a.RawTitle)) || compacting {
				return true
			}
			text, err := n.readPane(c, pane, "recent", claude.LiveLines)
			return pane != "" && err == nil && !claude.AtRestOnScreen(text)
		},
		func(c context.Context) (bool, bool) {
			if pane == "" {
				return false, false
			}
			sc, err := n.codexScreen(c, pane)
			return err == nil && sc.Working, err == nil && sc.Compacting
		},
	)
}

// compactLivenessObservation gathers one gone decision's facts when the inventory no longer lists id. A definite
// terminal death confirms immediately; a readable TUI or fresh rollout turn is live evidence; an unreadable
// read says nothing and leaves the tracker debouncing.
func (n *Node) compactLivenessObservation(ctx context.Context, id, pane string, registered bool) compactliveness.Observation {
	pctx, cancel := context.WithTimeout(ctx, compactLiveProbeTimeout)
	defer cancel()
	return compactliveness.ObserveRuntimeLiveness(
		pctx, n.compactRuntimeAgent(id), registered,
		func(c context.Context) (bool, bool) {
			terminal, evidence := false, false
			if pane != "" {
				if text, err := n.readPane(c, pane, "recent", claude.LiveLines); err != nil {
					terminal = isTerminalPaneError(err)
				} else {
					_, spinner := claude.ParseStatus(text)
					dialogOpen := screen.ParseDialog(text) != nil || screen.Choosing(text) || claude.TrustDialogShown(text)
					evidence, terminal = compactliveness.ClaudeScreenEvidence(claude.InputBoxVisible(text), spinner, dialogOpen, false)
				}
			}
			if !terminal {
				_, compacting := n.ccPlugins.compaction(id)
				evidence = evidence || compacting || n.claudeRolloutFresh(id)
			}
			return terminal, evidence
		},
		func(c context.Context) (bool, bool) {
			terminal, evidence := false, false
			if pane != "" {
				if sc, err := n.codexScreen(c, pane); err != nil {
					terminal = isTerminalPaneError(err)
				} else {
					evidence, terminal = compactliveness.ScreenEvidence(sc.View, sc.Working, sc.Compacting, false)
				}
			}
			return terminal, evidence || (!terminal && n.compactRolloutFresh(c, id))
		},
	)
}

func isTerminalPaneError(err error) bool {
	return herdr.IsPaneNotFound(err) || errors.Is(err, host.ErrNotRunning) || errors.Is(err, errTerminalFinished)
}

// codexComposerReady waits, for a Codex in one of Persona's terminals that does not go through its app-server, until
// its TUI shows an empty input box: a Codex just resumed (codex resume <id>) reads its whole rollout first, and a
// /compact typed before the box is there is lost. Codex's own update offer (default: Update now, which installs and
// quits) is skipped with Esc as a start skips it (codexSkipUpdateKeys, #11316); any other dialog with numbered options
// is never taken for the box, and refuses with its first line, as does a draft.
func (n *Node) codexComposerReady(ctx context.Context, id string) error {
	if n.externalCodex(id) || n.codexJoined(id) {
		return nil
	}
	a, ok := n.agent(id)
	if !ok || a.Agent != "codex" {
		return nil
	}
	return compactliveness.WaitCodexComposerReady(
		ctx, compactPoll, codexComposerWait, codexDialogPause, compactliveness.GoneTicks,
		func() bool { _, live := n.agent(id); return live },
		func(w context.Context) compactliveness.Observation {
			return n.compactLivenessObservation(w, id, a.PaneID, false)
		},
		func(w context.Context) (string, error) { return n.readPane(w, a.PaneID, "visible", screen.DialogLines) },
		func(w context.Context, keys ...string) error { return n.sendKeys(w, a.PaneID, keys...) },
		func(w context.Context) (screen.CodexScreen, error) { return n.codexScreen(w, a.PaneID) },
		func(c context.Context) error {
			return n.agentExited(c, a.PaneID, "after it was resumed, before it showed its input box")
		},
		func() { n.logf("session %s: skipped Codex's update offer before /compact", short(id)) },
		func(draft string) error { return refusal(screen.InputDraft, codexask.DraftMessage(draft), nil) },
	)
}

// settleCodexStartup is what a Codex just started or resumed in pane may show before its input box: its update offer
// is skipped (Esc) when it shows within codexStartupLook; anything else is left for the next send's checks.
func (n *Node) settleCodexStartup(ctx context.Context, pane string) {
	compactliveness.SettleCodexStartup(
		ctx, codexStartupLook, codexStep,
		func(l context.Context) (string, error) { return n.readPane(l, pane, "visible", screen.DialogLines) },
		func(l context.Context, keys ...string) error { return n.sendKeys(l, pane, keys...) },
		func() { n.logf("pane %s: skipped Codex's update offer after its start", pane) },
	)
}

// agentExited is the error for an agent that left its pane at step, with the pane's last lines (an update that
// ran, a crash) so the refusal says where and why it quit.
func (n *Node) agentExited(ctx context.Context, pane, step string) error {
	shown, _ := n.readPane(context.WithoutCancel(ctx), pane, "recent-unwrapped", 30)
	if last := strings.TrimSpace(lastLines(shown, 6)); last != "" {
		return fmt.Errorf("the agent quit %s; its terminal shows:\n%s", step, last)
	}
	return fmt.Errorf("the agent quit %s", step)
}
