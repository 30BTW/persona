package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

var errAnswer = errors.New("invalid history reply")

type rowKey struct {
	Key               string
	Mention, Excluded bool
}
type grant struct {
	Source, Chat string
}
type item struct {
	Chat           history.HistoryChat
	Need           history.ReadPlan
	Mine, Mentions int
	Order          string
}

type listing struct {
	r         *remote
	id        string
	Approved  *time.Time
	Generated time.Time
	Unlisted  history.ReadPlan
	Items     []item
	changed   int
}

type environment struct {
	Enabled, Indexed, Connected, Stopped, ReadOnly, Release bool
	Zone                                                    string
	Sources                                                 []struct {
		Ref      string
		Settings history.KBHistorySource
	}
}

type remote struct {
	x   *exchange
	env environment

	zone         *time.Location
	config       history.KBHistory
	plans        map[string]*listing
	byID         map[string]grant
	items        map[string]item
	progress     map[string]checkpoint
	mirror       map[string]historyChatStatus
	mirrorOf     string
	activeChat   string
	activeIndex  *remoteIndex
	keys         map[string]rowKey
	search, page string
	hitRefs      []string
}

type checkpoint struct {
	More, Reuse      bool
	saved            []history.PositionAnchor
	Base             string
	Exists, Archived bool
	State            history.HistoryState
	Keys             map[string]rowKey
}

func runEngine(x *exchange) error {
	r := &remote{x: x, plans: map[string]*listing{}, byID: map[string]grant{}, items: map[string]item{}, progress: map[string]checkpoint{}, keys: map[string]rowKey{}}
	if err := r.refresh("env"); err != nil {
		return err
	}
	var err error
	r.zone, err = time.LoadLocation(r.env.Zone)
	if err != nil {
		return err
	}
	d := r.driver()
	if r.env.Release {
		src := r.config.Sources[0]
		plan, ok, err := r.LoadPlan(src.Name)
		if err != nil || !ok {
			return errAnswer
		}
		observed, err := r.status(src.Name)
		if err != nil {
			return err
		}
		if _, err = releaseDeferredChats(x.ctx, r, src.Name, plan, r, x.now, normalizeChatList(src.DeferChats)); err != nil {
			return err
		}
		return r.updateStatus(src.Name, func(st *sourceStatus) { st.acknowledgeRequeue(observed) })
	}
	return d.runOnce(x.ctx)
}

func (r *remote) refresh(op string) error {
	var env environment
	if err := r.get(op, nil, &env); err != nil {
		return err
	}
	r.env = env
	r.config = history.KBHistory{Enabled: r.env.Enabled}
	for _, s := range r.env.Sources {
		s.Settings.Name = s.Ref
		r.config.Sources = append(r.config.Sources, s.Settings)
	}
	return nil
}
func (r *remote) get(op string, arg, out any) error {
	if arg == nil {
		arg = struct{}{}
	}
	if out == nil {
		out = &struct{}{}
	}
	budget := time.Duration(0)
	switch op {
	case "page", "anchors", "fetch", "commit", "backup", "beginCall", "saveIndex", "mediaDone":
		budget = CallTimeout
	case "wait":
		budget = historyWaitStep
	}
	err := r.x.ask(op, arg, out, budget)
	if errors.Is(err, errPageRescheduled) && op != "fetch" {
		r.page, r.search = "", ""
		r.selectChat("")
		clear(r.plans)
	}
	return err
}
func (r *remote) must(op string, arg, out any) {
	if r.get(op, arg, out) != nil {
		r.x.cancel()
	}
}

func (r *remote) ReadStop() (history.KBHistoryStop, bool) {
	return history.KBHistoryStop{}, r.env.Stopped
}
func (r *remote) WriteStop(st history.KBHistoryStop) error {
	return r.get("stop", notice{st.Source, historyReason{st.Code, st.Args, st.Text}}, nil)
}
func (r *remote) ReadOnly() bool       { return r.env.ReadOnly }
func (r *remote) Indexed() bool        { return r.env.Indexed }
func (r *remote) Zone() *time.Location { return r.zone }
func (r *remote) CutoffFor(days int) time.Time {
	var cut time.Time
	r.must("cutoff", days, &cut)
	return cut
}
func (r *remote) Backup(time.Time) (string, error) { return "", r.get("backup", nil, nil) }
func (r *remote) lease(action, source string) (bool, error) {
	var owned bool
	err := r.get("lease", struct{ Action, Source string }{action, source}, &owned)
	return owned, err
}
func (r *remote) beginCall(method, chat string) (bool, error) {
	var queued bool
	err := r.get("beginCall", struct{ Method, Chat string }{method, chat}, &queued)
	return queued, err
}
func (r *remote) endCall() { r.must("endCall", nil, nil) }

