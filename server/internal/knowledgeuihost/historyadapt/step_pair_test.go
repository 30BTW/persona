package historyadapt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
)

// These tests pair the real round (request, decode, proof and commit into a
// real archive) with the compiled marketplace program over its own socket. Only
// the connector is scripted.
//
// begin and run reproduce the wake loop with a simulated clock around
// a round, because no installation exists here. Identity, revocation and
// process generation are covered by the host's own tests.

var pairDir string

func TestMain(m *testing.M) {
	code := m.Run()
	if pairDir != "" {
		os.RemoveAll(pairDir)
	}
	os.Exit(code)
}

var pairBinary = sync.OnceValues(func() (string, error) {
	src := "../../../../extensions/knowledge-history"
	dir, err := os.MkdirTemp("", "pair")
	if err != nil {
		return "", err
	}
	pairDir = dir
	out := filepath.Join(dir, "program")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = src

	if b, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build program: %w\n%s", err, b)
	}
	return out, nil
})

type pairProgram struct {
	cmd    *exec.Cmd
	stdin  io.Closer
	client *http.Client
	dir    string
}

func startProgram() (*pairProgram, error) {
	bin, err := pairBinary()
	if err != nil {
		return nil, err
	}
	return startProgramPath(bin)
}

func startProgramPath(bin string) (*pairProgram, error) {
	dir, err := os.MkdirTemp("", "ps") // short, as a socket path must be
	if err != nil {
		return nil, err
	}
	sock := filepath.Join(dir, "s")
	p := &pairProgram{cmd: exec.Command(bin), dir: dir}
	p.cmd.Env = []string{"PERSONA_EXTENSION_ID=knowledge-history", "PERSONA_EXTENSION_SOCKET=" + sock, "PERSONA_EXTENSION_DIR=" + dir, "PERSONA_EXTENSION_DATA=" + dir}
	if p.stdin, err = p.cmd.StdinPipe(); err != nil {
		return nil, err
	}
	if err := p.cmd.Start(); err != nil {
		return nil, err
	}
	p.client = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	for range 500 {
		if r, err := p.client.Get("http://program/health"); err == nil {
			r.Body.Close()
			return p, nil
		}
		time.Sleep(5 * time.Millisecond) // sleep-ok: poll the independent process until its socket accepts requests
	}
	p.kill()
	return nil, errors.New("program never listened")
}

func (p *pairProgram) kill() {
	_ = p.cmd.Process.Kill()
	_ = p.cmd.Wait()
	_ = p.stdin.Close()
	p.client.CloseIdleConnections()
	_ = os.RemoveAll(p.dir)
}

func (p *pairProgram) BindMessaging(ctx context.Context, _ string) (string, func(func() error) error, error) {
	return "owner", func(write func() error) error {
		if ctx.Err() != nil || write == nil {
			return ctx.Err()
		}
		return write()
	}, nil
}

func (p *pairProgram) CallJSON(ctx context.Context, method, path string, data json.RawMessage, lang string, out any) (string, error) {
	return (&smokeProgram{pairProgram: p, forbidden: []string{"source0", "name a", "SECRET", "sign in again", "Alice Example", "img-5", "not-a-picture", "private-diagnostic"}}).CallJSON(ctx, method, path, data, lang, out)
}

// ---- the scripted connector ----

type pairRow struct {
	pos                            int64
	at                             time.Time
	mine, mention, atAll, reaction bool
}

type pairHit struct {
	pos           int64
	at            time.Time
	mine, mention bool
	body          bool
}

type pairChat struct {
	id   string
	kind string // dm is read whole, group by the personal rules
	rows []pairRow
	hits []pairHit
}

func (c *pairChat) message(r pairRow) history.SourceMessage {
	m := history.SourceMessage{ID: fmt.Sprintf("%s-%d", c.id, r.pos), Position: strconv.FormatInt(r.pos, 10), At: r.at,
		SenderID: "s", SenderName: "sender", Mine: r.mine, Mentioned: r.mention, MentionedAll: r.atAll, Type: "TEXT", Text: pairToken(c.id, r.pos)}
	if r.reaction {
		m.Reactions = []history.SourceReaction{{Key: "heart", Mine: true, Count: 1}}
	}
	return m
}

