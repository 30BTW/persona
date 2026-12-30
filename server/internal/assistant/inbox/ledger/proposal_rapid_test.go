package ledger

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
)

// handIn is a proposal on its way: the look at the item it was judged by, and how often the item had moved by then.
type handIn struct {
	v     *Viewed
	moves int
	text  string
}

// A proposal is kept only while the item is as it was judged, however looks, moves, failed saves and repeated hand-ins
// interleave. One that is refused or cannot be stored leaves the item and its row as they were; when the item moved while
// the failing save was out, both the move and the proposal stay on it, for the move's own save.
func TestRapidTakeKeepsOnlyWhatWasJudged(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		it := processedItem()
		b, _, st := loaded(t, it)
		b.Save(t.Context(), b.refs([]*item{it}))
		moves, texts := 0, 0
		var out []*handIn
		row := func() string {
			st.mu.Lock()
			defer st.mu.Unlock()
			return string(st.rows[it.ID])
		}
		move := func(kind string) {
			moves++
			b.change(func() {
				switch kind {
				case "message":
					it.Last, it.Context = fmt.Sprint(moves), fmt.Sprintf("Message %d", moves)
				case "instruction":
					words := fmt.Sprintf("Say %d instead", moves)
					b.instructLocked(it, Response{text: &words}, time.Now())
				case "folder":
					it.Folder = fmt.Sprintf("folder-%d", moves)
				}
			})
		}
		kind := rapid.SampledFrom([]string{"message", "instruction", "folder"})
		rt.Repeat(map[string]func(*rapid.T){
			"look": func(rt *rapid.T) {
				v, _, err := b.ViewFor(it.ID, "s", false)
				if err != nil {
					rt.Fatal(err)
				}
				texts++
				out = append(out, &handIn{v: v, moves: moves, text: fmt.Sprintf("Answer %d.", texts)})
			},
			"move": func(rt *rapid.T) { move(kind.Draw(rt, "kind")) },
			"take": func(rt *rapid.T) { // any hand-in, one that was taken or refused before included
				if len(out) == 0 {
					rt.Skip("nothing is handed in")
				}
				p := rapid.SampledFrom(out).Draw(rt, "hand-in")
				save := rapid.SampledFrom([]string{"stored", "fails", "fails while the item moves"}).Draw(rt, "save")
				during := ""
				st.put = func(context.Context, string, []byte) error {
					switch save {
					case "stored":
						return nil
					case "fails while the item moves":
						during = kind.Draw(rt, "kind during the save")
						move(during)
					}
					return errDown
				}
				judged, before, stored := p.moves == moves, b.state(it), row()
				done, err := p.v.Take(t.Context(), reply(p.text), time.Now())
				st.put = nil
				after, kept := b.state(it), it.Suggestion != nil && it.Suggestion.Text == p.text
				switch {
				case !judged:
					if !errors.Is(err, ErrViewMoved) || done != nil || after != before || row() != stored {
						rt.Fatalf("%q was judged before the item moved: %v\nbefore %s\nafter  %s", p.text, err, before, after)
					}
				case save == "stored":
					if moves++; err != nil || !kept || !strings.Contains(row(), p.text) {
						rt.Fatalf("%q is not kept: %v\n%s", p.text, err, row())
					}
				case during != "":
					if !kept || after == before || row() != stored {
						rt.Fatalf("a failed save took %q off an item that moved on: %v\n%s", p.text, err, after)
					}
					moves++
				default:
					if !errors.Is(err, ErrNotPersisted) || after != before || row() != stored {
						rt.Fatalf("%q could not be stored: %v\nbefore %s\nafter  %s", p.text, err, before, after)
					}
				}
			},
			"": func(rt *rapid.T) {
				if g := record.CurrentSuggestion(it); g != nil && g.Version != it.SuggestSeq {
					rt.Fatalf("the item shows version %d of %d", g.Version, it.SuggestSeq)
				}
			},
		})
	})
}
