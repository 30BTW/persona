package historyadapt

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

type smokeChat struct {
	dir     string
	read    history.KBHistoryRead
	id      string
	scripts map[string]history.HistoryPage
	queries []string
	commits int
	now     time.Time
}

func (s *smokeChat) open(t *testing.T) (*kb.Store, assistantwire.KBHistoryAssets) {
	t.Helper()
	store, err := kb.NewStore(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	sel := kb.Defaults()
	e := kb.Engine{Store: store, TextDays: 3650, ConsentSelection: func() *kb.Selection { return &sel }}
	return store, e.HistoryAssets(func(context.Context, string, bool) bool { return true })
}

func newSmokeChat(t *testing.T, chat history.HistoryChat) *smokeChat {
	t.Helper()
	s := &smokeChat{dir: t.TempDir(), id: kb.ChatID("chat", chat.ID), now: time.Now().UTC().Truncate(time.Second)}
	_, a := s.open(t)
	p, _, err := a.LoadPlan("chat")
	if err != nil {
		t.Fatal(err)
	}
	if err = p.Regenerate([]history.HistoryChat{chat}, s.now); err != nil {
		t.Fatal(err)
	}
	if _, err = p.Approve(s.now); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.Handoff(t.Context(), "chat", "owner", false, p.ApprovedAt(), a.HistoryRevision()); err != nil || !ok {
		t.Fatal("handoff", err)
	}
	s.read = history.KBHistoryRead{Source: "chat", Chat: chat, Need: a.Selection().Need("chat", chat)}
	return s
}

func (s *smokeChat) state(t *testing.T) history.HistoryState {
	t.Helper()
	_, a := s.open(t)
	st, ok, err := a.HistoryState(s.id)
	if err != nil || !ok {
		t.Fatal("read checkpoint", err)
	}
	return st
}

func (s *smokeChat) seed(t *testing.T, st history.HistoryState) {
	t.Helper()
	store, _ := s.open(t)
	if err := store.PutHistoryState(s.id, st); err != nil {
		t.Fatal(err)
	}
}

func (s *smokeChat) checkArchive(t *testing.T, want []int) {
	t.Helper()
	number := regexp.MustCompile(`#(\d+)\.`)
	var got []int
	err := filepath.WalkDir(s.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".md") || filepath.Base(filepath.Dir(path)) != "messages" {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range number.FindAllStringSubmatch(string(b), -1) {
			n, _ := strconv.Atoi(m[1])
			got = append(got, n)
		}
		return nil
	})
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("archive %v want %v: %v", got, want, err)
	}
}

// One approved chat. No references, pages or authorizations outlive run.

type smokeHost struct {
	*pairSource
	chat *smokeChat
	t    *testing.T
}

func (h smokeHost) Location(context.Context) *time.Location { return time.UTC }
func (h smokeHost) HistoryPage(_ context.Context, _ string, q history.HistoryQuery) (history.HistoryPage, error) {
	h.chat.queries = append(h.chat.queries, q.Before)
	page, ok := h.chat.scripts[q.Before]
	if !ok {
		h.t.Fatal("bad query", q)
	}
	return page, nil
}

