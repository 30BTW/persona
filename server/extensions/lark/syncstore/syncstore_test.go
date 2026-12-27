package syncstore

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncrun"
	"github.com/nwverse/persona/server/extensions/lark/syncstore/syncstoretest"
)

// world is what a store holds, as a reader sees it.
type world struct {
	Cursors map[string]map[string]string
	Index   map[string]string // key -> revision, hash and the bindings it came from
	Rows    []string
}

var testBindings = []string{"primary~a", "primary~ab"}

func look(t rapid.TB, s *Store, keys []string) world {
	t.Helper()
	ctx := context.Background()
	w := world{Cursors: map[string]map[string]string{}, Index: map[string]string{}}
	for _, b := range testBindings {
		c, err := s.For(b).Cursors(ctx)
		if err != nil {
			t.Fatal(err)
		}
		w.Cursors[b] = c
	}
	recs, err := s.For(testBindings[0]).Index(ctx, keys)
	if err != nil {
		t.Fatal(err)
	}
	for k, r := range recs {
		w.Index[k] = indexLine(r)
	}
	for _, kind := range []syncrun.Kind{syncrun.Chat, syncrun.Doc} {
		for after := int64(0); ; {
			rows, err := s.OutboxAfter(ctx, kind, after, 2)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				after = r.Seq
				w.Rows = append(w.Rows, fmt.Sprintf("%d %s %s %s", r.Seq, r.Kind, r.CanonicalKey, r.Payload))
			}
			if len(rows) < 2 {
				break
			}
		}
	}
	slices.Sort(w.Rows)
	return w
}

func indexLine(r syncread.IndexRecord) string {
	line := fmt.Sprintf("%d %s", r.Revision, r.BodyHash)
	for _, s := range r.Sources {
		line += " " + s.Binding
	}
	return line
}

func (w world) String() string { b, _ := json.Marshal(w); return string(b) }

func (w world) clone() world {
	out := world{Cursors: map[string]map[string]string{}, Index: maps.Clone(w.Index), Rows: slices.Clone(w.Rows)}
	for b, c := range w.Cursors {
		out.Cursors[b] = maps.Clone(c)
	}
	return out
}

// Whatever runs come, and wherever the process is killed, a run is there whole or not at all. The next process reads the
// one or the other, and goes on. The limits are so small that most runs need the journal.
func TestRunsAreWholeWhereverTheProcessEnds(t *testing.T) {
	journaled, cutShort := 0, 0
	rapid.Check(t, func(t *rapid.T) {
		hub := syncstoretest.New(Collections)
		limit := rapid.IntRange(2, 12).Draw(t, "limit")
		open := func() *Store {
			s := New(hub, func() time.Time { return time.Unix(100, 0) })
			s.mostOps = limit
			return s
		}
		s := open()
		keys := []string{"feishu_doc:a", "feishu_doc:b", "feishu_msg:c", "feishu_msg:d"}
		want := world{Cursors: map[string]map[string]string{testBindings[0]: {}, testBindings[1]: {}}, Index: map[string]string{}}
		type entry struct {
			rev  int64
			from []string
		}
		index, seq := map[string]entry{}, 0
		for step := range rapid.IntRange(1, 6).Draw(t, "steps") {
			b := rapid.SampledFrom(testBindings).Draw(t, "binding")
			next, nextIndex, nextSeq := want.clone(), maps.Clone(index), seq
			if rapid.IntRange(0, 9).Draw(t, "kind") == 0 {
				if err := s.Forget(t.Context(), b); err != nil {
					t.Fatal(err)
				}
				next.Cursors[b] = map[string]string{}
				want = next
				continue
			}
			cursors := map[string]string{}
			for _, res := range rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"drive", "wiki:s", "wiki:s/x", "im:oc"}), 0, 4, rapid.ID[string]).Draw(t, "cursors") {
				// Some take several parts, and get shorter again.
				cursors[res] = strings.Repeat(fmt.Sprint(step%10), rapid.SampledFrom([]int{1, partBytes, 3 * partBytes}).Draw(t, "length"))
				next.Cursors[b][res] = cursors[res]
			}
			var recs []syncread.IndexRecord
			for _, k := range rapid.SliceOfN(rapid.SampledFrom(keys), 0, 5).Draw(t, "index") {
				rev := rapid.Int64Range(1, 4).Draw(t, "revision")
				recs = append(recs, syncread.IndexRecord{Key: k, Kind: "doc", Revision: rev, BodyHash: fmt.Sprint("h", rev), Sources: []syncread.SourceRef{{Channel: "larksync", Binding: b}}})
				e := nextIndex[k]
				if !slices.Contains(e.from, b) {
					e.from = append(slices.Clone(e.from), b)
				}
				e.rev = max(e.rev, rev)
				nextIndex[k] = e
				next.Index[k] = fmt.Sprintf("%d h%d %s", e.rev, e.rev, strings.Join(e.from, " "))
			}
			var rows []syncrun.Row
			for i := range rapid.IntRange(0, 5).Draw(t, "rows") {
				kind := rapid.SampledFrom([]syncrun.Kind{syncrun.Chat, syncrun.Doc}).Draw(t, "row")
				nextSeq++
				rows = append(rows, syncrun.Row{Kind: kind, CanonicalKey: fmt.Sprint("k", i), Payload: syncrun.RowPayload(fmt.Sprintf(`{"n":%d}`, nextSeq))})
				next.Rows = append(next.Rows, fmt.Sprintf(`%d %s k%d {"n":%d}`, nextSeq, kind, i, nextSeq))
			}
			slices.Sort(next.Rows)

			hub.Commits, hub.KillAt, hub.After = 0, rapid.IntRange(0, 8).Draw(t, "kill at"), rapid.Bool().Draw(t, "after it is stored")
			err := s.For(b).Commit(t.Context(), cursors, recs, rows)
			if err == nil && hub.Commits > 1 {
				journaled++
			}
			killed := hub.KillAt > 0 && hub.Commits >= hub.KillAt
			hub.KillAt = 0
			if killed {
				cutShort++
				s = open()
			} else if err != nil {
				t.Fatal(err)
			}
			got := look(t, s, keys)
			switch {
			case got.String() == next.String():
				want, index, seq = next, nextIndex, nextSeq
			case err != nil && got.String() == want.String(): // as if it had never begun
			default:
				t.Fatalf("after %v (killed %v)\n got  %.600s\n want %.600s\n or   %.600s", err, killed, got, next, want)
			}
			if n := len(hub.Colls[journalColl]); n != 0 {
				t.Fatalf("%d journal entries left", n)
			}
		}
		if hub.Most > limit {
			t.Fatalf("a commit of %d operations over the limit of %d", hub.Most, limit)
		}
	})
	if journaled == 0 || cutShort == 0 {
		t.Fatalf("%d journaled runs and %d interruptions: the test does not reach them", journaled, cutShort)
	}
}