type notice struct {
	Source string
	Reason historyReason
}

func (r *remote) block(id string, why historyReason) bool {
	if plan := r.plans[id]; plan != nil && plan.changed > 0 {
		return false
	}
	var show bool
	r.must("block", notice{id, why}, &show)
	return show
}
func (r *remote) log(l logLine) error { return r.get("log", l, nil) }
func (r *remote) status(source string) (sourceStatus, error) {
	var st sourceStatus
	err := r.get("statusGet", source, &st)
	return st, err
}
func (r *remote) updateStatus(source string, edit func(*sourceStatus)) error {
	// The host already recorded and announced a discovery that revoked this grant.
	if plan := r.plans[source]; plan != nil && plan.changed > 0 {
		return nil
	}
	st, err := r.status(source)
	if err != nil {
		return err
	}
	if source == r.mirrorOf {
		st.Chats = r.mirror
	}
	edit(&st)
	patch := struct {
		Source      string
		State       sourceStatus
		Merge, More bool
	}{Source: source, State: st}
	// A round builds its mirror once in sourceWork. Updates after a commit
	// carry just that chat. Pace-only changes leave the mirror untouched.
	patch.State.Chats = nil
	switch {
	case st.delta != "":
		r.mirror, r.mirrorOf = st.Chats, source
		patch.Merge = true
		patch.State.Chats = map[string]historyChatStatus{st.delta: st.Chats[st.delta]}
	case st.replace:
		r.mirror, r.mirrorOf = st.Chats, source
		patch.State.Chats = map[string]historyChatStatus{}
		for ref, c := range st.Chats {
			if len(patch.State.Chats) == 512 {
				patch.More = true
				if err := r.get("statusPatch", patch, nil); err != nil {
					return err
				}
				patch.More = false
				clear(patch.State.Chats)
			}
			patch.State.Chats[ref] = c
		}
	}
	return r.get("statusPatch", patch, nil)
}

