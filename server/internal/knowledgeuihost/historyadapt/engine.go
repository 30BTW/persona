package historyadapt

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
)

// All grants and handles die with dispatch. Each externally visible effect
// is separately fenced against installation turnover and changes of consent.
type session struct {
	req         engineRequest
	closed      func()
	stopped     *history.KBHistoryStop
	releaseOnly string
	released    int

	ctx              context.Context
	ctl              *controls
	slot             knowledgeuihost.Installation
	assets           assistantwire.KBHistoryAssets
	now              func() time.Time
	revision         uint64
	day              time.Time
	key              []byte
	sources          map[string]*grant
	order            []string
	lock             *historyLock
	backed           bool
	method, callChat string
	leaseSource      *grant
}

type grant struct {
	config            history.KBHistorySource
	info              history.ArchiveSource
	owner, ref        string
	media             bool
	fence             func(func() error) error
	plan              assistantwire.KBHistoryPlan
	chats             map[string]*conversation
	listed            map[string]string
	listRevision      uint64
	aliases, original map[string]string
	cut               time.Time
	index             *openedIndex
	response          *resultPage
	activeChat        *conversation
	observed          map[string]json.RawMessage
	blocked           historyReason
	mirror            map[string]json.RawMessage
}

type conversation struct {
	ref, id, filing, rank string
	read                  history.KBHistoryRead
	rules                 history.KBHistoryAnchors
	cut                   time.Time
	base                  string
	previous              history.HistoryState
	incoming              []history.PositionAnchor
	rows                  map[string]history.SourceMessage
}

// A newly selected chat reopens its checkpoint and gets fresh row and
// cursor handles. Keep source and search references for the whole round.
func (g *grant) selectChat(c *conversation) {
	prev := g.activeChat
	if c == prev {
		return
	}
	if prev != nil {
		prev.rows, prev.incoming, prev.base = nil, nil, ""
		prev.previous = history.HistoryState{}
		for raw, ref := range g.aliases {
			if strings.HasPrefix(raw, "key:"+prev.ref+":") || strings.HasPrefix(raw, prev.ref+"\x00") {
				delete(g.aliases, raw)
				delete(g.original, ref)
			}
		}
		if g.index != nil && g.index.chat == prev {
			g.index.chat, g.index.rows = nil, nil
		}
	}
	if c != nil && c.rows == nil {
		c.rows = map[string]history.SourceMessage{}
	}
	g.activeChat = c
}

func (g *grant) alias(raw string) string {
	if raw == "" {
		return ""
	}
	if g.aliases[raw] == "" {
		ref := strings.ToLower(rand.Text())
		g.original[ref], g.aliases[raw] = raw, ref
	}
	return g.aliases[raw]
}
func (r *session) active(g *grant) error {
	if g == nil || r.ctl.closed.Load() || r.ctx.Err() != nil || r.assets.ReadOnly() {
		return history.ErrHistoryNotApproved
	}
	if !r.day.Equal(r.assets.CutoffFor(1)) {
		return history.ErrHistoryReadChanged
	}
	cfg := r.ctl.host.History(r.ctx)
	live, ok := cfg.Source(g.config.Name)
	if !cfg.On() || !ok || live.Media.Allows() && g.info.Media && !g.media {
		return history.ErrHistoryNotApproved
	}
	g.config, g.media = live, live.Media.Allows() && g.info.Media
	if _, stop := r.assets.ReadStop(); stop {
		return history.ErrHistoryNotApproved
	}
	return g.fence(nil)
}

func (r *session) sameApproval(g *grant) bool {
	p, found, err := r.assets.LoadPlan(g.config.Name)
	return err == nil && found && p.ApprovedAt() != nil && g.plan.ApprovedAt() != nil &&
		p.ApprovedAt().Equal(*g.plan.ApprovedAt()) && p.GeneratedAt().Equal(g.plan.GeneratedAt())
}

func (r *session) current(g *grant) error {
	revision := r.assets.HistoryRevision()
	hadMedia := g != nil && g.media
	if err := r.active(g); err != nil {
		return err
	}
	if err := checkHandoff(r.ctx, r.assets, g.config.Name, g.owner, g.media); err != nil {
		if r.releaseOnly == "" && errors.Is(err, history.ErrHistoryNotApproved) && actionKey(err) == "" {
			r.withdraw(g)
		}
		return err
	}
	if revision != r.revision {
		// Only a single narrowing under the original approval can continue.
		// An off/on pair must still invalidate the in-flight read.
		if revision != r.revision+1 || !r.sameApproval(g) {
			return history.ErrHistoryNotApproved
		}
		narrower := hadMedia && !g.media
		rules := r.assets.Selection()
		for _, c := range g.chats {
			if need := rules.Need(g.config.Name, c.read.Chat); need != c.read.Need && !need.Wider(c.read.Need) {
				narrower = true
				break
			}
		}
		if !narrower {
			return history.ErrHistoryNotApproved
		}
		r.revision = revision
	}
	if revision != r.assets.HistoryRevision() {
		return history.ErrHistoryNotApproved
	}
	return nil
}

