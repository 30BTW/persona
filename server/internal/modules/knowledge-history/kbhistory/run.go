package kbhistory

import (
	"context"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/textfmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kb"
)

// One step of a chat's import: one call (and the image downloads of the page it answered), its messages written,
// its state saved. What the selection reads of the chat (historyWork.need, kb.Selection.ReadChat) decides how:
//
//   - whole: every message, read backwards from the newest page, going on only from the cursor each page answers (a
//     limit is a hint: sources answer more or fewer), until the start of the conversation (AtStart, position 0) or
//     as far back as the chat's days go (the source's back_days, else the deciding rule's).
//   - personal (only what the mentions and mine rules keep), from a source that cannot search: the same read,
//     through kb.AnchorFilter around the owner's messages (the mine rule's context on each side), and the messages
//     that mention the owner on their own.
//   - personal, from a source that can: windows by position around the anchors its search found
//     (kbhistory/anchor.go).
//
// Either way WriteHistory judges every message again by the selection: the read only bounds what it is handed.

// step makes the chat's next call; done: the chat needs none any more.
func (d *historyDriver) step(ctx context.Context, work *historyWork, anchors *historyAnchorsCache) (bool, error) {
	w := *work
	e, err := d.eng(ctx)
	if err != nil {
		return false, halt(false, "kb_unavailable")
	}
	st, err := d.loadState(e, w)
	if err != nil {
		return false, halt(true, "state_unreadable", "chat", historyHash(d.key, w.chat.FiledAs, w.chat.ID))
	}
	defer func() {
		work.retryAt = st.RetryAt
		work.retrying = st.Retries > 0
	}()
	if st.Finished() {
		return true, nil
	}
	if st.State == kb.HistoryDeferred {
		// Waiting for another read mode or an explicit requeue: never read this chat again in the active queue.
		// The scheduler removes it until source.go queues it again with its cursor intact.
		return true, nil
	}
	switch {
	case w.need.Whole:
		return d.stepBackwards(ctx, e, w, &st)
	case d.info.HistoryAnchors:
		searching := anchors != nil && !anchors.Done
		if anchors != nil && (st.Positions != nil || st.Filter == nil) {
			changed, nonNumeric := anchors.syncPositions(e, w, &st, d.droppedMentionsFor(w.chat.ID))
			if nonNumeric && searching {
				// Non-numeric positions fall back to backward AnchorFilter once anchor search completes.
				return true, nil
			}
			if changed {
				if err := d.saveState(ctx, e, w, &st); err != nil {
					return false, err
				}
				if st.Finished() {
					return true, nil
				}
			}
		}
		if st.Positions != nil {
			done, err := d.stepPositionalMode(ctx, e, w, &st, searching)
			work.verified = d.verifiedChats[w.id]
			return done, err
		}
		if searching {
			// No numeric anchors yet (or filter-mode chat): yield until anchor search finds hits or completes.
			return true, nil
		}
	}
	return d.stepBackwards(ctx, e, w, &st)
}

var errCheckpointOwner = errors.New("history: checkpoint belongs to another conversation")

func (d *historyDriver) matchesCheckpoint(st kb.HistoryState, chat planChat) bool {
	return st.Source == chat.FiledAs && (st.Connector == "" || st.Connector == d.source) && (st.SourceID == "" || st.SourceID == chat.ID)
}

// loadState is the chat's state for what it reads now: a new one when there is none, or when the selection reads more
// of the chat than the state's read covers (it starts over; what was written stays, and a page read twice adds
// nothing). A read that goes on under a narrower selection covers only that from then on (State.Plan).
func (d *historyDriver) loadState(e *kb.Engine, w historyWork) (kb.HistoryState, error) {
	st, ok, err := e.Store.HistoryState(w.id)
	if err != nil {
		return kb.HistoryState{}, err
	}
	if ok && !d.matchesCheckpoint(st, w.chat) {
		return kb.HistoryState{}, errCheckpointOwner
	}
	mode := historyMode(w.need)
	if !ok || !Covers(st.Plan, w.need) {
		st = kb.HistoryState{Source: w.chat.FiledAs, Mode: mode, State: kb.HistoryRunning, Read: st.Read, Written: st.Written,
			Deferred: st.Deferred}
	}
	if !st.Finished() {
		// A whole read can advance its cursor without buffering any messages.
		// Only an empty filter with no cursor signals a visibility recheck.
		if d.info.HistoryAnchors && !w.need.Whole && st.Plan != nil && st.Plan.Whole && (st.Cursor != "" || st.Filter != nil && st.Filter.Read > 0) {
			st.Cursor, st.Filter = "", nil
		}
		need := w.need
		st.Plan, st.Mode = &need, mode
	}
	if st.State == kb.HistoryPaused {
		st.State = kb.HistoryRunning
	}
	return st, nil
}

