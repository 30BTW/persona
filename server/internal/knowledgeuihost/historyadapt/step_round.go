package historyadapt

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/sdk/go/textfmt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
)

// The switch owns the lifetime of a round. Exchange performs one instruction,
// with no scheduling loop or alternative execution path.
type stepRound struct {
	slot     extmgr.Installation
	host     knowledgeuihost.Host
	assets   assistantwire.KBHistoryAssets
	id       string
	revision uint64
	sources  []*boundSource
	chats    map[string]*boundChat
	pending  *issuedPage
	closed   bool
	pressure pressureTracker
}
type boundSource struct {
	view     stepSource
	config   history.KBHistorySource
	owner    string
	media    bool
	fence    func(func() error) error
	chats    []*boundChat
	cutoff   time.Time
	personal map[string]*boundChat
	progress searchProgress
	zone     *time.Location
	fill     string
	until    time.Time
}

func openSteps(ctx context.Context, h knowledgeuihost.Host, slot extmgr.Installation, previous *stepRound) (*stepRound, error) {
	pending, revision := previous.retire()
	a, err := h.HistoryAssets(ctx)
	if err != nil {
		return nil, stepNotice(ctx, h, err)
	}
	r := &stepRound{slot: slot, host: h, assets: a, id: rand.Text(), revision: a.HistoryRevision(), chats: map[string]*boundChat{}}
	if err := r.offerSources(ctx, slot.BindMessaging); err != nil {
		return nil, err
	}
	r.restorePending(pending, revision)
	return r, nil
}

func (r *stepRound) offerSources(ctx context.Context, bind func(context.Context, string) (string, func(func() error) error, error)) error {
	h, a := r.host, r.assets
	cfg := h.History(ctx)
	if _, stop := a.ReadStop(); stop || !cfg.On() || a.ReadOnly() {
		return history.ErrHistoryNotApproved
	}
	list, err := h.Archives(ctx)
	if err != nil {
		return stepNotice(ctx, h, err)
	}
	for _, archive := range list {
		s, ok := cfg.Source(archive.ID)
		if !archive.History || !ok {
			continue
		}
		p, found, err := a.LoadPlan(s.Name)
		if err != nil {
			h.Logf("history source %q skipped: cannot read plan: %v", s.Name, err)
			continue
		}
		if !found || p.ApprovedAt() == nil {
			continue
		}
		owner, fence, err := bind(ctx, s.Name)
		if err == nil {
			err = r.offer(ctx, archive, s, p, owner, fence)
		}
		if errors.Is(err, history.ErrHistorySelectionUnavailable) {
			return stepNotice(ctx, h, err)
		}
		if err != nil {
			h.Logf("history source %q skipped: %v", s.Name, err)
		}
	}
	if len(r.sources) == 0 {
		return stepNotice(ctx, h, history.ErrHistoryNotApproved)
	}
	return nil
}

// Retire the previous round before attempting to authorize its replacement.
// A failed handoff therefore leaves no pending page with the old writer.
func (r *stepRound) retire() (*issuedPage, uint64) {
	if r == nil {
		return nil, 0
	}
	p := r.pending
	r.closed, r.pending = true, nil
	return p, r.revision
}

// Only a program restart can transfer the host's in-memory page. A new host
// has no pending read and waits for an instruction at the saved checkpoint.
func (r *stepRound) restorePending(p *issuedPage, revision uint64) {
	if p == nil || revision != r.revision {
		return
	}
	v := &p.view
	if p.search != nil {
		if !p.search.rebind(r.sources, v) {
			return
		}
	} else {
		var current *boundChat
		for _, c := range r.chats {
			if c.read == p.chat.read && c.source.owner == p.chat.source.owner {
				current = c
				break
			}
		}
		if current == nil || !reflect.DeepEqual(current.previous, p.chat.previous) || slices.Contains(current.source.view.Settings.DeferChats, current.view.Ref) {
			return
		}
		if v.Position != nil && !allowsPosition(current.view, v.Direction, *v.Position) {
			return
		}
		p.chat, v.Chat = current, current.view.Ref
	}
	v.Ref = rand.Text()
	if v.Next != "" {
		v.Next = rand.Text()
	}
	for i := range v.Messages {
		v.Messages[i].Ref = rand.Text()
	}
	r.pending = p
}