// A widening during a read must revoke the old approval before another
// wake. The plugin cannot be given the widened plan to do this itself.
func (r *session) withdraw(g *grant) {
	if w, _, err := g.plan.Check(); err != nil || !w.Changed || r.active(g) != nil {
		return
	}
	n, err := g.plan.RevokeIfWidened()
	if r.sources[g.ref] == nil {
		r.revision = r.assets.HistoryRevision()
	}
	why := newReason("plan_changed", "count", strconv.Itoa(n))
	if err != nil {
		r.ctl.host.Logf("history withdrawal: %v", err)
		why = newReason("plan_save_failed", "class", "error")
	} else if n == 0 {
		return
	}
	if r.ctl.recordBlock(r.assets.DataDir(), g.config.Name, why, r.now(), r.ctl.host.Logf) {
		r.ctl.stopped(r.ctx, g.config.Name, why)
	}
}

func (r *session) authorize(g *grant, c *conversation) (time.Time, error) {
	if err := r.current(g); err != nil {
		return time.Time{}, err
	}
	if !g.info.History || c == nil || !c.read.Need.Read || c.filing != g.config.Name && !slices.Contains(g.info.Sources, c.filing) {
		return time.Time{}, history.ErrHistoryNotApproved
	}
	at, err := r.assets.Authorize(r.ctx, c.read)
	if err == nil && (!at.Equal(g.plan.GeneratedAt()) || !c.cut.Equal(r.assets.CutoffFor(c.read.Need.Days))) {
		err = history.ErrHistoryReadChanged
	}
	return at, err
}

func (r *session) open() error {
	a, h := r.assets, r.ctl.host
	r.sources = map[string]*grant{}
	r.revision, r.day = a.HistoryRevision(), a.CutoffFor(1)
	cfg := h.History(r.ctx)
	if !cfg.On() {
		return nil
	}
	var archives []history.ArchiveSource
	for _, src := range cfg.Sources {
		if r.releaseOnly != "" && src.Name != r.releaseOnly {
			continue
		}
		plan, found, err := a.LoadPlan(src.Name)
		if err != nil || !found || plan.ApprovedAt() == nil {
			continue
		}
		if archives == nil {
			archives, err = h.Archives(r.ctx)
			if err != nil {
				return err
			}
		}
		archive := historyArchive(archives, src.Name)
		if archive == nil {
			continue
		}
		owner, fence, err := r.slot.BindMessaging(r.ctx, src.Name)
		if err != nil {
			h.Logf("history account unavailable: %v", err)
			continue
		}
		g := &grant{config: src, info: *archive, owner: owner, media: archive.Media && src.Media.Allows(), ref: rand.Text(), plan: plan, fence: fence, aliases: map[string]string{}, original: map[string]string{}}
		if err = r.current(g); err != nil {
			if pendingImport(a, plan, archive.HistoryAnchors) {
				notifyImport(r.ctx, h, plan, err)
			}
			continue
		}
		if r.key == nil {
			if r.key, err = logKey(a.DataDir()); err != nil {
				return err
			}
		}
		if err = r.list(g); err != nil {
			return err
		}
		r.sources[g.ref] = g
		r.order = append(r.order, g.ref)
	}
	return nil
}

func (r *session) list(g *grant) error {
	rules := r.assets.Selection()
	if rules.Stopgap() {
		return history.ErrHistorySelectionUnavailable
	}
	g.listed, g.chats = map[string]string{}, map[string]*conversation{}
	g.aliases["source:"+g.config.Name] = g.ref
	var hashes []string
	if u := rules.Need(g.config.Name, history.HistoryChat{Kind: "unlisted"}); u.Read {
		g.cut = r.assets.CutoffFor(u.Days)
	}
	for chat := range g.plan.Chats() {
		need := rules.Need(g.config.Name, chat)
		g.listed[chat.ID] = ""
		if !need.Read {
			continue
		}
		filing := cmp.Or(chat.Source, g.config.Name)
		if filing != g.config.Name && !slices.Contains(g.info.Sources, filing) {
			return history.ErrHistoryNotApproved
		}
		c := &conversation{ref: g.alias("chat:" + chat.ID), filing: filing, id: archiveID(filing, chat.ID), rules: rules.Anchors(g.config.Name, filing), cut: r.assets.CutoffFor(need.Days), read: history.KBHistoryRead{Source: g.config.Name, Chat: chat, Need: need}, rows: map[string]history.SourceMessage{}}
		if !need.Whole && (g.cut.IsZero() || c.cut.Before(g.cut)) {
			g.cut = c.cut
		}
		c.rank = historyHash(r.key, filing, chat.ID)
		hashes = append(hashes, c.rank)
		g.chats[c.ref], g.listed[chat.ID] = c, c.ref
	}
	slices.Sort(hashes)
	for _, c := range g.chats {
		i, _ := slices.BinarySearch(hashes, c.rank)
		order := fmt.Sprintf("%012d-%s", 2*i+1, rand.Text())
		g.original[order], g.aliases["order:"+c.rank], c.rank = c.rank, order, order
	}
	g.listRevision = r.revision
	return nil
}