func (d *historyDriver) saveState(ctx context.Context, e *kb.Engine, w historyWork, st *kb.HistoryState) error {
	st.Connector, st.SourceID = d.source, w.chat.ID
	st.UpdatedAt = d.now().UTC()
	if err := e.Store.PutHistoryState(w.id, *st); err != nil {
		return failed(ctx, "state_save_failed", err)
	}
	d.recordChatProgress(w.chat.FiledAs, w.chat.ID, *st)
	return nil
}

// kbChat names the chat for WriteHistory.
func (d *historyDriver) kbChat(w historyWork) *kb.Chat {
	kind := w.chat.Kind
	if kind == Unlisted {
		kind = connectorwire.HistoryKindGroup
	}
	return &kb.Chat{Connector: d.source, Source: w.chat.FiledAs, SourceID: w.chat.ID, Kind: kind, Name: w.chat.Name}
}

// historyMine picks the owner's own messages: the anchors the mine rule's context is read around.
func historyMine(m kb.SourceMessage) bool { return m.Mine }

// historyMention: the message mentions the owner (by name, or an @all: the selection decides whether that counts).
func historyMention(m kb.SourceMessage) bool { return m.Mentioned || m.MentionedAll }

// historyKey tells messages apart within a read: the source's id, else where and when it is and what it says.
func historyKey(m kb.SourceMessage) string {
	if m.ID != "" {
		return m.ID
	}
	return m.Position + "\x00" + m.At.UTC().Format(time.RFC3339Nano) + "\x00" + m.SenderID + "\x00" + m.Text
}

// pick is what a backward read hands to WriteHistory of msgs (oldest first, within the chat's days), and which of
// them are within the personal rules' context of an anchor (nearMine for the owner's messages, nearMention for the
// ones that mention the owner; the maps feed HistoryWrite's NearMine/NearMention). flush: the read reached its end.
// mentionPred is the Selection's single mention-anchor predicate for the chat's resolved history view
// (Selection.MentionOwns over MessageFactsOf): it applies include_all and IgnoreBotSenders exactly as Evaluate does,
// so a bot/agent @-mention the rule ignores neither becomes a kept anchor nor opens a NearMention window.
//
//   - whole: every message. When a personal rule reads context, the filter around that class's anchors runs too, so
//     the lines around them keep that rule's days: those it brings from newer pages are handed again, and
//     WriteHistory notes the rule on the line already there.
//   - personal: kb.AnchorFilter (its state kept between pages in st.Filter) keeps the owner's messages with the mine
//     rule's context on each side and, when the mentions rule has a context, the mention anchors with their own
//     context; when mention context is zero the messages that mention the owner are kept on their own, marking each
//     gap with an omission line.
//
// Every message a window keeps counts as near to that window's anchor class: one that also matches the other class
// is reported to both and WriteHistory keeps it as long as the longer of both rules, never shorter than either. One
// kept on its own (a mention outside every window with no mention context) is not near, as daily ingestion would
// judge it.
func (d *historyDriver) pick(w historyWork, mineSpan, mentionSpan int, mentionPred func(kb.SourceMessage) bool, st *kb.HistoryState, msgs []kb.SourceMessage, flush bool) ([]kb.SourceMessage, map[string]bool, map[string]bool) {
	whole := w.need.Whole
	var out []kb.SourceMessage
	nearMine := map[string]bool{}
	nearMention := map[string]bool{}
	in := map[string]bool{}
	add := func(m kb.SourceMessage) {
		if m.Type == kb.TypeOmitted {
			if !whole { // a whole read leaves nothing out
				out = append(out, m)
			}
			return
		}
		if k := historyKey(m); !in[k] {
			in[k] = true
			out = append(out, m)
		}
	}
	if whole {
		for _, m := range msgs {
			add(m)
		}
	}
	f := kb.NewAnchorFilter(nil, mineSpan, st.Filter)
	if mineSpan == 0 {
		f.Span = -1 // the owner's messages alone
	}
	// In a personal read the mine predicate is the selector (an owner message with zero span is kept alone by the
	// filter). In a whole read every message is already out; the filter only marks context neighbours, so the mine
	// class is active only when it has a context width.
	if w.need.Mine || whole && mineSpan > 0 {
		f.Anchor = historyMine
	}
	switch {
	case w.need.Mentions && !whole && mentionSpan == 0:
		// Mention anchors without a context window: the mentioned message alone, kept by Keep (the filter tells no
		// near callback for it, so WriteHistory judges it by its own facts through the same selection predicate).
		f.Keep = mentionPred
	case mentionSpan > 0 && (w.need.Mentions || whole):
		// Mention anchors with their own ±context window, as first-class window anchors.
		f.MentionAnchor = mentionPred
		f.MentionSpan = mentionSpan
	}
	f.NearMine = func(m kb.SourceMessage) { nearMine[historyKey(m)] = true }
	f.NearMention = func(m kb.SourceMessage) { nearMention[historyKey(m)] = true }
	if f.Anchor == nil && f.MentionAnchor == nil && f.Keep == nil {
		return out, nearMine, nearMention
	}
	got := f.Push(msgs)
	if flush {
		got = append(got, f.Flush()...)
	}
	fs := f.State()
	st.Filter = &fs
	for _, m := range got {
		add(m)
	}
	return out, nearMine, nearMention
}