func (s *smokeChat) run(t *testing.T, disableAt int) {
	t.Helper()
	store, a := s.open(t)
	no := false
	cfg := &history.KBHistory{Enabled: true, Sources: []history.KBHistorySource{{Name: "chat", PageLimit: 10, Profile: "standard", NeedsSearchIndex: &no, QuietPeriodsPerDay: &history.KBRange{}, IntervalSeconds: &history.KBRange{.000001, .000001}}}}
	feed := &pairFeed{name: "chat", limit: 10, searches: s.read.Chat.Kind == "group"}
	h := smokeHost{&pairSource{pairFeed: feed, assets: a, feeds: []*pairFeed{feed}, config: cfg}, s, t}
	if feed.searches {
		cut := a.CutoffFor(s.read.Need.Days)
		cache := &historyAnchorsCache{Source: "chat", Done: true, Since: cut, Years: []historyAnchorYear{{Year: s.now.Year(), Since: cut, Until: s.now, Hits: 1, Done: true}}}
		if err := saveHistoryAnchors(s.dir, "chat", cache, s.now); err != nil {
			t.Fatal(err)
		}
	}
	var disabled time.Time
	prog := interceptProgram{runProgram(t), func(op *engineOp) {
		if op.Op == "commit" {
			if disableAt > 0 && len(s.queries) == disableAt {
				disabled = time.Now()
				cfg.Enabled = false
				return
			}
			s.commits++
		}
	}}
	_, dispatch := New(h)
	err := dispatch(t.Context(), prog, nil)
	if !disabled.IsZero() {
		t.Logf("disabled before publication, returned in %s", time.Since(disabled))
	}
	if disableAt > 0 && !errors.Is(err, history.ErrHistoryNotApproved) || disableAt == 0 && err != nil {
		t.Fatal(err, h.logs)
	}
	if err := store.CloseArchive(); err != nil {
		t.Fatal(err)
	}
}
func TestEngineBridgeSmoke(t *testing.T) {

	for _, interrupt := range []bool{false, true} {
		name := "legacy"
		if interrupt {
			name = "disable_before_publish"
		}
		t.Run(name, func(t *testing.T) {
			s := newSmokeChat(t, history.HistoryChat{ID: "a", Kind: "dm"})
			need := s.read.Need
			st := history.HistoryState{Source: "chat", Plan: &need, State: history.HistoryPaused, Cursor: "old/+==:12"}
			s.seed(t, st)
			start := time.Now().UTC().Add(-54 * time.Hour).Truncate(time.Hour)
			var msgs []history.SourceMessage
			var want []int
			for i := range 30 {
				msgs = append(msgs, history.SourceMessage{ID: fmt.Sprintf("a-%d", i), Position: strconv.Itoa(i), SenderID: "u1", SenderName: "Alice Example",
					Type: "TEXT", Text: fmt.Sprintf("SECRET text a #%d.", i), At: start.Add(time.Duration(i) * time.Hour)})
				want = append(want, i)
			}
			s.scripts = map[string]history.HistoryPage{
				st.Cursor: {Messages: msgs[15:], More: true, Older: "page-B"},
				"page-B":  {Messages: msgs[10:18], More: true, Older: "page-C"},
				"page-C":  {Messages: msgs[:10]},
			}
			queries := []string{st.Cursor, "page-B", "page-C"}
			if interrupt {
				s.run(t, 2)
				saved := s.state(t)
				if saved.Cursor != "page-B" || saved.Read != 15 || saved.Written != 15 || saved.Filter == nil || len(saved.Filter.Ring) != 15 || s.commits != 1 {
					t.Fatalf("lost checkpoint %+v", saved)
				}
				s.checkArchive(t, want[15:])
				queries = []string{st.Cursor, "page-B", "page-B", "page-C"}
			}
			s.run(t, 0)
			before := s.state(t)
			s.run(t, 0)
			got := s.state(t)
			if !reflect.DeepEqual(before, got) || s.commits != 3 || !slices.Equal(s.queries, queries) || got.State != history.HistoryDone || got.Read != 33 || got.Written != 30 {
				t.Fatalf("queries %v commits %d state %+v", s.queries, s.commits, got)
			}
			s.checkArchive(t, want)
			t.Logf("reads=%d written=%d requests=%d commits=%d restart=unchanged", got.Read, got.Written, len(s.queries), s.commits)
		})
	}
	t.Run("undated_first", func(t *testing.T) {
		now := time.Now().UTC()
		y1, y2 := now.Year()-1, now.Year()-2
		tY1 := time.Date(y1, 6, 15, 12, 0, 0, 0, time.UTC)
		tY2 := time.Date(y2, 6, 15, 12, 0, 0, 0, time.UTC)

		pages := map[string]history.HistoryPage{
			"": {
				Messages: []history.SourceMessage{
					{ID: "m-zero", Position: "30", SenderID: "u1", SenderName: "Alice", Type: "TEXT", Text: "undated system note"},
					{ID: "m-y1-new", Position: "31", SenderID: "u1", SenderName: "Alice", Type: "TEXT", Text: "plain y1", At: tY1.Add(time.Hour)},
				},
				More:  true,
				Older: "30",
			},
			"30": {
				Messages: []history.SourceMessage{
					{ID: "m-y1-mine", Position: "20", SenderID: "me", SenderName: "Me", Type: "TEXT", Text: "mine y1 #20.", Mine: true, At: tY1},
				},
				More:  true,
				Older: "20",
			},
			"20": {
				Messages: []history.SourceMessage{
					{ID: "m-y2-mine", Position: "10", SenderID: "me", SenderName: "Me", Type: "TEXT", Text: "mine y2 #10.", Mine: true, At: tY2},
				},
				More: false,
			},
		}

		s := newSmokeChat(t, history.HistoryChat{ID: "g", Name: "Group g", Kind: "group"})
		s.scripts = pages
		need := s.read.Need
		s.seed(t, history.HistoryState{Source: "chat", Mode: history.HistoryAnchorMode, State: history.HistoryRunning, Plan: &need,
			Positions: &history.PositionState{WindowsDone: true, Probed: true, Fallback: []int{y1, y2}}})
		s.run(t, 0)
		if st := s.state(t); st.State != history.HistoryDone {
			t.Fatalf("fallback did not finish: %+v", st)
		}
		s.checkArchive(t, []int{10, 20})
		t.Logf("requests=%d archived=[10 20]", len(s.queries))
	})
	t.Run("empty_page", func(t *testing.T) {
		s := newSmokeChat(t, history.HistoryChat{ID: "a", Kind: "dm"})
		s.scripts = map[string]history.HistoryPage{"": {}}
		s.run(t, 0)
		if got := s.state(t); got.State != history.HistoryDone || got.Read != 0 || got.Written != 0 || s.commits != 1 {
			t.Fatal(got)
		}
		s.checkArchive(t, nil)
	})
}