func (r *session) env() (any, error) {
	zone := historyZone(r.ctl.host.Location(r.ctx))
	if zone == nil {
		return nil, errStep
	}
	type config struct {
		Ref      string
		Settings history.KBHistorySource
	}
	var sources []config
	for _, ref := range r.order {
		g := r.sources[ref]
		if err := r.current(g); err != nil {
			return nil, err
		}
		src := g.config
		switch src.Profile {
		case "", "standard", "local", "careful", "steady":
		default:
			src.Profile = "careful"
		}
		src.RunLast, src.DeferChats = chatRefs(src.RunLast, g.listed), chatRefs(src.DeferChats, g.listed)
		sources = append(sources, config{ref, src})
	}
	connected := true
	if h, ok := r.ctl.host.(interface{ Connected() bool }); ok {
		connected = h.Connected()
	}
	return map[string]any{"Release": r.releaseOnly != "", "Zone": zone.String(), "Enabled": true, "Connected": connected, "Sources": sources, "Indexed": r.assets.Indexed()}, nil
}

func (r *session) archives() (any, error) {
	infos, err := r.ctl.host.Archives(r.ctx)
	if err != nil {
		return nil, err
	}
	var out []history.ArchiveSource
	for _, ref := range r.order {
		g := r.sources[ref]
		a := historyArchive(infos, g.config.Name)
		if a == nil || !a.History {
			g.info.History = false
			out = append(out, history.ArchiveSource{ID: g.ref})
			continue
		}
		if (a.Media && g.config.Media.Allows()) != g.media || r.current(g) != nil {
			return nil, history.ErrHistoryNotApproved
		}
		g.info = *a
		view := history.ArchiveSource{ID: g.ref, Media: g.media, History: true, HistoryLocalAnchors: a.HistoryLocalAnchors, HistoryPageLimit: a.HistoryPageLimit, HistoryAnchors: a.HistoryAnchors, HistoryFill: safeFill(a.HistoryFill)}
		out = append(out, view)
	}
	return out, nil
}

func (r *session) planPage(g *grant, part int) (any, error) {
	type row struct {
		Chat           history.HistoryChat
		Need           history.ReadPlan
		Mine, Mentions int
		Order          string
	}
	var items []row
	if part < 0 || part > g.plan.ChatCount()/512 {
		return nil, errStep
	}
	skip := part * 512
	last := true
	for chat := range g.plan.Chats() {
		c := g.chats[g.listed[chat.ID]]
		if c == nil {
			continue
		}
		if skip > 0 {
			skip--
			continue
		}
		if len(items) >= 512 {
			last = false
			break
		}
		view := history.HistoryChat{ID: c.ref, Source: g.alias("source:" + c.filing), Kind: g.code(chat.Kind), Bot: chat.Bot, Estimate: chat.Estimate}
		items = append(items, row{view, c.read.Need, c.rules.Mine, c.rules.Mentions, c.rank})
	}
	return map[string]any{"Found": true, "Last": last, "Approved": g.plan.ApprovedAt(), "Generated": g.plan.GeneratedAt(), "Items": items, "Unlisted": r.assets.Selection().Need(g.config.Name, history.HistoryChat{Kind: "unlisted"})}, nil
}

func (r *session) close() {
	if r.method != "" {
		r.ctl.calls.Unlock()
		r.method = ""
	}
	if r.lock != nil {
		r.lock.release()
		r.lock = nil
	}
}