// A narrower selection can change how the next page must be read. Give the
// scheduler the unchanged cursor so it can choose the right mode again.
var errPageRescheduled = errors.New("history: page selection changed")

// pagePlan checks the exact chat after pacing and again before accepting a
// reply. STOP keeps its usual boundary (before the next call). A withdrawn
// source or approval cannot authorize a write or advance the cursor.
func (d *historyDriver) pagePlan(ctx context.Context, w historyWork) (*Plan, error) {
	cfg := d.cfg(ctx)
	if _, ok := cfg.Source(d.source); !cfg.On() || !ok {
		return nil, halt(false, "not_listed")
	}
	e, err := d.eng(ctx)
	if err != nil {
		return nil, halt(false, "kb_unavailable")
	}
	p, ok, err := LoadPlan(d.data, d.source)
	if err != nil || !ok || p.Source() != d.source {
		return nil, halt(false, "not_approved")
	}
	sel, ret := Selection(e)
	archived, _ := e.Store.Chat(w.id)
	facts, need, ok := p.ApprovedChat(sel, ret, w.id, archived)
	if !ok {
		// Let the normal gate persist and report any widening.
		if err := d.gate(ctx); err != nil {
			return nil, err
		}
		return nil, halt(false, "not_approved")
	}
	if facts != chatFacts(d.source, w.chat) {
		return nil, halt(false, "not_approved")
	}
	if need != w.need {
		return nil, errPageRescheduled
	}
	return p, nil
}