func pairToken(chat string, pos int64) string { return fmt.Sprintf("tok_%s_%d_", chat, pos) }

// pairError is a coded connector error, as it arrives over the wire.
type pairError struct {
	code  string
	retry time.Duration
}

func (e pairError) Error() string { return "private text" }
func (e pairError) WireError() (string, json.RawMessage) {
	if e.retry == 0 {
		return e.code, nil
	}
	return e.code, json.RawMessage(fmt.Sprintf(`{"retry_after_ms":%d}`, e.retry.Milliseconds()))
}

// pairFeed is one source of the connector.
type pairFeed struct {
	name     string
	chats    []*pairChat
	searches bool
	limit    int
	size     func(limit int) int
	scan     int64
	hook     func(n int, q history.HistoryQuery, p *history.HistoryPage) error
	refuse   func(q history.HistoryAnchorsQuery) error
	pages    int
	perChat  map[string]int
	searched int
	calls    []time.Time
}

type pairSource struct {
	knowledgeuihost.Host
	*pairFeed // the first source
	feeds     []*pairFeed
	config    *history.KBHistory
	assets    assistantwire.KBHistoryAssets
	now       func() time.Time
	logs      []string
}

func (h *pairSource) feed(id string) *pairFeed {
	return h.feeds[slices.IndexFunc(h.feeds, func(f *pairFeed) bool { return f.name == id })]
}

var pairZone = time.FixedZone("", 0)

func init() {
	if z, err := time.LoadLocation("Asia/Shanghai"); err == nil {
		pairZone = z
	}
}

func (h *pairSource) History(context.Context) *history.KBHistory         { return h.config }
func (h *pairSource) HistorySettings(context.Context) *history.KBHistory { return h.config }
func (h *pairSource) Lang(context.Context) i18n.Lang                     { return "en" }
func (h *pairSource) Location(context.Context) *time.Location            { return pairZone }
func (h *pairSource) Notify(context.Context, string, string)             {}
func (h *pairSource) Wake()                                              {}
func (h *pairSource) JobWake(string)                                     {}
func (h *pairSource) Logf(f string, a ...any)                            { h.logs = append(h.logs, fmt.Sprintf(f, a...)) }
func (h *pairSource) HistoryAssets(context.Context) (assistantwire.KBHistoryAssets, error) {
	return h.assets, nil
}

func (f *pairFeed) archive() history.ArchiveSource {
	return history.ArchiveSource{ID: f.name, History: true, HistoryAnchors: f.searches, HistoryPageLimit: f.limit}
}

func (h *pairSource) Archives(context.Context) ([]history.ArchiveSource, error) {
	var out []history.ArchiveSource
	for _, f := range h.feeds {
		out = append(out, f.archive())
	}
	return out, nil
}

func (h *pairSource) HistoryPage(_ context.Context, id string, q history.HistoryQuery) (history.HistoryPage, error) {
	f := h.feed(id)
	f.pages++
	f.perChat[q.Chat]++
	f.calls = append(f.calls, h.now())
	c := f.chats[slices.IndexFunc(f.chats, func(c *pairChat) bool { return c.id == q.Chat })]
	size := q.Limit
	if f.size != nil {
		size = max(1, f.size(q.Limit))
	}
	p := c.page(q, size, f.scan)
	if f.hook != nil {
		if err := f.hook(f.pages, q, &p); err != nil {
			return history.HistoryPage{}, err
		}
	}
	return p, nil
}