func stepNotice(ctx context.Context, h knowledgeuihost.Host, err error) error {
	key := "assistant-kb_history.step_access"
	if errors.Is(err, errVersion) {
		key = "assistant-kb_history.step_update"
	}
	l := h.Lang(ctx)
	h.Notify(ctx, i18n.T(l, "assistant-kb_history.stopped_title"), i18n.T(l, key))
	return err
}

func (r *stepRound) offer(ctx context.Context, archive history.ArchiveSource, cfg history.KBHistorySource, p assistantwire.KBHistoryPlan, owner string, fence func(func() error) error) error {
	if cfg.SearchIndexNeeded() && !r.assets.Indexed() {
		return history.ErrHistoryNotApproved
	}
	switch cfg.Profile {
	case "", "careful", "standard", "local":
	default:
		return errStep
	}
	limit := history.HistoryMost
	for _, v := range []int{cfg.PageLimit, archive.HistoryPageLimit} {
		if v > 0 {
			limit = min(limit, v)
		}
	}
	zone := r.host.Location(ctx)
	if zone == nil || zone.String() == "" || zone.String() == "Local" {
		r.host.Logf("history source %q has no named time zone", cfg.Name)
		return nil
	}
	location, err := time.LoadLocation(zone.String())
	if err != nil {
		r.host.Logf("history source %q has an unknown time zone", cfg.Name)
		return nil
	}
	s := &boundSource{zone: location, fill: archive.HistoryFill, personal: make(map[string]*boundChat), config: cfg, owner: owner, media: archive.Media && cfg.Media.Allows(), fence: fence,
		view: stepSource{Zone: location.String(), Ref: rand.Text(), ApprovedAt: p.ApprovedAt().UTC(), Limit: limit, Anchors: archive.HistoryAnchors, Local: archive.HistoryLocalAnchors, Settings: cfg}}
	rules := r.assets.Selection()
	if rules.Stopgap() {
		return history.ErrHistorySelectionUnavailable
	}
	if err := r.current(ctx, s); err != nil {
		return err
	}
	if err := s.loadPause(r.assets.DataDir()); err != nil {
		return err
	}
	refs := map[string]string{}
	for chat := range p.Chats() {
		need := rules.Need(cfg.Name, chat)
		if !need.Read {
			continue
		}
		filing := cmp.Or(chat.Source, cfg.Name)
		if filing != archive.ID && !slices.Contains(archive.Sources, filing) {
			return history.ErrHistoryNotApproved
		}
		read := history.KBHistoryRead{Source: cfg.Name, Chat: chat, Need: need}
		if _, err := r.assets.Authorize(ctx, read); err != nil {
			return err
		}
		c := &boundChat{source: s, read: read, id: textfmt.SafeID(filing + "-" + chat.ID), rules: rules.Anchors(cfg.Name, filing),
			view: stepChat{Ref: rand.Text(), Kind: chat.Kind, Estimate: chat.Estimate, Plan: need, Cutoff: r.assets.CutoffFor(need.Days).UTC()}}
		if err := r.load(c, ""); err != nil {
			return err
		}

		refs[chat.ID] = c.view.Ref
		s.chats = append(s.chats, c)
		if need.Personal && !c.previous.Finished() {
			s.personal[chat.ID] = c
		}
	}
	s.view.Settings.Name = ""
	s.view.Settings.RunLast = chatRefs(cfg.RunLast, refs)
	s.view.Settings.DeferChats = chatRefs(cfg.DeferChats, refs)
	for id, c := range s.personal {
		if slices.Contains(s.view.Settings.DeferChats, c.view.Ref) {
			delete(s.personal, id)
			continue
		}
		if s.cutoff.IsZero() || c.view.Cutoff.Before(s.cutoff) {
			s.cutoff = c.view.Cutoff
		}
	}
	if s.view.Anchors && len(s.personal) > 0 {
		if err := s.loadSearch(r.assets.DataDir()); err != nil {
			return err
		}
	}
	// Publish chat references only after the entire source has been checked.
	for _, c := range s.chats {
		r.chats[c.view.Ref] = c
	}
	r.sources = append(r.sources, s)
	return nil
}

