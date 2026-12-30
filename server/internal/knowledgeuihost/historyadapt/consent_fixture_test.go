package historyadapt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

// The source pages and the clock are synthetic. Consent, archive publication,
// staging, status and the marketplace process use the production paths.
type consentSource struct {
	info    history.ArchiveSource
	chats   []history.HistoryChat
	convs   map[string][]history.SourceMessage
	anchors map[int][]history.HistoryAnchor
	pageCap int
	media   func(string) (history.Media, error)
	hook    func(int, history.HistoryQuery) (history.HistoryPage, error, bool)
	queries []history.HistoryQuery
}

type consentFixture struct {
	*pairSource
	t          *testing.T
	src        *consentSource
	cfg        *history.KBHistory
	driver     *controls
	data       string
	p          *pair
	store      *kb.Store
	e          assistantwire.KBHistoryAssets
	notices    []string
	calls      int
	writeError func(context.Context) error
	pressure   func() int64
}

type consentWrites struct {
	assistantwire.KBHistoryAssets
	fixture *consentFixture
}

func (a consentWrites) CommitPage(ctx context.Context, page assistantwire.KBHistoryCommit) error {
	if f := a.fixture.writeError; f != nil && len(page.Messages) > 0 {
		if err := f(ctx); err != nil {
			return err
		}
	}
	return a.KBHistoryAssets.CommitPage(ctx, page)
}

func newConsentFixture(t *testing.T, src *consentSource) *consentFixture {
	t.Helper()
	dir := t.TempDir()
	store, err := kb.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.CloseArchive() })
	sel := kb.Defaults()
	sel.History = map[string]kb.HistorySelection{}
	no := false
	cfg := &history.KBHistory{Enabled: true, Sources: []history.KBHistorySource{{Name: testSource, Profile: "standard", NeedsSearchIndex: &no, PageLimit: 10}}}
	h := &pairSource{pairFeed: &pairFeed{}, config: cfg}
	p := &pair{h: h, sel: &sel, dir: dir, now: time.Now().UTC().Truncate(time.Second), ops: map[string]int{}}
	h.now = func() time.Time { return p.now }
	ht := &consentFixture{pairSource: h, src: src, cfg: cfg, t: t, p: p, store: store, data: dir}
	ht.driver = &controls{host: ht, instance: "test"}
	engine := &kb.Engine{Store: store, ConsentSelection: func() *kb.Selection { return p.sel }, AttachmentDaysBySource: map[string]int{testSource: 3650}}
	ht.e = consentWrites{engine.HistoryAssets(func(ctx context.Context, source string, media bool) bool {
		return !media || cfg.Sources[0].Media.Allows()
	}), ht}
	h.assets = ht.e
	return ht
}

func (h *consentFixture) selection(edit func(*kb.Selection)) {
	sel := h.p.sel.Clone()
	edit(&sel)
	defer h.store.ChangeHistoryConsent()()
	h.p.sel = &sel
}
func (h *consentFixture) plan(modes map[string]string) {
	h.t.Helper()
	for id, mode := range modes {
		h.p.sel.SetItem(kb.SelectionItem{Source: testSource, Kind: kb.ItemChat, ID: id, Read: true, Store: mode == "full"})
	}
	plan, _, err := h.e.LoadPlan(testSource)
	if err != nil {
		h.t.Fatal(err)
	}
	if err = plan.Regenerate(h.src.chats, h.p.now); err != nil {
		h.t.Fatal(err)
	}
	if _, err = plan.Approve(h.p.now); err != nil {
		h.t.Fatal(err)
	}
	h.handoff(plan)
}
func (h *consentFixture) handoff(plan assistantwire.KBHistoryPlan) {
	h.t.Helper()
	if ok, err := h.e.Handoff(h.t.Context(), testSource, "owner", h.src.info.Media && h.cfg.Sources[0].Media.Allows(), plan.ApprovedAt(), h.e.HistoryRevision()); err != nil || !ok {
		h.t.Fatal("handoff", err)
	}
}