func (c *pairChat) page(q history.HistoryQuery, size int, scan int64) history.HistoryPage {
	var p history.HistoryPage
	rows := c.rows
	index := func(pos int64) int {
		i, _ := slices.BinarySearchFunc(rows, pos, func(r pairRow, v int64) int { return int(r.pos - v) })
		return i
	}
	lo, hi := 0, len(rows)
	text := func(v int64) string { return strconv.FormatInt(v, 10) }
	switch {
	case q.Around != "":
		at, _ := strconv.ParseInt(q.Around, 10, 64)
		lo = index(at)
		hi = lo
		if lo < len(rows) && rows[lo].pos == at {
			hi++
		} else {
			from, to := int64(0), at
			if lo > 0 {
				from = rows[lo-1].pos + 1
			}
			if lo < len(rows) {
				to = rows[lo].pos - 1
			}
			p.ProvenLo, p.ProvenHi = &from, &to
		}
		for n := size - 1; n > 0 && (lo > 0 || hi < len(rows)); n-- {
			if hi == len(rows) || lo > 0 && n%2 == 0 {
				lo--
			} else {
				hi++
			}
		}
		if p.More = true; lo == hi {
			p.Deferred, p.DeferredReason = true, "history_around_incomplete"
		}
	case q.After != "":
		at, _ := strconv.ParseInt(q.After, 10, 64)
		lo = index(at + 1)
		hi = min(len(rows), lo+size)
		if scan > 0 {
			hi = min(hi, index(at+scan+1))
		}
		p.More = true
		if hi < len(rows) {
			if p.Newer = text(at + max(scan, 1)); hi > lo {
				p.Newer = text(rows[hi-1].pos)
			} else if scan == 0 {
				p.Newer = text(rows[hi].pos - 1)
			}
		}
	default:
		if q.Before != "" {
			at, _ := strconv.ParseInt(q.Before, 10, 64)
			hi = index(at)
			if scan > 0 {
				lo = index(at - scan)
			}
		}
		lo = max(lo, hi-size)
		if p.More = lo > 0; p.More {
			at, _ := strconv.ParseInt(q.Before, 10, 64)
			if p.Older = text(at - scan); hi > lo {
				p.Older = text(rows[lo].pos)
			}
		}
	}
	for _, r := range rows[lo:hi] {
		p.Messages = append(p.Messages, c.message(r))
	}
	return p
}

func (h *pairSource) HistoryAnchors(_ context.Context, id string, q history.HistoryAnchorsQuery) (history.HistoryAnchors, error) {
	f := h.feed(id)
	f.searched++
	if f.refuse != nil {
		if err := f.refuse(q); err != nil {
			return history.HistoryAnchors{}, err
		}
	}
	var all []history.HistoryAnchor
	for _, c := range f.chats {
		for _, x := range c.hits {
			if x.at.Before(q.Since) || x.at.After(q.Until) {
				continue
			}
			a := history.HistoryAnchor{Chat: c.id, Position: strconv.FormatInt(x.pos, 10), At: x.at, Mine: x.mine, Mention: x.mention}
			if i := slices.IndexFunc(c.rows, func(r pairRow) bool { return r.pos == x.pos }); x.body && i >= 0 {
				m := c.message(c.rows[i])
				a.Message = &m
			}
			all = append(all, a)
		}
	}
	slices.SortStableFunc(all, func(a, b history.HistoryAnchor) int { return b.At.Compare(a.At) })
	from, _ := strconv.Atoi(q.Cursor)
	to := min(len(all), from+max(1, q.Limit))
	out := history.HistoryAnchors{Anchors: all[from:to], MonotonicOrder: "desc", More: to < len(all)}
	if out.More {
		out.Next = strconv.Itoa(to)
	}
	return out, nil
}

// pairYears is a chat with a hit in every calendar year of the retention, so
// that the search is trusted for all of them.
func pairYears(id string) *pairChat {
	now := time.Now().In(pairZone)
	c := &pairChat{id: id, kind: "group"}
	for i, at := range []time.Time{time.Date(now.Year()-1, 12, 31, 12, 0, 0, 0, pairZone), now.Add(-10 * time.Minute)} {
		c.rows = append(c.rows, pairRow{pos: int64(i), at: at.UTC().Truncate(time.Second), mine: true})
		c.hits = append(c.hits, pairHit{pos: int64(i), at: c.rows[i].at, mine: true})
	}
	return c
}

// ---- the pair ----

type pair struct {
	h   *pairSource
	dir string
	sel *kb.Selection
	now time.Time

	ops map[string]int
}