func chatRefs(raw []string, refs map[string]string) []string {
	var out []string
	for _, name := range raw {
		name = strings.TrimSpace(name)
		for id, ref := range refs {
			_, tail, ok := strings.Cut(id, "-")
			if name != "" && (name == id || ok && name == tail) && !slices.Contains(out, ref) {
				out = append(out, ref)
			}
		}
	}
	return out
}

func (r *stepRound) load(c *boundChat, before string) error {
	st, exists, err := r.assets.HistoryState(c.id)
	if err != nil {
		return err
	}
	if exists {
		if st.Source != cmp.Or(c.read.Chat.Source, c.read.Source) || st.SourceID != "" && string(st.SourceID) != c.read.Chat.ID || st.Connector != "" && st.Connector != c.read.Source ||
			(st.Connector == "" || st.SourceID == "") && !r.assets.HasArchive(c.id) || st.Read < 0 || st.Written < 0 || st.Plan != nil && (c.view.Plan.Wider(*st.Plan) || st.Plan.IgnoreBotSenders != c.view.Plan.IgnoreBotSenders && (st.Positions != nil || st.Filter != nil)) {
			return history.ErrHistoryNotApproved
		}
	}
	switch st.State {
	case "", history.HistoryRunning, history.HistoryPaused, history.HistoryDeferred, history.HistoryDone, history.HistoryError, history.HistoryUnreadable:
	default:
		return history.ErrHistoryNotApproved
	}
	c.previous = st
	v := &c.view
	v.Before = ""
	if st.Cursor != "" {
		if before == "" {
			before = rand.Text()
		}
		v.Before = before
	}
	v.State, v.Positions, v.Read = st.State, c.projectPositions(st.Positions), st.Read
	v.Interrupted = st.State == history.HistoryPaused && (st.LastError == "stopped" || st.LastError == "source_stop")
	v.RetryAt, v.Retries, v.Stalls, v.ZeroYield, v.RetryLast = st.RetryAt.UTC(), st.Retries, st.Stalls, st.ZeroYieldRetries, st.RetryLast
	v.Requeue = st.State == history.HistoryRunning && st.DeferredReason == "requeued"
	v.ModeChanged = st.State == history.HistoryDeferred && st.DeferredFill != "" && c.source.fill != "" && c.source.fill != st.DeferredFill
	if v.ModeChanged {
		v.State = history.HistoryRunning
		v.RetryAt, v.Retries, v.Stalls, v.ZeroYield, v.RetryLast = time.Time{}, 0, 0, 0, 0
	}
	v.Ring, v.Older, v.OlderMention = nil, 0, 0
	if f := st.Filter; f != nil {
		v.Older, v.OlderMention = min(v.Plan.Context, f.Older), min(v.Plan.MentionContext, f.OlderMention)
		for _, m := range f.Ring {
			v.Ring = append(v.Ring, c.message(m))
		}
	}
	return nil
}

// A non-nil callback takes only the local process and feed locks.
func (s *boundSource) checkGeneration() error { return s.fence(func() error { return nil }) }