// page reads one page of the chat (one call).
func (d *historyDriver) page(ctx context.Context, w historyWork, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, Call, error) {
	pc := d.pagePacer()
	q.Chat = w.chat.ID
	if q.Limit == 0 {
		q.Limit = pc.pace.PageLimit
	}
	var page connectorwire.HistoryPage
	c, err := d.call(ctx, pc, "history", w.chat.FiledAs, w.chat.ID, false, func(cctx context.Context) (int, string, string, error) {
		before, err := d.pagePlan(ctx, w)
		if err != nil {
			return 0, "", "", err
		}
		p, err := d.src.Page(cctx, d.source, q)
		// Errors and pace hints never commit a page. In particular, a source
		// stop still applies to other chats if this chat just lost approval.
		if err == nil && p.Pace == nil {
			after, check := d.pagePlan(ctx, w)
			if check != nil {
				return 0, "", "", check
			}
			// A live requeue renews approval without replacing the listing.
			// Both checks must still authorize the exact same work.
			if !before.GeneratedAt().Equal(after.GeneratedAt()) {
				return 0, "", "", halt(false, "not_approved")
			}
		}
		page = p
		if p.Fill != "" {
			if d.info.HistoryFill != "" && p.Fill != d.info.HistoryFill {
				// A page-reported mode changed while other chats were still reading. Persist the new mode together
				// with the pending-release marker (never one without the other) so a restart cannot strand deferred
				// chats. The writer releases them at its next checkpoint; subsequent calls immediately route to the new track.
				d.setStatus(d.source, func(st *SourceStatus) {
					st.requestRequeue()
					st.HistoryFill = p.Fill
				})
				d.log(LogLine{Event: "fill_changed", historyReason: NewReason("fill_changed")})
			}
			d.info.HistoryFill = p.Fill
		}
		return len(p.Messages), pageResult(p), paceText(p.Pace), err
	})
	// A connector may flag an empty read budget as deferred even though its cursor
	// proves a directional scan crossed deleted positions. Ordinary gaps still wait.
	if page.Deferred && page.Advances(q) {
		page.Deferred = false
	}
	return page, c, err
}

func pageResult(p connectorwire.HistoryPage) string {
	switch {
	case p.Pace != nil:
		return "paced"
	case p.Deferred:
		return "deferred"
	case p.Unreadable:
		return "unreadable"
	}
	return "ok"
}

func paceText(p *connectorwire.Pace) string {
	switch {
	case p == nil:
		return ""
	case p.Stop:
		return "stop"
	}
	return fmt.Sprintf("retry_after=%d", p.RetryAfterMS)
}

// answered handles what a page call came to before its messages are written: the gate ended the run (the chat is
// paused), the call failed, the source paced or the chat is unreadable. handled false: the page is to be written.
// unreadable writes what can be kept of an unreadable chat (nil: nothing).
func (d *historyDriver) answered(ctx context.Context, e *kb.Engine, w historyWork, st *kb.HistoryState, page connectorwire.HistoryPage,
	c Call, callErr error, unreadable func() error) (handled, done bool, err error) {
	if callErr != nil {
		st.State, st.LastError = kb.HistoryPaused, "stopped"
		if serr := d.saveState(ctx, e, w, st); serr != nil {
			return true, false, serr
		}
		return true, false, callErr
	}
	if c.err != nil && ctx.Err() != nil {
		return true, false, ctx.Err()
	}
	if c.err == errPageRescheduled {
		return true, false, d.after(ctx, c)
	}
	if _, halted := c.err.(*Halt); halted {
		return true, false, c.err
	}
	if c.err != nil {
		outcome, code := c.Classify()
		return d.outcome(ctx, e, w, st, c, outcome, code, nil)
	}
	if p := page.Pace; p != nil {
		if p.Stop {
			st.State, st.LastError = kb.HistoryPaused, "source_stop"
			if err := d.saveState(ctx, e, w, st); err != nil {
				return true, false, err
			}
			return true, false, historySourceStop(p)
		}
		return d.outcome(ctx, e, w, st, c, historyPauseIt, paceText(p), nil)
	}

	if page.Deferred {
		code := historyDeferredCode(page.DeferredReason)
		if page.Retry && code != "visibility_excluded" {
			if scheduleRetry(st, page.Remaining, d.now()) {
				st.State, st.LastError = kb.HistoryRunning, ""
				st.Deferred++
				if err := d.saveState(ctx, e, w, st); err != nil {
					return true, false, err
				}
				return true, false, d.after(ctx, c)
			}
			code = "stalled:" + code
		}
		return d.outcome(ctx, e, w, st, c, historyDeferred, code, nil)
	}
	if page.Unreadable {
		return d.outcome(ctx, e, w, st, c, historyUnreadable, "unreadable", unreadable)
	}
	clearRetry(st)
	return false, false, nil
}

// historyDeferredCode is the stable reason kept in the chat state and shown in status. An empty or overlong source
// value falls back to a generic code; it is never used as free-form log text.
func historyDeferredCode(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "deferred"
	}
	return textfmt.Clip(reason, 80)
}

// historySourceStop is the stop a source asked for (Pace.Stop), with its own words.
func historySourceStop(p *connectorwire.Pace) *Halt {
	h := halt(true, "source_stop")
	h.why.Text = textfmt.Clip(strings.TrimSpace(p.Reason), 200)
	return h
}