type pairTB interface {
	Helper()
	Fatal(...any)
	Fatalf(string, ...any)
}

const (
	pairMine    = 3
	pairMention = 5
)

func newPair(t pairTB, dir string, mine, mention int, searches bool, chats ...*pairChat) *pair {
	t.Helper()
	if searches {
		chats = append(chats, pairYears("years"))
	}
	return newPairFeeds(t, dir, mine, mention, &pairFeed{chats: chats, searches: searches})
}

func newPairFeeds(t pairTB, dir string, mine, mention int, feeds ...*pairFeed) *pair {
	t.Helper()
	sel := kb.Defaults()
	for key, width := range map[string]int{kb.RuleMine: mine, kb.RuleMentions: mention} {
		r := sel.Messages.Rules[key]
		r.Context = &width
		if key == kb.RuleMentions {
			no := false
			r.IncludeAll = &no
		}
		sel.Messages.Rules[key] = r
	}
	h := &pairSource{pairFeed: feeds[0], feeds: feeds, config: &history.KBHistory{Enabled: true}}
	p := &pair{h: h, dir: dir, sel: &sel, now: time.Now().UTC().Truncate(time.Second), ops: map[string]int{}}
	h.now = func() time.Time { return p.now }
	no := false
	for i, f := range feeds {
		f.name, f.perChat = fmt.Sprintf("source%d", i), map[string]int{}
		if f.limit == 0 {
			f.limit = 50
		}
		h.config.Sources = append(h.config.Sources, history.KBHistorySource{Name: f.name, NeedsSearchIndex: &no, Profile: "standard", Media: history.KBHistoryMediaOff})
	}
	p.open(t)
	for _, f := range feeds {
		plan, _, err := h.assets.LoadPlan(f.name)
		if err != nil {
			t.Fatal(err)
		}
		var list []history.HistoryChat
		for _, c := range f.chats {
			list = append(list, history.HistoryChat{ID: c.id, Kind: c.kind, Name: "name " + c.id})
		}
		if err := plan.Regenerate(list, p.now); err != nil {
			t.Fatal(err)
		}
		if _, err := plan.Approve(p.now); err != nil {
			t.Fatal(err)
		}
		if ok, err := h.assets.Handoff(context.Background(), f.name, "owner", false, plan.ApprovedAt(), h.assets.HistoryRevision()); err != nil || !ok {
			t.Fatal("handoff", err)
		}
	}
	return p
}

// open is the assistant process coming up on the archive on disk.
func (p *pair) open(t pairTB) {
	t.Helper()
	s, err := kb.NewStore(p.dir)
	if err != nil {
		t.Fatal(err)
	}
	p.h.assets = (&kb.Engine{Store: s, ConsentSelection: func() *kb.Selection { return p.sel }}).HistoryAssets(func(context.Context, string, bool) bool { return true })

}

func (p *pair) state(t pairTB, id string) history.HistoryState {
	st, ok, err := p.h.assets.HistoryState(archiveID("source0", id))
	if err != nil || !ok {
		t.Fatal("state", id, err)
	}
	return st
}
func (p *pair) run(t *testing.T) {
	prog := runProgram(t)
	_, dispatch := New(p.h)
	for i := range p.h.config.Sources {
		cfg := &p.h.config.Sources[i]
		cfg.IntervalSeconds = &history.KBRange{.000001, .000001}
		cfg.QuietPeriodsPerDay = &history.KBRange{0, 0}
	}
	if err := dispatch(t.Context(), prog, nil); err != nil {
		t.Fatal(err, p.h.logs)
	}
}

var (
	pairTokens = regexp.MustCompile(`tok_([A-Za-z0-9]+)_(\d+)_`)
	pairGaps   = regexp.MustCompile(`此处省略 (\d+) 条`) // i18n-ignore: archive data
)