func (r *session) answer(op engineOp) (any, error) {
	if r.releaseOnly != "" {
		switch op.Op {
		case "env", "plan", "checkpoint", "commit", "statusGet", "statusPatch":
		default:
			return nil, errStep
		}
	}
	switch op.Op {
	case "revoke":
		var ref string
		if unpack(op.Args, &ref) != nil || r.sources[ref] == nil {
			return nil, errStep
		}
		g := r.sources[ref]
		if err := r.current(g); err != nil {
			return nil, err
		}
		w, _, err := g.plan.Check()
		if err != nil || !w.Changed {
			return nil, history.ErrHistoryNotApproved
		}
		return g.plan.RevokeIfWidened()
	case "env", "gate":
		return r.env()
	case "archives":
		return r.archives()
	case "cutoff":
		var days int
		if unpack(op.Args, &days) != nil || days < 0 {
			return nil, errStep
		}
		return r.assets.CutoffFor(days), nil
	case "lease":
		var q struct{ Action, Source string }
		if unpack(op.Args, &q) != nil {
			return nil, errStep
		}
		switch q.Action {
		case "take":
			if r.lock != nil || len(r.sources) == 0 {
				return nil, errStep
			}
			var err error
			r.lock, err = lockHistory(r.assets.DataDir(), r.ctl.instance, r.now())
			if errors.Is(err, errHistoryLocked) || errors.Is(err, errHistoryLeased) {
				return false, nil
			}
			if err == nil && r.lock.previous != nil {
				old := r.lock.previous
				_ = appendLog(r.assets.DataDir(), r.assets.Zone(), logLine{At: r.now(), Event: "takeover", historyReason: newReason("stale_lease", "pid", strconv.Itoa(old.PID), "heartbeat", old.Heartbeat.UTC().Format(time.RFC3339))})
			}
			return err == nil, err
		case "beat":
			if r.lock == nil {
				return nil, errStep
			}
			r.leaseSource = r.sources[q.Source]
			if r.leaseSource == nil {
				return nil, errStep
			}
			r.lock.lease.Source = r.leaseSource.config.Name
			return true, r.lock.beat(r.now())
		case "release":
			r.close()
			return true, nil
		}
	case "backup":
		if r.lock == nil || r.backed {
			return nil, errStep
		}
		_, err := backupKB(r.assets.DataDir(), r.now())
		r.backed = err == nil
		return struct{}{}, err
	case "beginCall":
		var q struct{ Method, Chat string }
		if r.lock == nil || !r.backed || r.method != "" || unpack(op.Args, &q) != nil || q.Method == "" {
			return nil, errStep
		}
		queued := !r.ctl.calls.TryLock()
		if queued {
			r.ctl.calls.Lock()
		}
		r.method, r.callChat = q.Method, q.Chat
		return queued, nil
	case "endCall":
		if r.method == "" {
			return nil, errStep
		}
		r.method = ""
		r.ctl.calls.Unlock()
		return struct{}{}, nil
	case "wait":
		var wait time.Duration
		if unpack(op.Args, &wait) != nil || wait < 0 || wait > 30*time.Second || r.method != "" {
			return nil, errStep
		}
		select {
		case <-r.ctx.Done():
			return nil, r.ctx.Err()
		case <-time.After(wait):
			return struct{}{}, nil
		}
	case "pressure", "statusGet", "statusPatch", "log", "block", "stop", "notify", "fetch", "mediaDone":
		return r.control(op)
	}
	var q struct{ Source string }
	if json.Unmarshal(op.Args, &q) != nil {
		return nil, errStep
	}
	g := r.sources[q.Source]
	if op.Op == "commit" && g != nil {
		// Commit checks current authority and owns cleanup on denial.
		return r.commit(g, op.Args)
	}
	if err := r.current(g); err != nil {
		return nil, err
	}
	switch op.Op {
	case "plan":
		var req struct {
			Source string
			Part   int
		}
		if unpack(op.Args, &req) != nil {
			return nil, errStep
		}
		return r.planPage(g, req.Part)
	case "check", "checkpoint":
		var req struct {
			Source, Chat, Base string
			Part               int
		}
		if unpack(op.Args, &req) != nil {
			return nil, errStep
		}
		c := g.chats[req.Chat]
		if op.Op == "checkpoint" {
			return r.checkpoint(g, c, req.Base, req.Part)
		}
		if req.Chat != "" {
			at, err := r.authorize(g, c)
			if err != nil {
				return r.changed(g, c, err, false)
			}
			return at, nil
		}
		changed, _, err := g.plan.Check()
		return changed, err
	case "page":
		return r.readPage(g, op.Args)
	default:
		return r.indexOp(g, op)
	}
}

func safeFill(value string) string {
	switch value {
	case "remote", "local", "ephemeral":
		return value
	}
	return ""
}

func (g *grant) position(pos string) string {
	if _, err := strconv.ParseInt(pos, 10, 64); err == nil || pos == "" {
		return pos
	}
	return g.alias("position:" + pos)
}

func (g *grant) token(scope, raw string) string {
	if raw == "" {
		return ""
	}
	return strconv.Itoa(len(raw)) + "." + g.alias(scope+"\x00"+raw)
}
func (g *grant) cursor(scope, ref string) (string, bool) {
	if ref == "" {
		return "", true
	}
	_, key, _ := strings.Cut(ref, ".")
	raw, ok := strings.CutPrefix(g.original[key], scope+"\x00")
	return raw, ok && ref == g.token(scope, raw)
}