// outcome acts on what a call came to for the chat: pause and read the same again, stop everything, or end the
// chat (error, unreadable).
func (d *historyDriver) outcome(ctx context.Context, e *kb.Engine, w historyWork, st *kb.HistoryState, c Call,
	o historyOutcome, code string, unreadable func() error) (handled, done bool, err error) {
	switch o {
	case historyPauseIt:
		st.State, st.LastError = kb.HistoryPaused, code
		if err := d.saveState(ctx, e, w, st); err != nil {
			return true, false, err
		}
		if c.stop != nil { // the call was also the second very slow one
			return true, false, c.stop
		}
		if err := d.pause(ctx, d.pauseWait(code), pauseFor(code)); err != nil {
			return true, false, err
		}
		return true, false, d.after(ctx, c)
	case StopIt:
		st.State, st.LastError = kb.HistoryPaused, code
		if err := d.saveState(ctx, e, w, st); err != nil {
			return true, false, err
		}
		return true, false, HaltWhy(true, c.stopWhy(code))
	case historyUnreadable:
		clearRetry(st)
		if unreadable != nil && st.Deferred == 0 && c.err == nil {
			if err := d.after(ctx, c); err != nil {
				return true, false, err
			}
			c = Call{} // the original call's stop/rest has already been honored
			if err := unreadable(); err != nil {
				return true, false, err
			}
		}
		st.State, st.LastError = kb.HistoryUnreadable, ""
	case historyDeferred:
		// Keep Cursor, Positions, Filter and the counters exactly as they were: the next read starts at the same
		// place once the source can serve it. Done is false; returning done true only removes it from this run's
		// active work queue.
		st.State, st.LastError = kb.HistoryDeferred, code
		st.Deferred++
		st.DeferredReason = code
		st.DeferredFill = d.info.HistoryFill
	default:
		clearRetry(st)
		st.State, st.LastError = kb.HistoryError, code
	}
	if err := d.saveState(ctx, e, w, st); err != nil {
		return true, false, err
	}
	return true, true, d.after(ctx, c)
}

// pauseWait is how long a pause for code lasts: what the source asked (retry_after) and a little more, else 5–10
// minutes.
func (d *historyDriver) pauseWait(code string) time.Duration {
	if ms, ok := strings.CutPrefix(code, "retry_after="); ok {
		n, _ := strconv.ParseInt(ms, 10, 64)
		return time.Duration(n)*time.Millisecond + time.Duration((5+25*d.rng.Float64())*float64(time.Second))
	}
	return historyTransientWait + time.Duration(d.rng.Float64()*float64(historyTransientWait))
}

// mediaEnabled says whether this source's history imports may fetch attachments. The connector must offer media,
// and kb.history.sources.<source>.media may explicitly turn it off; omitted keeps the existing behavior.
func (d *historyDriver) mediaEnabled() bool {
	return d.info.Media && d.sourceCfg.Media.Allows()
}