func (r *stepRound) current(ctx context.Context, s *boundSource) error {
	cfg := r.host.History(ctx)
	live, ok := cfg.Source(s.config.Name)
	if !cfg.On() || !ok || !reflect.DeepEqual(live, s.config) || r.assets.HistoryRevision() != r.revision {
		return history.ErrHistoryNotApproved
	}
	if _, stop := r.assets.ReadStop(); stop {
		return history.ErrHistoryNotApproved
	}
	if ok, err := r.assets.Handoff(ctx, s.config.Name, s.owner, s.media, nil); err != nil || !ok {
		return history.ErrHistoryNotApproved
	}
	if r.assets.HistoryRevision() != r.revision {
		return history.ErrHistoryNotApproved
	}
	return nil
}

// Resolve identity only just before the source call. The other remote
// lookup belongs to publishPage, after downloads and the last grant read.
func (r *stepRound) beforeRead(s *boundSource) error {
	if err := s.fence(nil); err != nil {
		return err
	}
	if r.assets.HistoryRevision() != r.revision {
		return history.ErrHistoryNotApproved
	}
	return nil
}

func (r *stepRound) authorized(ctx context.Context, c *boundChat) error {
	if _, err := r.assets.Authorize(ctx, c.read); err != nil {
		return err
	}
	prev, _, err := r.assets.HistoryState(c.id)
	if err != nil || !reflect.DeepEqual(prev, c.previous) {
		return history.ErrHistoryNotApproved
	}
	return r.current(ctx, c.source)
}

func (r *stepRound) request(ctx context.Context, now time.Time) (stepRequest, error) {
	req := stepRequest{Version: stepVersion, Round: r.id, Now: now.UTC()}
	if r.closed {
		return req, errStep
	}
	waiting, util, saturated, _, _, _ := (source{Host: r.host, pressure: &r.pressure}).HostPressureReadings(ctx)
	if waiting > 0 || util >= 85 || util >= 75 && saturated > 0 {
		return req, nil
	}
	for _, s := range r.sources {
		if err := r.current(ctx, s); err != nil {
			return req, err
		}
		if err := s.checkGeneration(); err != nil {
			return req, err
		}
		// Refresh expired pauses without shifting the remaining sources.
		// The program sees new references in each round.
		s.paused(now)
		v := s.view
		for _, c := range s.chats {
			v.Chats = append(v.Chats, c.view)
		}
		req.Sources = append(req.Sources, v)
	}
	if r.pending != nil {
		req.Page = &r.pending.view
	}
	return req, nil
}

// A round-wide wait cannot delay a source with an earlier deadline.
// Manual stops and expired pauses have no future wake.
func (r *stepRound) endRound(now, wake time.Time) time.Time {
	r.closed = true
	for _, s := range r.sources {
		if s.view.State == history.HistoryPaused && s.until.After(now) && (wake.IsZero() || s.until.Before(wake)) {
			wake = s.until
		}
	}
	return wake
}

func (r *stepRound) exchange(ctx context.Context, now time.Time) (wake time.Time, err error) {
	defer func() {
		if err != nil {
			r.closed = true
			stepNotice(ctx, r.host, err)
		}
	}()
	req, err := r.request(ctx, now)
	if err != nil {
		return wake, err
	}
	if len(req.Sources) == 0 {
		r.closed = true
		return wake, nil
	}
	if !slices.ContainsFunc(req.Sources, func(s stepSource) bool { return s.State != history.HistoryPaused }) {
		return r.endRound(now, wake), nil
	}
	data, err := json.Marshal(req)
	if err != nil {
		return wake, err
	}
	var response json.RawMessage
	if _, err = r.slot.CallJSON(ctx, http.MethodPost, "/step", data, "", &response); err != nil {
		if status, _ := extmgr.AnswerStatus(err); status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
			return wake, errVersion
		}
		return wake, err
	}
	return r.accept(ctx, response, now)
}