func (r *remote) LoadPlan(source string) (Plan, bool, error) {
	if p := r.plans[source]; p != nil {
		return p, true, nil
	}
	p := &listing{r: r, id: source}
	for part := 0; ; part++ {
		var res struct {
			Found, Last bool
			Approved    *time.Time
			Generated   time.Time
			Unlisted    history.ReadPlan
			Items       []item
		}
		if err := r.get("plan", struct {
			Source string
			Part   int
		}{source, part}, &res); err != nil || !res.Found {
			return nil, false, err
		}
		p.Approved, p.Generated, p.Unlisted = res.Approved, res.Generated, res.Unlisted
		for _, v := range res.Items {
			r.byID[archiveID(v.Chat.Source, v.Chat.ID)] = grant{source, v.Chat.ID}
			r.items[v.Chat.ID] = v
		}
		p.Items = append(p.Items, res.Items...)
		if res.Last {
			break
		}
	}
	r.plans[source] = p
	return p, true, nil
}
func (p *listing) Source() string         { return p.id }
func (p *listing) ApprovedAt() *time.Time { return p.Approved }
func (p *listing) ChatCount() int         { return len(p.Items) }
func (p *listing) Chats() iter.Seq[history.HistoryChat] {
	return func(yield func(history.HistoryChat) bool) {
		for _, it := range p.Items {
			if !yield(it.Chat) {
				return
			}
		}
	}
}
func (p *listing) Check() (history.KBHistoryWidening, error) {
	var w history.KBHistoryWidening
	err := p.r.get("check", grant{p.id, ""}, &w)
	return w, err
}
func (p *listing) RevokeIfWidened() (int, error) {
	w, err := p.Check()
	if err != nil || !w.Changed {
		return 0, err
	}
	var n int
	err = p.r.get("revoke", p.id, &n)
	return n, err
}
func (p *listing) Regenerate(chats []history.HistoryChat, _ time.Time) error {
	ids := make([]string, len(chats))
	for i, c := range chats {
		ids[i] = c.ID
	}
	return p.r.get("addUnlisted", struct {
		Source string
		Chats  []string
	}{p.id, ids}, &p.changed)
}
func (p *listing) Review(_ bool) (int, error) {
	if p.changed == 0 {
		delete(p.r.plans, p.id)
	}
	return p.changed, nil
}
func (r *remote) Selection() Rules { return r }
func (r *remote) Need(source string, chat history.HistoryChat) history.ReadPlan {
	if chat.ID == "" {
		return r.plans[source].Unlisted
	}
	return r.items[chat.ID].Need
}
func (r *remote) order(_, id string) string { return r.items[id].Order }
func (r *remote) selectChat(chat string) {
	if r.activeChat != chat {
		clear(r.keys)
		clear(r.progress)
		if r.activeIndex != nil {
			r.activeIndex.hits = nil
			r.activeIndex = nil
		}
		r.activeChat = chat
	}
}
func (r *remote) note(keys map[string]rowKey)          { maps.Copy(r.keys, keys) }
func (r *remote) keyOf(m history.SourceMessage) string { return r.keys[m.ID].Key }
func (r *remote) Anchors(source, filing string) history.KBHistoryAnchors {
	var rules history.KBHistoryAnchors
	for _, v := range r.plans[source].Items {
		if v.Chat.Source == filing {
			rules.Mine, rules.Mentions = v.Mine, v.Mentions
			break
		}
	}
	rules.Mention = func(m history.SourceMessage) bool { return r.keys[m.ID].Mention }
	rules.Excluded = func(m history.SourceMessage) bool { return r.keys[m.ID].Excluded }
	return rules
}
func (r *remote) Authorize(_ context.Context, w history.KBHistoryRead) (time.Time, error) {
	var when time.Time
	err := r.get("check", grant{w.Source, w.Chat.ID}, &when)
	return when, err
}
func (r *remote) HistoryState(id string) (history.HistoryState, bool, error) {
	var c checkpoint
	r.selectChat(r.byID[id].Chat)
	prev := r.progress[id]
	q := struct {
		grant
		Base string
		Part int
	}{r.byID[id], prev.Base, 0}
	if err := r.get("checkpoint", q, &c); err != nil {
		return history.HistoryState{}, false, err
	}
	r.note(c.Keys)
	current := checkpoint{Base: c.Base, Archived: c.Archived}
	if ps := c.State.Positions; ps != nil {
		if c.Reuse {
			ps.Anchors = slices.Clone(prev.saved)
		}
		for c.More {
			q.Base, q.Part = c.Base, q.Part+1
			var part struct {
				Anchors []history.PositionAnchor
				More    bool
			}
			if err := r.get("checkpoint", q, &part); err != nil {
				return history.HistoryState{}, false, err
			}
			ps.Anchors = append(ps.Anchors, part.Anchors...)
			c.More = part.More
		}
		current.saved = slices.Clone(ps.Anchors)
	}
	r.progress[id] = current
	return c.State, c.Exists, nil
}
func (r *remote) HasArchive(id string) bool { return r.progress[id].Archived }

func (r *remote) Archives(context.Context) ([]history.ArchiveSource, error) {
	var got []history.ArchiveSource
	err := r.get("archives", nil, &got)
	return got, err
}

type connectorError string

func (e connectorError) Error() string                        { return string(e) }
func (e connectorError) WireError() (string, json.RawMessage) { return string(e), nil }
func connectorResult(err error, code string) error {
	if err != nil || code == "" {
		return err
	}
	switch code {
	case "timeout":
		return context.DeadlineExceeded
	case "query":
		return history.ErrQuery
	case "connection_closed":
		return ErrConnectionClosed
	}
	return connectorError(code)
}
func (r *remote) Page(_ context.Context, source string, q history.HistoryQuery) (history.HistoryPage, error) {
	var res struct {
		Lower, Upper *int64
		Ref, Failure string
		Page         history.HistoryPage
		Keys         map[string]rowKey
	}
	err := r.get("page", struct {
		Source string
		Query  history.HistoryQuery
	}{source, q}, &res)
	r.page, r.search = res.Ref, ""
	if res.Lower != nil {
		res.Page.Older = strconv.FormatInt(*res.Lower, 10)
	}
	if res.Upper != nil {
		res.Page.Newer = strconv.FormatInt(*res.Upper, 10)
	}
	r.note(res.Keys)
	return res.Page, connectorResult(err, res.Failure)
}
func (r *remote) AnchorsPage(_ context.Context, source string, q history.HistoryAnchorsQuery) (history.HistoryAnchors, error) {
	var res struct {
		Ref, Failure string
		Hits         history.HistoryAnchors
		Refs         []string
		Keys         map[string]rowKey
	}
	err := r.get("anchors", struct {
		Source string
		Query  history.HistoryAnchorsQuery
	}{source, q}, &res)
	r.search, r.page, r.hitRefs = res.Ref, "", res.Refs
	r.note(res.Keys)
	return res.Hits, connectorResult(err, res.Failure)
}
func (r *remote) Media(_ context.Context, _, ref string) (history.Media, error) {
	var res struct {
		Failure string
	}
	err := r.get("fetch", ref, &res)
	return history.Media{}, connectorResult(err, res.Failure)
}

