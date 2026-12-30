package historyadapt

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/sdk/go/textfmt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
)

// The assistant's tools for the history import (docs/assistant/knowledge.md "History import"): list a source's plan
// by what the selection reads of each chat and change the selection's per-item settings, see how far it got, stop it,
// approve and resume it. Listing a plan never starts anything: only kb_history_resume does, when the owner says to
// start.

// historyListed is how many chats each group of a listed plan shows (the rest are counted).
const (
	historyListedWhole    = 30
	historyListedPersonal = 30
	historyListedNone     = 20
	historyCloseNames     = 8 // names offered for one that matches no chat
)

// historySetArg is one change kb_history_plan makes to the selection's per-item settings.
type historySetArg struct {
	Chat  string `json:"chat"` // an id, or a chat's exact name
	Read  *bool  `json:"read"`
	Store bool   `json:"store"`
	Days  *int   `json:"days"`
	Reset bool   `json:"reset"` // remove the per-item setting: the rules decide again
}

func unmarshalToolArgs(args json.RawMessage, dst any) error {
	if len(bytes.TrimSpace(args)) == 0 {
		return nil
	}
	return json.Unmarshal(args, dst)
}

func (s *controls) ownerTool(ctx context.Context, slot knowledgeuihost.Installation, name string, args json.RawMessage) (string, error) {
	l := s.host.Lang(ctx)
	e, err := s.host.HistoryAssets(ctx)
	if err != nil {
		return "", err
	}
	cfg := s.host.HistorySettings(ctx)
	switch name {
	case "kb_history_stop":
		var a struct{ Reason string }
		if err := unmarshalToolArgs(args, &a); err != nil {
			return "", err
		}
		if e.ReadOnly() {
			return "", history.ErrReadOnly
		}
		return s.historyStop(ctx, l, e, a.Reason)
	}
	if e.ReadOnly() {
		return "", history.ErrReadOnly
	}
	if !cfg.On() {
		return i18n.T(l, "assistant-kb_history.off"), nil
	}
	switch name {
	case "kb_history_plan":
		var a struct {
			Source   string          `json:"source"`
			Set      []historySetArg `json:"set"`
			BackDays json.RawMessage `json:"back_days"`
		}
		if err := unmarshalToolArgs(args, &a); err != nil {
			return "", err
		}
		sources, msg := historySources(l, cfg, a.Source)
		if msg != "" {
			return msg, nil
		}
		if len(a.Set) > 0 || len(a.BackDays) > 0 {
			if len(sources) != 1 {
				return i18n.T(l, "assistant-kb_history.set_needs_source"), nil
			}
			return s.historySetItems(ctx, l, e, sources[0], a.Set, a.BackDays)
		}
		var b strings.Builder
		for i, src := range sources {
			if i > 0 {
				b.WriteString("\n")
			}
			b.WriteString(s.historyPlanText(ctx, l, e, src))
		}
		return b.String(), nil
	case "kb_history_resume":
		var a resumeInput
		if err := unmarshalToolArgs(args, &a); err != nil {
			return "", err
		}
		if a.Source == "" {
			return i18n.T(l, "assistant-kb_history.resume_needs_source"), nil
		}
		sources, msg := historySources(l, cfg, a.Source)
		if msg != "" {
			return msg, nil
		}
		return s.historyResume(ctx, slot, l, e, sources[0], a)
	}
	return "", fmt.Errorf("no tool %q", name)
}

// historySources are the configured sources a call names (all of them for ""), or a message saying why none.
func historySources(l i18n.Lang, cfg *history.KBHistory, source string) ([]history.KBHistorySource, string) {
	if len(cfg.Sources) == 0 {
		return nil, i18n.T(l, "assistant-kb_history.no_sources")
	}
	if source == "" {
		return cfg.Sources, ""
	}
	if src, ok := cfg.Source(source); ok {
		return []history.KBHistorySource{src}, ""
	}
	var names []string
	for _, s := range cfg.Sources {
		names = append(names, s.Name)
	}
	return nil, i18n.T(l, "assistant-kb_history.not_listed", i18n.Args{"source": source, "sources": strings.Join(names, ", ")})
}

// busy: the import runs now, in this process or another (a fresh lease): the list is not refreshed
// then, so a tool's call never comes between the import's paced ones.
func (s *controls) busy(data string) bool {
	lease, ok := readLease(data)
	return ok && time.Since(lease.Heartbeat) < leaseStale
}

func (s *controls) reviewPlan(ctx context.Context, e assistantwire.KBHistoryAssets, p assistantwire.KBHistoryPlan, refreshed bool) (int, error) {
	n, err := p.Review(refreshed)
	if err == nil && n > 0 {
		why := newReason("plan_changed", "count", strconv.Itoa(n))
		s.stopped(ctx, p.Source(), why)
	}
	return n, err
}