// Drive time and machine load independently of the test runner, including
// waits and pressure probes nested inside the image callback.
type consentProgram struct {
	*pairProgram
	now    *time.Time
	probe  bool
	before func(engineOp)
}

func (p *consentProgram) CallJSON(ctx context.Context, method, path string, request json.RawMessage, lang string, out any) (string, error) {
	if p.probe {
		var msg engineRequest
		if err := json.Unmarshal(request, &msg); err != nil {
			return "", err
		}
		msg.Result = pressureSnapshot{}
		request, _ = json.Marshal(msg)
	}
	kind, err := p.pairProgram.CallJSON(ctx, method, path, request, lang, out)
	if err != nil {
		return kind, err
	}
	raw := out.(*json.RawMessage)
	var op engineOp
	if err := json.Unmarshal(*raw, &op); err != nil {
		return kind, err
	}
	if p.before != nil {
		p.before(op)
	}
	p.probe = op.Op == "pressure"
	if op.Op == "wait" {
		var delay time.Duration
		if unpack(op.Args, &delay) != nil || delay < 0 || delay > 30*time.Second {
			return kind, errStep
		}
		*p.now = p.now.Add(delay)
		op.Args = json.RawMessage("0")
		*raw, err = json.Marshal(op)
	}
	return kind, err
}

func (h *consentFixture) run() {
	h.t.Helper()
	program, err := startProgram()
	if err != nil {
		h.t.Fatal(err)
	}
	defer program.kill()
	slot := &consentProgram{pairProgram: program, now: &h.p.now}
	run := &session{ctx: h.t.Context(), ctl: h.driver, slot: slot, assets: h.e, now: h.now, closed: func() { h.t.Fatal("stop failed") }}
	err = run.run()
	if err != nil && !errors.Is(err, history.ErrHistoryNotApproved) {
		if stop, stopped := h.e.ReadStop(); !stopped || stop.Code != "state_unreadable" {
			h.t.Fatal(err)
		}
	}
}
func (h *consentFixture) state(id string) history.HistoryState {
	h.t.Helper()
	st, ok, err := h.e.HistoryState(archiveID(testSource, id))
	if !ok || err != nil {
		h.t.Fatal("missing checkpoint", id, err)
	}
	return st
}
func (h *consentFixture) text(id string) string {
	return h.store.Since(archiveID(testSource, id), time.Time{}, 1<<20)
}
func (h *consentFixture) imagePath(id, ref string) string {
	chat := history.HistoryChat{Kind: "dm", ID: id}
	c := &conversation{id: archiveID(testSource, id), read: history.KBHistoryRead{Chat: chat, Source: testSource, Need: h.e.Selection().Need(testSource, chat)}}
	return stagingPath(h.data, "owner", c, ref)
}
func (h *consentFixture) stage(id, ref string, m history.Media) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return writeFileAtomic(h.imagePath(id, ref), raw)
}
func (h *consentFixture) Notify(_ context.Context, _, s string) { h.notices = append(h.notices, s) }
func (h *consentFixture) Archives(context.Context) ([]history.ArchiveSource, error) {
	h.calls++
	return []history.ArchiveSource{h.src.info}, nil
}
func (h *consentFixture) HistoryChats(context.Context, string) ([]history.HistoryChat, error) {
	h.calls++
	return h.src.chats, nil
}
func (h *consentFixture) HistoryAnchors(_ context.Context, _ string, q history.HistoryAnchorsQuery) (history.HistoryAnchors, error) {
	return history.HistoryAnchors{Anchors: h.src.anchors[q.Since.Year()]}, nil
}
func (h *consentFixture) ArchiveMedia(_ context.Context, _, ref string) (history.Media, error) {
	return h.src.media(ref)
}
func (h *consentFixture) HostPressure(context.Context) (int64, int, int64, int64, int64) {
	if h.pressure != nil {
		return h.pressure(), 0, 0, 0, 0
	}
	return 0, 0, 0, 0, 0
}
func (h *consentFixture) HistoryPage(_ context.Context, _ string, q history.HistoryQuery) (history.HistoryPage, error) {
	f := h.src
	f.queries = append(f.queries, q)
	n := len(f.queries)
	hook, msgs := f.hook, f.convs[q.Chat]
	if hook != nil {
		if p, err, ok := hook(n, q); ok {
			return p, err
		}
	}
	if msgs == nil {
		return history.HistoryPage{Unreadable: true}, nil
	}
	limit := max(q.Limit, 1)
	if f.pageCap > 0 {
		limit = min(limit, f.pageCap)
	}
	last := len(msgs) - 1
	lo, hi := 0, -1
	switch {
	case q.Around != "":
		p, _ := strconv.Atoi(q.Around)
		side := limit/2 + 5
		lo, hi = max(0, p-side), min(last, p+side)
	case q.After != "":
		a, _ := strconv.Atoi(q.After)
		lo, hi = a+1, min(last, a+limit+5)
	default:
		b := len(msgs)
		if q.Before != "" {
			b, _ = strconv.Atoi(q.Before)
		}
		lo, hi = max(0, b-limit-5), min(last, b-1)
	}
	page := history.HistoryPage{}
	if lo > hi {
		return page, nil
	}
	page.Messages = slices.Clone(msgs[lo : hi+1])
	if lo > 0 {
		page.More, page.Older = true, strconv.Itoa(lo)
	}
	if hi < last {
		page.Newer = strconv.Itoa(hi)
	}
	return page, nil
}
func historyConv(chat string, n int, start time.Time, step time.Duration, mine ...int) []history.SourceMessage {
	out := make([]history.SourceMessage, n)
	for i := range out {
		out[i] = history.SourceMessage{ID: fmt.Sprintf("%s-%d", chat, i), Position: strconv.Itoa(i), SenderID: "u1", SenderName: "Alice Example",
			Type: "TEXT", Text: fmt.Sprintf("SECRET text %s #%d.", chat, i), At: start.Add(time.Duration(i) * step)}
		if slices.Contains(mine, i) {
			out[i].Mine = true
		}
	}
	return out
}