// write writes msgs of the chat (WriteHistory, with the source's images when it hands them over). When an image's
// download was cut short (a stop, a pause that ran out, the import turned off), nothing of the page is written: the
// caller returns the halt without saving its state, so the page is read again on resume and its images with it (the
// ones already saved are not downloaded twice). A write cut off by the run's context ending (a shutdown) ends the run
// the same way, with no stop (failed). nearMine/nearMention are the window membership maps pick/stepPositional built.
func (d *historyDriver) write(ctx context.Context, e *kb.Engine, w historyWork, msgs []kb.SourceMessage, nearMine, nearMention map[string]bool) (int, error) {
	if len(msgs) == 0 {
		return 0, nil
	}
	facts := chatFacts(d.source, w.chat)
	opt := kb.HistoryWrite{Mode: historyMode(w.need), Chat: &facts}
	writeOK := false
	// Judge the batch with the same per-source history view the plan and the windows used: when the source has an
	// independent History[source].Messages rule set, WriteHistory must not fall back to the daily selection (which
	// could store or attribute the window messages differently).
	if sel, _ := Selection(e); sel != nil {
		view := sel.HistoryView(d.source)
		opt.Selection = &view
	}
	if d.mediaEnabled() {
		// The staging key must use the chat's filing source, the same identity the download closure stores and
		// loads under (w.chat.FiledAs can differ from the connector's d.source for a chat filed under one of the
		// connector's ArchiveSources, #26643 ARK P3); fall back to the connector source for hand-built work.
		filing := w.chat.FiledAs
		if filing == "" {
			filing = d.source
		}
		page := newMediaStagingPage(d.data, filing, w.chat.ID)
		opt.Download = d.download(ctx, w, page)
		// The page's day files are merged only when WriteHistory returns nil; an aborted download returns
		// ErrDownloadAborted and keeps the staging entries for the resume.
		defer func() {
			if writeOK {
				page.commit()
			}
		}()
	}
	if len(nearMine) > 0 {
		opt.NearMine = func(m kb.SourceMessage) bool { return nearMine[historyKey(m)] }
	}
	if len(nearMention) > 0 {
		opt.NearMention = func(m kb.SourceMessage) bool { return nearMention[historyKey(m)] }
	}
	added, err := historyWriteKB(e, ctx, d.kbChat(w), msgs, opt)
	writeOK = err == nil
	if errors.Is(err, kb.ErrDownloadAborted) {
		if h := d.takeHalt(); h != nil {
			return 0, h
		}
		return 0, halt(false, "image_aborted")
	}
	if err != nil {
		return added, failed(ctx, "write_failed", err)
	}
	return added, nil
}

// takeHalt is the halt an image download met while a page was written (nil: none), cleared.
func (d *historyDriver) takeHalt() error {
	h := d.halted
	d.halted = nil
	return h
}

// stepBackwards reads the chat's next page backwards: every message (whole), or what the personal rules keep (pick).
func (d *historyDriver) stepBackwards(ctx context.Context, e *kb.Engine, w historyWork, st *kb.HistoryState) (bool, error) {
	page, c, callErr := d.page(ctx, w, connectorwire.HistoryQuery{Before: st.Cursor})
	if handled, done, err := d.answered(ctx, e, w, st, page, c, callErr, nil); handled {
		return done, err
	}
	msgs := page.Messages
	cut := e.CutoffFor(w.need.Days)
	reached := page.AtStart() || page.Older == "" || historyAtZero(msgs) || historyBefore(msgs, cut)
	if !reached && page.Older == st.Cursor {
		// The source answered the same cursor: going on would read the same page forever.
		_, done, err := d.outcome(ctx, e, w, st, c, historyChatError, "cursor_stuck", nil)
		return done, err
	}
	sel, _ := Selection(e)
	hsel := sel.HistoryView(d.source)
	// The anchor predicate is the Selection's single mention rule for this chat's filing source, so the
	// backward filter and WriteHistory's Evaluate apply include_all and IgnoreBotSenders identically.
	mentionPred := func(m kb.SourceMessage) bool {
		return hsel.MentionOwns(w.chat.FiledAs, kb.MessageFactsOf(m))
	}
	out, nearMine, nearMention := d.pick(w, hsel.MineContext(w.chat.FiledAs), hsel.MentionContext(w.chat.FiledAs), mentionPred, st, historyFrom(msgs, cut), reached)
	added, err := d.write(ctx, e, w, out, nearMine, nearMention)
	if err != nil {
		return false, err
	}
	st.Read += len(msgs)
	st.Written += added
	st.LastError = ""
	if reached {
		st.State, st.Cursor = kb.HistoryDone, ""
	} else {
		st.State, st.Cursor = kb.HistoryRunning, page.Older
	}
	if err := d.saveState(ctx, e, w, st); err != nil {
		return false, err
	}
	if h := d.takeHalt(); h != nil {
		return false, h
	}
	return reached, d.after(ctx, c)
}

// historyAtZero: a message at position 0, the first of a conversation whose positions are numbers.
func historyAtZero(msgs []kb.SourceMessage) bool {
	for _, m := range msgs {
		if m.Position == "0" {
			return true
		}
	}
	return false
}

// historyBefore: a message is before the text retention.
func historyBefore(msgs []kb.SourceMessage, cut time.Time) bool {
	for _, m := range msgs {
		if !m.At.IsZero() && m.At.Before(cut) {
			return true
		}
	}
	return false
}