func (r *stepRound) accept(ctx context.Context, raw json.RawMessage, now time.Time) (time.Time, error) {
	var wake time.Time
	if r.closed || ctx.Err() != nil {
		return wake, errStep
	}
	op, err := decodeStep(raw, r.id)
	if err != nil {
		return wake, err
	}
	switch op.Op {
	case "done":
		if r.pending != nil {
			return wake, errStep
		}
		return r.endRound(now, wake), nil
	case "anchors":
		if r.pending != nil || op.Source == "" {
			return wake, errStep
		}
		for _, s := range r.sources {
			if s.view.Ref == op.Source && !s.paused(now) {
				r.pending, err = r.anchors(ctx, s, op, now)
				return wake, err
			}
		}
		return wake, errStep
	case "read", "finish":
		c := r.chats[op.Chat]
		if c == nil || r.pending != nil || c.previous.Finished() || c.source.paused(now) ||
			c.view.State == history.HistoryDeferred || c.view.RetryAt.After(now) || slices.Contains(c.source.view.Settings.DeferChats, c.view.Ref) {
			return wake, errStep
		}
		if err := r.authorized(ctx, c); err != nil {
			return wake, err
		}
		if op.Op == "finish" {
			ps := c.view.Positions.saved()
			if !c.source.view.Anchors || !c.view.Plan.Personal || c.view.Plan.Whole || len(c.view.Ring) > 0 ||
				!c.complete() || !allCovered(c.view, ps) {
				return wake, errStep
			}
			page := c.checkpoint()
			page.Next.Positions = copyPositions(ps)
			if !page.Next.Positions.WindowsDone && r.assets.HasArchive(c.id) {
				page.Messages = positionGaps(c.view, page.Next.Positions)
			}
			page.Next.Positions.WindowsDone = true
			page.Next.State = history.HistoryDone
			clearStepRetry(&page.Next)
			return wake, r.publish(ctx, c, page, c.view.Before, now)
		}
		r.pending, err = r.read(ctx, c, op)
		return wake, err
	case "wait":
		if !op.UntilWait.IsZero() && !op.UntilWait.After(now) {
			return wake, errStep
		}
		if r.pending == nil {
			if op.Page != "" || op.UntilWait.IsZero() {
				return wake, errStep
			}
			return r.endRound(now, op.UntilWait), nil
		}
	}
	p := r.pending
	if p == nil || p.view.Ref != op.Page {
		return wake, errStep
	}
	if op.Op == "wait" {
		return op.UntilWait, r.wait(ctx, p, op.UntilWait, now)
	}
	if p.search != nil {
		return wake, r.commitSearch(ctx, p, op, now)
	}
	c := p.chat
	if err := r.authorized(ctx, c); err != nil {
		return wake, err
	}
	page, err := p.prove(op)
	if err != nil {
		return wake, err
	}
	before := c.view.Before
	if p.view.Position == nil {
		before = p.view.Next
	}
	return wake, r.publish(ctx, c, page, before, now)
}

func (r *stepRound) publish(ctx context.Context, c *boundChat, page assistantwire.KBHistoryCommit, before string, now time.Time) error {
	page.Revision, page.Owner, page.Media, page.Fence = r.revision, c.source.owner, c.source.media, c.source.fence
	page.Next.UpdatedAt = now.UTC()
	if page.Media && len(page.Messages) > 0 {
		page.Window.Download = func(ctx context.Context, ref string) (history.Media, error) {
			if r.authorized(ctx, c) != nil || c.source.checkGeneration() != nil {
				return history.Media{}, history.ErrHistoryNotApproved
			}
			m, err := r.host.ArchiveMedia(ctx, c.read.Source, ref)
			if r.authorized(ctx, c) != nil || c.source.checkGeneration() != nil {
				return history.Media{}, history.ErrHistoryNotApproved
			}
			return m, err
		}
	}
	if err := r.assets.CommitPage(ctx, page); err != nil {
		return err
	}
	r.pending = nil
	return r.load(c, before)
}