var keptNumber = regexp.MustCompile(`#(\d+)\.`)

// kept are the positions of a chat's archived messages, each once (a repeat fails the test).
func (ht *consentFixture) kept(chat string) []int {
	ht.t.Helper()
	var out []int
	seen := map[int]bool{}
	for _, m := range keptNumber.FindAllStringSubmatch(ht.text(chat), -1) {
		n, _ := strconv.Atoi(m[1])
		if seen[n] {
			ht.t.Fatalf("message #%d archived twice", n)
		}
		seen[n] = true
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

func span(lo, hi int) []int {
	var out []int
	for i := lo; i <= hi; i++ {
		out = append(out, i)
	}
	return out
}

func recentStart(n int, step time.Duration) time.Time {
	return time.Now().UTC().Add(-time.Duration(n+24) * step).Truncate(time.Hour)
}

func positionalSource(chat string, msgs []history.SourceMessage, anchors ...int) *consentSource {
	src := &consentSource{info: history.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true},
		chats: []history.HistoryChat{{ID: chat, Name: "Group", Kind: "group", Estimate: len(msgs)}},
		convs: map[string][]history.SourceMessage{chat: msgs}, anchors: map[int][]history.HistoryAnchor{}}
	for _, p := range anchors {
		m := msgs[p]
		y := m.At.Year()
		src.anchors[y] = append(src.anchors[y], history.HistoryAnchor{Chat: chat, Position: m.Position, At: m.At, Mine: true, Message: &m})
	}
	return src
}

func historyYears(now, cut time.Time, zone *time.Location) []historyAnchorYear {
	now = now.In(zone)
	var out []historyAnchorYear
	for y := now.Year(); y >= cut.In(zone).Year(); y-- {
		since := time.Date(y, 1, 1, 0, 0, 0, 0, zone)
		until := time.Date(y+1, 1, 1, 0, 0, 0, 0, zone).Add(-time.Second)
		if since.Before(cut) {
			since = cut
		}
		if until.After(now) {
			until = now
		}
		out = append(out, historyAnchorYear{Year: y, Since: since.UTC(), Until: until.UTC()})
	}
	return out
}