// historyFrom are msgs at or after cut.
func historyFrom(msgs []kb.SourceMessage, cut time.Time) []kb.SourceMessage {
	var out []kb.SourceMessage
	for _, m := range msgs {
		if m.At.IsZero() || !m.At.Before(cut) {
			out = append(out, m)
		}
	}
	return out
}

// download fetches a page's images through the hub (connectors.archive_media), each a paced call of its own: only
// pictures are written (anything else that comes back is refused, so the line keeps its placeholder), and one saved
// already (the page read again after a stop) is not asked for again. A transient error pauses and asks for the same
// image again. A stop (a timeout, an unknown error, the gate during the wait, a pause that ran out) aborts the page's
// write (kb.ErrDownloadAborted): the halt is acted on once WriteHistory returns, and the page is read again later.
//
// page records the references this page touches and owns the staging lifecycle: fetched bytes are persisted in the
// on-disk media-staging cache so an aborted page's images survive into the resume (and a driver/process restart),
// and the entries are released once the page's day files are written.
func (d *historyDriver) download(ctx context.Context, w historyWork, page *mediaStagingPage) kb.DownloadFunc {
	filing := w.chat.FiledAs
	if filing == "" {
		filing = d.source
	}
	_ = pruneMediaStaging(d.data, d.now())
	abort := func(err error) error {
		d.halted = err
		return kb.ErrDownloadAborted
	}
	return func(_ context.Context, ref, dst string) error {
		if d.halted != nil {
			return kb.ErrDownloadAborted
		}
		if info, err := os.Stat(dst); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			page.add(ref)
			return nil
		}
		// #26616: a previous attempt of this same page (possibly in another process) may already have fetched this
		// reference and staged its bytes before a later image aborted the page write. Reuse those bytes instead of
		// asking the source again; they still pass saveHistoryImage's validation and the Engine's content-addressed
		// placement, which deduplicates the blob in attachments/by-hash.
		if staged, ok := loadMediaStaging(d.data, filing, w.chat.ID, ref); ok {
			page.add(ref)
			return saveHistoryImage(staged, dst)
		}
		for {
			var m connectorwire.Media
			c, err := d.call(ctx, d.remotePacer, historyImageMethod, filing, w.chat.ID, true, func(cctx context.Context) (int, string, string, error) {
				got, err := d.src.Media(cctx, d.source, ref)
				m = got
				return 1, "ok", "", err
			})
			if err != nil {
				return abort(err)
			}
			if c.err != nil {
				o, code := c.Classify()
				switch {
				case c.stop != nil:
					return abort(c.stop)
				case o == StopIt:
					return abort(HaltWhy(true, c.stopWhy(code)))
				case o == historyPauseIt:
					if err := d.pause(ctx, d.pauseWait(code), pauseFor(code)); err != nil {
						return abort(err)
					}
					continue // the same image again
				}
				// Gone or refused: this image only; the line keeps its placeholder.
				if err := d.after(ctx, c); err != nil {
					d.halted = err
				}
				return c.err
			}
			saveErr := saveHistoryImage(m, dst)
			if saveErr == nil {
				page.add(ref)
				// Persist the fetched bytes before the page write can abort on a later image: the resume (or a
				// restarted driver) reuses them via the staging cache instead of re-reading the source (#26616).
				if stageErr := storeMediaStaging(d.data, filing, w.chat.ID, ref, m, d.now()); stageErr != nil {
					d.logf("kbhistory: stage media %s: %v", ref, stageErr)
				}
			}
			if err := d.after(ctx, c); err != nil {
				d.halted = err // after the image is saved: the next one aborts, or the page is written and the run ends
			}
			return saveErr
		}
	}
}

// saveHistoryImage writes an image the source handed over (0600): only a picture within the size an attachment may be.
func saveHistoryImage(m connectorwire.Media, dst string) error {
	if !strings.HasPrefix(strings.ToLower(m.Mime), "image/") {
		return fmt.Errorf("not an image: %q", m.Mime)
	}
	if len(m.Data) == 0 || len(m.Data) > connectorwire.ArchiveMediaMost {
		return fmt.Errorf("an image of %d bytes", len(m.Data))
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return os.WriteFile(dst, m.Data, 0o600)
}