// archived counts each message in the archive's own files, and lists the
// omission lines of each chat in the order of the days.
func (p *pair) archived(t pairTB) (map[string]map[int64]int, map[string][]int) {
	t.Helper()
	out, gaps := map[string]map[int64]int{}, map[string][]int{}
	err := filepath.WalkDir(p.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".md") || filepath.Base(filepath.Dir(path)) != "messages" {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		chat := filepath.Base(filepath.Dir(filepath.Dir(path)))
		chat = chat[strings.LastIndex(chat, "-")+1:]
		for _, m := range pairTokens.FindAllStringSubmatch(string(b), -1) {
			if out[m[1]] == nil {
				out[m[1]] = map[int64]int{}
			}
			pos, _ := strconv.ParseInt(m[2], 10, 64)
			out[m[1]][pos]++
		}
		for _, m := range pairGaps.FindAllStringSubmatch(string(b), -1) {
			n, _ := strconv.Atoi(m[1])
			gaps[chat] = append(gaps[chat], n)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out, gaps
}

func (p *pair) done(t pairTB, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if st := p.state(t, id); st.State != history.HistoryDone {
			t.Fatalf("chat %s is %q (%s, %s), retry at %s, positions %+v", id, st.State, st.LastError, st.DeferredReason, st.RetryAt, st.Positions)
		}
	}
}

func (p *pair) kept(t pairTB, id string, want []int64) {
	t.Helper()
	got := []int64{}
	all, _ := p.archived(t)
	for pos, n := range all[id] {
		if n != 1 {
			t.Fatalf("chat %s has message %d %d times", id, pos, n)
		}
		got = append(got, pos)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("chat %s kept %v\nwant %v", id, got, want)
	}
}

func pairRows(n int, step time.Duration, edit func(*pairRow), deleted ...int64) []pairRow {
	start := time.Now().UTC().Truncate(24 * time.Hour).Add(-100 * 24 * time.Hour)
	var out []pairRow
	for pos := range int64(n) {
		r := pairRow{pos: pos, at: start.Add(time.Duration(pos) * step)}
		if edit != nil {
			edit(&r)
		}
		if !slices.Contains(deleted, pos) {
			out = append(out, r)
		}
	}
	return out
}

// Match the old search fixture and keep these messages inside short review windows.
func recentPairRows(n int, edit func(*pairRow)) []pairRow {
	rows := pairRows(n, time.Minute, edit)
	start := time.Now().UTC().Add(-time.Duration(n+24) * time.Minute).Truncate(time.Hour)
	for i := range rows {
		rows[i].at = start.Add(time.Duration(i) * time.Minute)
	}
	return rows
}

func pairAt(pos int64) time.Time {
	return pairRows(1, 0, nil)[0].at.Add(time.Duration(pos) * time.Minute)
}

func pairOwn(at ...int64) func(*pairRow) {
	return func(r *pairRow) { r.mine = slices.Contains(at, r.pos) }
}

func pairSpan(lo, hi int64) (out []int64) {
	for pos := lo; pos <= hi; pos++ {
		out = append(out, pos)
	}
	return out
}

func pairWhole(id string, n int) *pairChat {
	return &pairChat{id: id, kind: "dm", rows: pairRows(n, time.Minute, nil)}
}

// ---- scenarios ----

func reviewContext(ctx context.Context, message string, seq int) context.Context {
	return context.WithValue(ctx, knowledgeuihost.ReviewTurn{}, knowledgeuihost.NewReviewTurn("m", "s", message, seq))
}

func approvePair(t *testing.T, p *pair, days int) {
	t.Helper()
	p.sel.History = map[string]kb.HistorySelection{"source0": {BackDays: &days}}
	a := p.h.assets
	plan, _, err := a.LoadPlan("source0")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = plan.Approve(plan.GeneratedAt()); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.Handoff(t.Context(), "source0", "owner", false, plan.ApprovedAt(), a.HistoryRevision()); err != nil || !ok {
		t.Fatal(err)
	}

}

func seedHistory(t *testing.T, dir, chat string, st history.HistoryState) error {
	t.Helper()
	store, err := kb.NewStore(dir)
	if err != nil {
		return err
	}
	defer store.CloseArchive()
	return store.PutHistoryState(chat, st)
}