type writeRow struct {
	Ref                                    string
	Mine, Mentioned, NearMine, NearMention bool
	GapAt                                  time.Time
	Count                                  int
}
type publication struct {
	Source, Chat, Base, Page, Search string
	Media, Reuse, More               bool
	Offset                           int
	Next                             history.HistoryState
	Rows                             []writeRow
}

func (r *remote) commit(ctx context.Context, w history.KBHistoryRead, st *history.HistoryState, msgs []history.SourceMessage, opt history.KBHistoryWindow) error {
	id := archiveID(w.Chat.Source, w.Chat.ID)
	req := publication{Source: w.Source, Chat: w.Chat.ID, Base: r.progress[id].Base, Page: r.page, Search: r.search, Media: opt.Download != nil, Next: *st}
	if st.Positions != nil {
		ps := *st.Positions
		req.Next.Positions = &ps
		if len(ps.Anchors) > 0 && slices.Equal(ps.Anchors, r.progress[id].saved) {
			req.Reuse, ps.Anchors = true, nil
		}
		for len(ps.Anchors) > 8192 {
			next := ps.Anchors[8192:]
			ps.Anchors, req.More = ps.Anchors[:8192], true
			if err := r.get("commit", req, nil); err != nil {
				return err
			}
			req.Offset += 8192
			ps.Anchors, req.More = next, false
		}
	}
	for _, m := range msgs {
		row := writeRow{Ref: m.ID, Mine: m.Mine, Mentioned: m.Mentioned}
		if m.Type == history.TypeOmitted {
			row.GapAt = m.At
			// i18n-ignore: parse the SDK omission marker
			if _, err := fmt.Sscanf(m.Text, "[……此处省略 %d 条]", &row.Count); err != nil {
				return errAnswer
			}
		} else {
			row.NearMine = opt.NearMine != nil && opt.NearMine(m)
			row.NearMention = opt.NearMention != nil && opt.NearMention(m)
		}
		req.Rows = append(req.Rows, row)
	}
	var res struct {
		NeedMedia, Base string
		Written         int
		Archived        bool
	}
	if err := r.get("commit", req, &res); err != nil {
		return err
	}
	r.page, r.search = "", ""
	for res.NeedMedia != "" {
		if opt.Download == nil {
			return errAnswer
		}
		_, err := opt.Download(ctx, res.NeedMedia)
		abort := errors.Is(err, history.ErrDownloadAborted)
		token := res.NeedMedia
		res.NeedMedia = ""
		if e := r.get("mediaDone", struct {
			Token      string
			Use, Abort bool
		}{token, err == nil, abort}, &res); e != nil {
			return e
		}
		if abort {
			return err
		}
	}
	st.Written = res.Written
	current := checkpoint{Base: res.Base, Archived: res.Archived}
	if st.Positions != nil {
		current.saved = slices.Clone(st.Positions.Anchors)
	}
	r.progress[id] = current
	return nil
}

func (r *remote) driver() *historyDriver {
	x := r.x
	return &historyDriver{io: r, src: r, assets: func(context.Context) (Assets, error) { return r, r.refresh("gate") },
		cfg:       func(context.Context) *history.KBHistory { return &r.config },
		connected: func() bool { return r.env.Connected }, now: func() time.Time { return x.now },
		sleep: func(_ context.Context, dur time.Duration) error { return r.get("wait", dur, nil) },
		rng:   rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())), timeout: CallTimeout,
		pressureProbe: func(context.Context) pressureSnapshot { var s pressureSnapshot; r.must("pressure", nil, &s); return s },
		pressure:      newPressureController(defaultPressurePolicy()), cursorBatchLimit: defaultCursorBatchLimit,
		logf:   func(string, ...any) {},
		notify: func(_ context.Context, id string, why historyReason) { r.must("notify", notice{id, why}, nil) },
	}
}