// A document larger than a commit's bytes goes through too, and comes back as it went.
func TestLargeRun(t *testing.T) {
	hub := syncstoretest.New(Collections)
	s := New(hub, time.Now)
	s.mostBytes = 200 << 10
	body := strings.Repeat("文档", 150<<10)
	payload, _ := json.Marshal(syncrun.Item{ID: "d", Content: body})
	if err := s.For("b").Commit(t.Context(), map[string]string{"drive": "1"}, nil, []syncrun.Row{{Kind: syncrun.Doc, CanonicalKey: "feishu_doc:d", Payload: payload}}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.OutboxAfter(t.Context(), syncrun.Doc, 0, 10)
	if err != nil || len(rows) != 1 || string(rows[0].Payload) != string(payload) || hub.Commits < 5 {
		t.Fatalf("%d rows, %v, in %d commits", len(rows), err, hub.Commits)
	}
}

// U+0000 is taken out of what is stored, wherever it is, and text that only spells it out stays.
func TestStoredWithoutNUL(t *testing.T) {
	s := New(syncstoretest.New(Collections), time.Now)
	in, _ := json.Marshal(map[string]any{"text": "a\x00b", "said": `\u0000`, "list": []string{"\x00"}, "n": json.Number("12345678901234567890")})
	if err := s.For("b").Commit(t.Context(), nil, []syncread.IndexRecord{{Key: "k", Sources: []syncread.SourceRef{{Entry: "x\x00"}}}},
		[]syncrun.Row{{Kind: syncrun.Chat, Payload: in}}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.OutboxAfter(t.Context(), syncrun.Chat, 0, 1)
	if want := `{"list":[""],"n":12345678901234567890,"said":"\\u0000","text":"ab"}`; err != nil || len(rows) != 1 || string(rows[0].Payload) != want {
		t.Fatalf("%s %v, want %s", rows[0].Payload, err, want)
	}
	if recs, err := s.For("b").Index(t.Context(), []string{"k"}); err != nil || recs["k"].Sources[0].Entry != "x" {
		t.Fatalf("%+v %v", recs, err)
	}
}

func TestPruneKeepsTheSequence(t *testing.T) {
	now := time.Unix(1000, 0)
	s := New(syncstoretest.New(Collections), func() time.Time { return now })
	add := func() {
		t.Helper()
		if err := s.For("b").Commit(t.Context(), nil, nil, []syncrun.Row{{Kind: syncrun.Chat, Payload: syncrun.RowPayload(`{}`)}, {Kind: syncrun.Doc, Payload: syncrun.RowPayload(`{}`)}}); err != nil {
			t.Fatal(err)
		}
	}
	add()
	now = now.Add(time.Hour)
	add()
	if n, err := s.Prune(t.Context(), now); err != nil || n != 2 {
		t.Fatalf("pruned %d, %v", n, err)
	}
	if n, err := s.Prune(t.Context(), now.Add(time.Second)); err != nil || n != 2 {
		t.Fatalf("pruned %d, %v", n, err)
	}
	add()
	if rows, err := s.OutboxAfter(t.Context(), syncrun.Chat, 0, 9); err != nil || len(rows) != 1 || rows[0].Seq != 5 {
		t.Fatalf("%+v %v, want sequence 5", rows, err)
	}
}