// historyPlanText refreshes the source's plan from its list (unless the import runs or is stopped) and lists it by
// what the selection reads of each chat. An approval the selection now reads more than is taken back.
func (s *controls) historyPlanText(ctx context.Context, l i18n.Lang, e assistantwire.KBHistoryAssets, src history.KBHistorySource) string {
	data := e.DataDir()
	if sel := e.Selection(); sel.Stopgap() { // what it reads is not known now: nothing is listed or taken back
		return i18n.T(l, "assistant-kb_history.selection_unavailable")
	}
	var notes []string
	p, _, err := e.LoadPlan(src.Name)
	if err != nil {
		return i18n.T(l, "assistant-kb_history.plan_unreadable", i18n.Args{"source": src.Name})
	}
	_, stopped := e.ReadStop()
	status := readStatus(data)[src.Name]
	before := p.ChatCount()
	refreshed := false
	listing, bound := ctx.Value(listingFence{}).(*planListing)
	readOnly := bound && listing.fence == nil
	switch {
	case stopped:
		notes = append(notes, i18n.T(l, "assistant-kb_history.refresh_stopped"))
	case s.busy(data):
		notes = append(notes, i18n.T(l, "assistant-kb_history.refresh_running"))
	case status.Until.After(time.Now()): // a rest or a pause the source asked for
		notes = append(notes, i18n.T(l, "assistant-kb_history.refresh_waiting", i18n.Args{"at": status.Until.In(cmp.Or(s.host.Location(ctx), time.UTC)).Format("2006-01-02 15:04")}))
	case !readOnly:
		err := s.historyRefresh(ctx, data, src.Name, p)
		var stop *halt
		switch {
		case errors.Is(err, errUnavailable):
			return i18n.T(l, "assistant-kb_history.unavailable", i18n.Args{"source": src.Name})
		case errors.As(err, &stop):
			notes = append(notes, i18n.T(l, "assistant-kb_history.refresh_stopped_now", i18n.Args{"reason": historyReasonText(l, stop.why)}))
		case err != nil:
			notes = append(notes, i18n.T(l, "assistant-kb_history.refresh_failed", i18n.Args{"code": errCode(err)}))
		default:
			refreshed = true
		}
	}
	if bound && !readOnly && listing.fence(nil) != nil {
		return i18n.T(l, "assistant-kb_history.step_account", i18n.Args{"source": src.Name})
	}
	var n int
	// A wider selection still withdraws the old approval without refreshing the list.
	if !readOnly || p.ApprovedAt() != nil {
		n, err = s.reviewPlan(ctx, e, p, refreshed)
	}
	if errors.Is(err, history.ErrHistorySelectionUnavailable) {
		return i18n.T(l, "assistant-kb_history.selection_unavailable")
	}
	if err != nil {
		return i18n.T(l, "assistant-kb_history.plan_unreadable", i18n.Args{"source": src.Name})
	}
	revision := e.HistoryRevision()
	sel := e.Selection()
	if sel.Stopgap() {
		return i18n.T(l, "assistant-kb_history.selection_unavailable")
	}
	if n > 0 {
		notes = append(notes, i18n.T(l, "assistant-kb_history.plan_changed", i18n.Args{"count": n}))
	}
	if p.ChatCount() == 0 && p.GeneratedAt().IsZero() {
		return strings.Join(append(notes, i18n.T(l, "assistant-kb_history.no_plan", i18n.Args{"source": src.Name})), "\n")
	}
	if bound {
		listing.revision = &revision
	}
	loc := cmp.Or(s.host.Location(ctx), time.UTC)
	var b strings.Builder
	b.WriteString(i18n.T(l, "assistant-kb_history.plan_header", i18n.Args{"source": src.Name, "chats": p.ChatCount(),
		"generated": p.GeneratedAt().In(loc).Format("2006-01-02 15:04")}))
	b.WriteString("\n")
	if approved := p.ApprovedAt(); approved != nil {
		if added := p.ChatCount() - before; added > 0 {
			_ = appendLog(data, e.Zone(), logLine{At: time.Now(), Source: src.Name, Event: "plan_expanded", New: added})
		}
		b.WriteString(i18n.T(l, "assistant-kb_history.plan_approved", i18n.Args{"at": approved.In(loc).Format("2006-01-02 15:04")}))
	} else {
		b.WriteString(i18n.T(l, "assistant-kb_history.plan_not_approved"))
	}
	b.WriteString("\n")
	if back := sel.BackDays(src.Name); back > 0 {
		b.WriteString(i18n.T(l, "assistant-kb_history.plan_back_days", i18n.Args{"days": back}) + "\n")
	} else {
		b.WriteString(i18n.T(l, "assistant-kb_history.plan_back_rules") + "\n")
	}
	for _, n := range notes {
		b.WriteString(n + "\n")
	}
	g := groupPlan(p, sel)
	for _, group := range []struct {
		list []history.HistoryChat
		key  string
		most int
	}{{g.whole, "group_whole", historyListedWhole}, {g.personal, "group_personal", historyListedPersonal}, {g.none, "group_none", historyListedNone}} {
		total := 0
		for _, c := range group.list {
			total += c.Estimate
		}
		b.WriteString("\n" + i18n.T(l, "assistant-kb_history."+group.key, i18n.Args{"count": len(group.list), "messages": total}) + "\n")
		for i, c := range group.list {
			if i == group.most {
				b.WriteString(i18n.T(l, "assistant-kb_history.more", i18n.Args{"count": len(group.list) - group.most}) + "\n")
				break
			}
			b.WriteString(historyChatLine(l, c, sel.Item(c.Source, c.ID)) + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// historyChatLine is one chat of a listed plan, with its per-item setting when it has one.
func historyChatLine(l i18n.Lang, c history.HistoryChat, it *history.KBHistoryItem) string {
	kind := i18n.T(l, "assistant-kb_history.kind_other")
	switch c.Kind {
	case "dm", "group", "bot", "official", "system", "unlisted":
		kind = i18n.T(l, "assistant-kb_history.kind_"+c.Kind)
	}
	for _, f := range []struct {
		on  bool
		key string
	}{{c.Bot && c.Kind != "bot", "flag_bot"}, {c.Muted, "muted"}, {c.Collapsed, "flag_collapsed"}, {c.Done, "flag_done"}} {
		if f.on {
			kind += i18n.T(l, "assistant-kb_history."+f.key)
		}
	}
	name := c.Name
	if name == "" {
		name = "?"
	}
	if it == nil {
		return i18n.T(l, "assistant-kb_history.chat_line", i18n.Args{"name": name, "kind": kind, "estimate": c.Estimate, "id": c.ID})
	}
	return i18n.T(l, "assistant-kb_history.chat_line_set", i18n.Args{"name": name, "kind": kind, "estimate": c.Estimate, "id": c.ID,
		"setting": historyItemText(l, *it)})
}

// historyItemText says what a per-item setting does.
func historyItemText(l i18n.Lang, it history.KBHistoryItem) string {
	switch {
	case !it.Read:
		return i18n.T(l, "assistant-kb_history.item_none")
	case !it.Store:
		return i18n.T(l, "assistant-kb_history.item_personal")
	case it.Days != nil:
		return i18n.T(l, "assistant-kb_history.item_whole_days", i18n.Args{"days": *it.Days})
	}
	return i18n.T(l, "assistant-kb_history.item_whole")
}

var errUnavailable = errors.New("the connector does not offer its history now")

func (s *controls) listChats(ctx context.Context, data, source string) ([]history.HistoryChat, error) {
	a, err := s.host.HistoryAssets(ctx)
	if err != nil {
		return nil, err
	}
	if a.ReadOnly() {
		return nil, history.ErrReadOnly
	}
	list, err := s.host.Archives(ctx)
	if err != nil {
		return nil, err
	}
	available := false
	for _, a := range list {
		available = available || a.ID == source && a.History
	}
	if !available {
		return nil, errUnavailable
	}
	s.calls.Lock()
	defer s.calls.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Listing does not require an approved plan, but STOP may have arrived
	// during discovery or while another call held the lock.
	a, err = s.host.HistoryAssets(ctx)
	if err != nil {
		return nil, err
	}
	if a.ReadOnly() {
		return nil, history.ErrReadOnly
	}
	if stop, stopped := a.ReadStop(); stopped {
		return nil, &halt{stopReason(stop)}
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	start := time.Now()
	chats, err := s.host.HistoryChats(cctx, source)
	_ = appendLog(data, a.Zone(), logLine{At: start, Source: source, Method: "history_chats", MS: time.Since(start).Milliseconds(), Result: errCode(err), N: len(chats)})
	if err != nil {
		code := errCode(err)
		if ctx.Err() == nil && (strings.Contains(code, "timeout") || strings.Contains(code, "timed_out") || code == "connection_closed" || code == "error") {
			reason := "call_timeout"
			if code == "connection_closed" {
				reason = "call_connection_closed"
			} else if code == "error" {
				reason = "call_no_code"
			}
			why := newReason(reason, "method", "history_chats", "code", code)
			if err := a.WriteStop(history.KBHistoryStop{At: time.Now().UTC(), By: "driver", Source: source, Code: why.Code, Args: why.Args}); err != nil {
				return nil, err
			}
			s.stopped(ctx, source, why)
			return nil, &halt{why}
		}
		return nil, err
	}
	return chats, nil
}

// historyRefresh lays the source's list over p (listChats), and takes the names it lists into the selection's
// per-item settings.
func (s *controls) historyRefresh(ctx context.Context, data, source string, p assistantwire.KBHistoryPlan) error {
	chats, err := s.listChats(ctx, data, source)
	if err != nil {
		return err
	}
	if listing, ok := ctx.Value(listingFence{}).(*planListing); ok && listing.fence(nil) != nil {
		return history.ErrHistoryNotApproved
	}
	if err := p.Regenerate(chats, time.Now()); err != nil {
		return err
	}
	s.host.RefreshNames(ctx, source, chats)
	return nil
}

// historyResolve finds the plan's chat a kb_history_plan change names: by id, else by its exact name. A name two chats
// have, or one no chat has, is a message instead (with the ids to choose from, or names close to it).
func historyResolve(l i18n.Lang, p assistantwire.KBHistoryPlan, name string) (*history.HistoryChat, string) {
	if c := chatOf(p, name); c != nil {
		return c, ""
	}
	var same []history.HistoryChat
	for _, c := range chatViews(p) {
		if c.Name == name {
			same = append(same, c)
		}
	}
	switch len(same) {
	case 1:
		return &same[0], ""
	case 0:
		var close []string
		low := strings.ToLower(strings.TrimSpace(name))
		for _, c := range chatViews(p) {
			if low != "" && c.Name != "" && strings.Contains(strings.ToLower(c.Name), low) && len(close) < historyCloseNames {
				close = append(close, c.Name+" ("+c.ID+")")
			}
		}
		if len(close) == 0 {
			return nil, i18n.T(l, "assistant-kb_history.set_unknown", i18n.Args{"chat": name})
		}
		return nil, i18n.T(l, "assistant-kb_history.set_unknown_close", i18n.Args{"chat": name, "candidates": strings.Join(close, ", ")})
	}
	ids := make([]string, len(same))
	for i, c := range same {
		ids[i] = c.ID
	}
	return nil, i18n.T(l, "assistant-kb_history.set_ambiguous", i18n.Args{"chat": name, "count": len(same), "ids": strings.Join(ids, ", ")})
}

// historySetItems changes the selection's per-item settings of the plan's chats, and the source's back_days: all of
// them or, when one names no chat (or two) or is not valid, none. A change that reads more than the owner approved
// takes the approval back.
func (s *controls) historySetItems(ctx context.Context, l i18n.Lang, e assistantwire.KBHistoryAssets, src history.KBHistorySource, set []historySetArg,
	backRaw json.RawMessage) (string, error) {
	p, ok, err := e.LoadPlan(src.Name)
	if err != nil {
		return "", err
	}
	if !ok {
		return i18n.T(l, "assistant-kb_history.no_plan", i18n.Args{"source": src.Name}), nil
	}
	var changes []history.KBHistoryItem
	for _, a := range set {
		c, msg := historyResolve(l, p, a.Chat)
		if msg != "" {
			return msg, nil
		}
		if !a.Reset && (a.Read == nil || !*a.Read && a.Store) {
			return i18n.T(l, "assistant-kb_history.set_invalid", i18n.Args{"chat": a.Chat}), nil
		}
		changes = append(changes, history.KBHistoryItem{ID: history.KBSourceChatID(c.ID), Reset: a.Reset, Read: a.Read != nil && *a.Read, Store: a.Store, Days: a.Days})
	}
	backSet, back := false, (*int)(nil)
	if len(backRaw) > 0 {
		if err := json.Unmarshal(backRaw, &back); err != nil {
			return i18n.T(l, "assistant-kb_history.back_days_invalid"), nil
		}
		backSet = true
	}
	err = s.host.EditHistory(ctx, src.Name, history.KBHistoryEdit{Items: changes, SetBackDays: backSet, BackDays: back})
	if errors.Is(err, history.ErrSelection) {
		return i18n.T(l, "assistant-kb_history.set_refused", i18n.Args{"detail": err.Error()}), nil
	}
	if err != nil { // the stored document does not read (or write) now: nothing changed
		s.host.Logf("kb history: the selection was not changed: %v", err)
		return i18n.T(l, "assistant-kb_history.selection_unavailable"), nil
	}
	out := []string{}
	if len(changes) > 0 {
		out = append(out, i18n.T(l, "assistant-kb_history.set_done", i18n.Args{"count": len(changes)}))
	}
	if backSet {
		if back != nil {
			out = append(out, i18n.T(l, "assistant-kb_history.plan_back_days", i18n.Args{"days": *back}))
		} else {
			out = append(out, i18n.T(l, "assistant-kb_history.plan_back_rules"))
		}
	}
	// The engine reads the stored document: what it reads now decides whether the approval still holds.
	if n, err := s.reviewPlan(ctx, e, p, false); errors.Is(err, history.ErrHistorySelectionUnavailable) {
		return i18n.T(l, "assistant-kb_history.selection_unavailable"), nil
	} else if err != nil {
		return "", err
	} else if n > 0 {
		out = append(out, i18n.T(l, "assistant-kb_history.set_revoked"))
	}
	return strings.Join(out, "\n"), nil
}

// Stop writes STOP: the import stops before its next call (the one in flight finishes).
func (s *controls) historyStop(ctx context.Context, l i18n.Lang, e assistantwire.KBHistoryAssets, words string) (string, error) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	if st, stopped := e.ReadStop(); stopped {
		return i18n.T(l, "assistant-kb_history.stop_already", i18n.Args{"reason": historyReasonText(l, stopReason(st))}), nil
	}
	// The owner's words stay in STOP and the status, where the owner reads them; the log gets only that it was asked
	// (they may name a chat or a person).
	why := newReason("asked")
	if text := textfmt.Clip(strings.TrimSpace(words), 200); text != "" {
		why.Text = text
	}
	now := time.Now().UTC()
	data := e.DataDir()
	if err := e.WriteStop(history.KBHistoryStop{At: now, Code: why.Code, Text: why.Text, By: "tool"}); err != nil {
		s.closed.Store(true)
		return "", err
	}
	_ = appendLog(data, s.host.Location(ctx), logLine{At: now, Event: "stop", historyReason: why})
	return i18n.T(l, "assistant-kb_history.stop_done"), nil
}

// A resume can release a user stop. Delegating an already approved plan
// never calls this path. Only the step adapter can requeue checkpoints.
func (s *controls) historyResume(ctx context.Context, slot knowledgeuihost.Installation, l i18n.Lang, e assistantwire.KBHistoryAssets, src history.KBHistorySource, a resumeInput) (string, error) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	p, found, err := e.LoadPlan(src.Name)
	if err != nil {
		return "", err
	}
	if !found || p.ChatCount() == 0 {
		return i18n.T(l, "assistant-kb_history.resume_no_plan", i18n.Args{"source": src.Name}), nil
	}
	now := time.Now().UTC()
	_, stopped := e.ReadStop()
	// A wake during a live import changes pacing or releases deferrals.
	// Rewriting the same consent here would invalidate the in-flight page.
	if p.ApprovedAt() == nil || !s.busy(e.DataDir()) || stopped {
		if _, err = p.Approve(now); errors.Is(err, history.ErrHistorySelectionUnavailable) {
			return i18n.T(l, "assistant-kb_history.selection_unavailable"), nil
		} else if err != nil {
			return "", err
		}
	}
	if err := resumeStatus(e.DataDir(), a); err != nil {
		return "", err
	}
	if stopped {
		if err := e.RemoveStop(); err != nil {
			return "", err
		}
	}
	s.clearBlocks(e.DataDir(), src.Name)
	s.closed.Store(false)
	_ = appendLog(e.DataDir(), e.Zone(), logLine{At: now, Source: src.Name, Event: "resume"})
	key := "assistant-kb_history.resume_done"
	if a.Slow != nil && *a.Slow {
		key = "assistant-kb_history.resume_done_slow"
	}
	text := i18n.T(l, key, i18n.Args{"source": src.Name})
	if a.Requeue {
		lock, err := lockHistory(e.DataDir(), s.instance, now)
		switch {
		case errors.Is(err, errHistoryLocked) || errors.Is(err, errHistoryLeased):
			text += "\n" + i18n.T(l, "assistant-kb_history.resume_requeue_pending")
		case err != nil:
			return "", err
		default:
			r := &session{ctx: ctx, assets: e, ctl: s, slot: slot, lock: lock, releaseOnly: src.Name, now: time.Now, closed: func() { s.closed.Store(true) }}
			s.statusMu.Unlock()
			err = r.run()
			s.statusMu.Lock()
			if err != nil {
				return "", err
			}
			if r.released > 0 {
				text += "\n" + i18n.T(l, "assistant-kb_history.resume_requeued", i18n.Args{"count": r.released})
			}
		}
	}
	if src.SearchIndexNeeded() && !e.Indexed() {
		text += "\n" + i18n.T(l, "assistant-kb_history.needs_index")
	}
	return text, nil
}

func writeHistoryPace(b *strings.Builder, l i18n.Lang, at func(time.Time) string, label string, pace *historyPaceState, slow *statusEvent) {
	if pace == nil && slow == nil {
		return
	}
	interval := i18n.T(l, "assistant-kb_history.status_interval_unknown")
	if pace != nil && pace.Mult > 0 {
		interval = i18n.T(l, "assistant-kb_history.status_interval", i18n.Args{"mult": strconv.FormatFloat(pace.Mult, 'g', 5, 64)})
	}
	last := i18n.T(l, "assistant-kb_history.status_no_slow")
	if slow != nil {
		// A slow reason can include the multiplier at the time. Only show the current one.
		last = i18n.T(l, "assistant-kb_history.status_slow_request", i18n.Args{
			"method": slow.Args["method"], "ms": slow.Args["ms"], "at": at(slow.At)})
	}
	b.WriteString(label + " " + interval + " " + last + "\n")
}

func (s *controls) handoffStatus(ctx context.Context, slot knowledgeuihost.Installation, a assistantwire.KBHistoryAssets, src history.KBHistorySource, archives []history.ArchiveSource) string {
	if archive := historyArchive(archives, src.Name); archive != nil {
		owner, _, err := slot.BindMessaging(ctx, src.Name)
		if err != nil {
			s.host.Logf("history status for %q: %v", src.Name, err)
			return ""
		}
		return actionText(s.host.Lang(ctx), checkHandoff(ctx, a, src.Name, owner, src.Media.Allows() && archive.Media))
	}
	return ""
}

// historyStatusText is each configured source's state, progress, pace and last events.
func (s *controls) historyStatusText(ctx context.Context, slot knowledgeuihost.Installation, e assistantwire.KBHistoryAssets, only string, chats bool) string {
	l, cfg := s.host.Lang(ctx), s.host.HistorySettings(ctx)
	data := e.DataDir()
	sel := e.Selection()
	switch {
	case cfg == nil:
		return i18n.T(l, "assistant-kb_history.off")
	case len(cfg.Sources) == 0 && !cfg.On():
		return i18n.T(l, "assistant-kb_history.off") + "\n" + i18n.T(l, "assistant-kb_history.no_sources")
	}
	// Always show the saved progress. The live probe cannot approve a plan.
	var b strings.Builder
	if len(cfg.Sources) == 0 {
		return i18n.T(l, "assistant-kb_history.no_sources")
	}
	var pending []history.KBHistorySource
	probe := sync.OnceValue(func() error { return checkVersion(ctx, slot) })
	archives := s.archives(ctx)
	loc := s.host.Location(ctx)
	if historyZone(loc) == nil {
		b.WriteString(i18n.T(l, "assistant-kb_history.zone_required") + "\n")
		loc = cmp.Or(loc, time.UTC)
	}
	at := func(t time.Time) string { return t.In(loc).Format("2006-01-02 15:04") }
	if !cfg.On() {
		b.WriteString(i18n.T(l, "assistant-kb_history.off") + "\n")
	}
	if st, stopped := e.ReadStop(); stopped {
		b.WriteString(i18n.T(l, "assistant-kb_history.status_stop_file", i18n.Args{"reason": historyReasonText(l, stopReason(st)), "at": at(st.At)}) + "\n")
	}
	if lease, ok := readLease(data); ok && lease.Instance != s.instance && time.Since(lease.Heartbeat) < leaseStale {
		b.WriteString(i18n.T(l, "assistant-kb_history.status_other_process", i18n.Args{"at": at(lease.Heartbeat)}) + "\n")
	}
	statuses := readStatus(data)
	speed := historySpeed(data, loc, time.Now())
	for _, src := range cfg.Sources {
		if only != "" && src.Name != only {
			continue
		}
		st := statuses[src.Name]
		archive := historyArchive(archives, src.Name)
		why, p := historyBlock(src, e, sel, &st, archive)
		state := st.State
		switch why {
		case "needs_search_index", "no_plan", "not_approved", "plan_unreadable", "selection_unavailable":
			state = why
		case "widened": // reads more than approved: it waits for the owner (the next round takes the approval back)
			state = "not_approved"
		case "done", "error", "unavailable":
			state = why
		case "deferred":
			state = "deferred"
		}
		if state == "running" && (!cfg.On() || slot == nil || probe() != nil) {
			state = "paused"
		}
		if state == "" {
			state = "idle"
		}
		b.WriteString("\n" + i18n.T(l, "assistant-kb_history.status_header", i18n.Args{"source": src.Name,
			"state": i18n.T(l, "assistant-kb_history.state_"+historyStateKey(state))}) + "\n")
		if why == "needs_search_index" {
			b.WriteString(i18n.T(l, "assistant-kb_history.needs_index") + "\n")
		}
		if p != nil {
			if approved := p.ApprovedAt(); approved != nil && why != "widened" {
				b.WriteString(i18n.T(l, "assistant-kb_history.plan_approved", i18n.Args{"at": at(*approved)}) + "\n")
				if cfg.On() && archive != nil && pendingImport(e, p, archive.HistoryAnchors) {
					pending = append(pending, src)
				}
			} else {
				b.WriteString(i18n.T(l, "assistant-kb_history.plan_not_approved") + "\n")
			}
			b.WriteString(historyProgress(l, e, p, sel) + "\n")
			for _, line := range historyChatStatusLines(l, e, p, sel, chats, state == "paused") {
				b.WriteString(line + "\n")
			}
		}
		if sp := speed[src.Name]; sp.calls > 0 {
			b.WriteString(i18n.T(l, "assistant-kb_history.status_speed", i18n.Args{"calls": sp.calls, "messages": sp.messages}) + "\n")
		}
		if !st.Until.IsZero() && (state == "resting" || state == "quiet" || state == "paused" || state == "retry_wait") {
			b.WriteString(i18n.T(l, "assistant-kb_history.status_until", i18n.Args{"at": at(st.Until)}) + "\n")
		}
		switch {
		case st.SlowPending:
			b.WriteString(i18n.T(l, "assistant-kb_history.status_slow_pending") + "\n")
		case st.SlowUntil.After(time.Now()):
			b.WriteString(i18n.T(l, "assistant-kb_history.status_slow_until", i18n.Args{"at": at(st.SlowUntil)}) + "\n")
		}
		writeHistoryPace(&b, l, at, i18n.T(l, "assistant-kb_history.status_remote"), st.Pace, st.RemoteLastSlow)
		writeHistoryPace(&b, l, at, i18n.T(l, "assistant-kb_history.status_local"), st.LocalPace, st.LocalLastSlow)
		// Older snapshots have no track attribution. Never infer it from the current fill mode.
		var legacySlow *statusEvent
		if st.RemoteLastSlow == nil && st.LocalLastSlow == nil {
			legacySlow = st.LastSlow
		}
		for _, ev := range []struct {
			key string
			e   *statusEvent
		}{{"status_last_slow", legacySlow}, {"status_last_pause", st.LastPause}, {"status_last_stop", st.LastStop}} {
			if ev.e != nil {
				b.WriteString(i18n.T(l, "assistant-kb_history."+ev.key, i18n.Args{"reason": historyReasonText(l, ev.e.historyReason), "at": at(ev.e.At)}) + "\n")
			}
		}
		if c := st.LastCall; c != nil {
			key := "assistant-kb_history.status_last_call"
			if c.Chat != "" {
				key = "assistant-kb_history.status_last_call_chat"
			}
			b.WriteString(i18n.T(l, key, i18n.Args{"method": c.Method, "result": c.Result, "ms": c.MS, "at": at(c.At), "chat": c.Chat}) + "\n")
		}
	}
	if len(pending) > 0 && slot != nil {
		if err := probe(); err != nil {
			if text := actionText(l, err); text != "" {
				b.WriteString(text + "\n")
			} else {
				s.host.Logf("history status: %v", err)
			}
		} else {
			for _, src := range pending {
				if text := s.handoffStatus(ctx, slot, e, src, archives); text != "" {
					b.WriteString(text + "\n")
				}
			}
		}
	}
	return strings.TrimSpace(b.String())
}

func historyStateKey(state string) string {
	switch state {
	case "running", "retry_wait", "resting", "quiet", "paused", "stopped", "done", "idle", "unavailable", "needs_search_index", "no_plan",
		"not_approved", "plan_unreadable", "selection_unavailable", "deferred", "error", "unreadable", "pending":
		return state
	}
	return "idle"
}

// historyProgress counts the chats the selection reads by state, with what was read and written, and names a few in
// error.
func historyProgress(l i18n.Lang, e assistantwire.KBHistoryAssets, p assistantwire.KBHistoryPlan, sel assistantwire.KBHistoryRules) string {
	var done, todo, paused, deferred, retrying, failed, unreadable, read, written, deferredPages int
	var errs []string
	for _, r := range planReading(p, sel) {
		c := r.chat
		hs, ok, err := chatCheckpoint(e, p.Source(), c)
		if ok {
			read += hs.Read
			written += hs.Written
			deferredPages += hs.Deferred
		}
		switch {
		case err != nil:
			failed++
			if len(errs) < 5 {
				errs = append(errs, cmp.Or(c.Name, c.ID))
			}
		case !ok || hs.Finished() && !covers(hs.Plan, r.need):
			todo++
		case hs.State == history.HistoryDone:
			done++
		case hs.State == history.HistoryError:
			failed++
			if len(errs) < 5 {
				errs = append(errs, cmp.Or(c.Name, c.ID)+" ("+hs.LastError+")")
			}
		case hs.State == history.HistoryUnreadable:
			unreadable++
		case hs.State == history.HistoryDeferred && covers(hs.Plan, r.need):
			deferred++
		case hs.State == history.HistoryRunning && hs.Retries > 0 && covers(hs.Plan, r.need):
			retrying++
		case hs.State == history.HistoryPaused:
			paused++
		default:
			todo++
		}
	}
	out := i18n.T(l, "assistant-kb_history.status_progress", i18n.Args{"done": done, "todo": todo, "paused": paused, "deferred": deferred,
		"retrying": retrying, "errors": failed, "unreadable": unreadable, "read": read, "written": written, "deferred_pages": deferredPages})
	if len(errs) > 0 {
		out += "\n" + i18n.T(l, "assistant-kb_history.status_errors", i18n.Args{"chats": strings.Join(errs, ", ")})
	}
	return out
}

// historyStatusChatsMost is how many deferred conversations the status answer names unless chats:true asks for
// every conversation. The counts of all of them are always in status.json and in the summary.
const historyStatusChatsMost = 20

// historyChatStatusLines is the per-conversation reconciliation view. By default it names the deferred chats; all
// true lists every chat of the plan with its read, written and deferred counts.
func historyChatStatusLines(l i18n.Lang, e assistantwire.KBHistoryAssets, p assistantwire.KBHistoryPlan, sel assistantwire.KBHistoryRules, all, paused bool) []string {
	var lines []string
	deferredTotal, listed := 0, 0
	for _, r := range planReading(p, sel) {
		c := r.chat
		hs, ok, err := chatCheckpoint(e, p.Source(), c)
		if err != nil {
			hs.State = history.HistoryError
		} else if !ok || hs.Finished() && !covers(hs.Plan, r.need) {
			hs.State = "pending"
		}
		isDeferred := hs.State == history.HistoryDeferred && covers(hs.Plan, r.need)
		if !all && !isDeferred {
			continue
		}
		if !all {
			deferredTotal++
			if listed >= historyStatusChatsMost {
				continue
			}
		}
		state := hs.State
		if paused && state == "running" {
			state = "paused"
		}
		if state == "" {
			state = "pending"
		}
		reason := hs.DeferredReason
		if reason == "" && hs.State == history.HistoryError {
			reason = hs.LastError
		}
		args := i18n.Args{"name": cmp.Or(c.Name, c.ID), "id": c.ID, "state": i18n.T(l, "assistant-kb_history.state_"+historyStateKey(state)),
			"read": hs.Read, "written": hs.Written, "deferred": hs.Deferred, "reason": reason}
		key := "assistant-kb_history.status_chat_counts"
		if reason != "" {
			key = "assistant-kb_history.status_chat_counts_reason"
		}
		lines = append(lines, i18n.T(l, key, args))
		listed++
	}
	if !all && deferredTotal > listed {
		lines = append(lines, i18n.T(l, "assistant-kb_history.status_chats_more",
			i18n.Args{"count": deferredTotal - listed}))
	}
	return lines
}

type historyRate struct{ calls, messages int }

// historySpeed is each source's calls and messages read over the last hour, from the logs.
func historySpeed(data string, loc *time.Location, now time.Time) map[string]historyRate {
	out := map[string]historyRate{}
	since := now.Add(-time.Hour)
	for _, day := range []time.Time{since, now} {
		f, err := os.Open(filepath.Join(historyDir(data), "log-"+day.UTC().In(loc).Format("2006-01-02")+".jsonl"))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			var line logLine
			if json.Unmarshal(sc.Bytes(), &line) != nil || line.Method == "" || line.At.Before(since) {
				continue
			}
			r := out[line.Source]
			r.calls++
			if line.Method == "history" {
				r.messages += line.N
			}
			out[line.Source] = r
		}
		f.Close()
		if since.In(loc).Format("2006-01-02") == now.In(loc).Format("2006-01-02") {
			break
		}
	}
	return out
}

// Chats are the source's chats for the selection page. The import's calls are paced: the list is not asked for
// between them, nor while it is stopped; then they are the chats its plan listed.
func (t *controls) Chats(ctx context.Context, data, source string) ([]history.HistoryChat, time.Time, bool, error) {
	var chats []history.HistoryChat
	var listedAt time.Time
	cached := false
	a, err := t.host.HistoryAssets(ctx)
	if err != nil {
		return nil, time.Time{}, false, err
	}
	if _, stopped := a.ReadStop(); stopped || a.ReadOnly() || t.busy(data) {
		if p, ok, err := a.LoadPlan(source); err != nil {
			return nil, time.Time{}, false, err
		} else if ok {
			for c := range p.Chats() {
				chats = append(chats, c)
			}
			listedAt = p.GeneratedAt()
		}
		cached = true
	} else {
		list, err := t.listChats(ctx, data, source)
		if err != nil {
			return nil, time.Time{}, false, err
		}
		t.host.RefreshNames(ctx, source, list)
		chats = listedChats(list)
		listedAt = time.Now()
	}
	return chats, listedAt, cached, nil
}
