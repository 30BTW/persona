package logread

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// windowRows is a stored conversation of lines source lines: every blocks-th line has three blocks, and every
// prompts-th line opens with a page prompt (none when prompts is 0).
func windowRows(lines, blocks, prompts int) []logwire.Item {
	var out []logwire.Item
	for seq := 1; seq <= lines; seq++ {
		count := 1
		if seq%blocks == 0 {
			count = 3
		}
		for b := range count {
			it := proto.Item{ID: fmt.Sprintf("%d#%d", seq, b), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: "step"}
			if prompts > 0 && seq%prompts == 1%prompts && b == 0 {
				it.Role, it.Text = "user", "question"
			}
			out = append(out, logwire.Item{Item: it, Complete: true})
		}
	}
	return out
}

// lineReader answers a batch as the database does: at least n rows from one end, widened to whole lines.
func lineReader(rows []logwire.Item, newest bool, read *int) func(after, through, n int) ([]logwire.Item, error) {
	return func(after, through, n int) ([]logwire.Item, error) {
		var in []logwire.Item
		for _, row := range rows {
			if row.Item.Seq > after && row.Item.Seq <= through {
				in = append(in, row)
			}
		}
		if len(in) > n {
			if newest {
				start := len(in) - n
				for start > 0 && in[start].Item.Seq == in[start-1].Item.Seq {
					start--
				}
				in = in[start:]
			} else {
				end := n
				for end < len(in) && in[end].Item.Seq == in[end-1].Item.Seq {
					end++
				}
				in = in[:end]
			}
		}
		*read += len(in)
		return slices.Clone(in), nil
	}
}

func TestReadBatchesReturnsTheRowsOneReadWould(t *testing.T) {
	rows := windowRows(900, 7, 40)
	for _, newest := range []bool{false, true} {
		for _, limit := range []int{1, 63, 64, 65, 255, 256, 257, 400, 512, 2000} {
			for _, bounds := range [][2]int{{0, 900}, {100, 101}, {17, 640}, {900, 900}, {300, 556}} {
				var once, read int
				want, _ := lineReader(rows, newest, &once)(bounds[0], bounds[1], limit)
				got, err := ReadBatches(t.Context(), bounds[0], bounds[1], limit, newest, lineReader(rows, newest, &read))
				if err != nil || len(got) != len(want) || len(got) > 0 && !reflect.DeepEqual(got, want) {
					t.Fatalf("newest=%v limit=%d bounds=%v: %d rows, want %d (%v)", newest, limit, bounds, len(got), len(want), err)
				}
				if read != once {
					t.Fatalf("newest=%v limit=%d bounds=%v: read %d rows for %d", newest, limit, bounds, read, once)
				}
			}
		}
	}
}

// turnCut is the reader's own cut: from the start of the line of the turns-th prompt from the end, and whether an
// older row was loaded before it.
func turnCut(rows []logwire.Item, turns int) (window []logwire.Item, older bool) {
	start, seen := len(rows), 0
	for start > 0 && seen < turns {
		start--
		if transcript.IsPagePrompt(rows[start].Item) {
			seen++
		}
	}
	for start > 0 && rows[start].Item.Seq == rows[start-1].Item.Seq {
		start--
	}
	return rows[start:], start > 0
}

func TestTurnWindowKeepsTheReadersCut(t *testing.T) {
	for _, shape := range []struct{ lines, blocks, prompts int }{
		{400, 7, 40}, {400, 3, 1}, {400, 1000, 64}, {400, 1000, 65}, {400, 1000, 63}, {400, 3, 300}, {400, 5, 0}, {64, 1000, 64}, {3, 1, 2}, {0, 1, 1},
	} {
		rows := windowRows(shape.lines, shape.blocks, shape.prompts)
		for _, turns := range []int{1, 2, 10} {
			for through := shape.lines; through > shape.lines-70 && through >= 0; through-- {
				for _, limit := range []int{100, 2000} {
					var all, read int
					full, err := ReadBatches(t.Context(), 0, through, limit, true, lineReader(rows, true, &all))
					if err != nil {
						t.Fatal(err)
					}
					bounded, err := ReadBatches(WithTurnWindow(t.Context(), turns), 0, through, limit, true, lineReader(rows, true, &read))
					if err != nil {
						t.Fatal(err)
					}
					want, wantOlder := turnCut(full, turns)
					got, older := turnCut(bounded, turns)
					if older != wantOlder || len(got) != len(want) || len(got) > 0 && !reflect.DeepEqual(got, want) {
						t.Fatalf("%+v turns=%d through=%d limit=%d: cut %d rows (older %v), want %d (older %v)",
							shape, turns, through, limit, len(got), older, len(want), wantOlder)
					}
					if read > all {
						t.Fatalf("%+v turns=%d through=%d limit=%d: read %d rows, the full window is %d", shape, turns, through, limit, read, all)
					}
				}
			}
		}
	}
}

// A turn read costs what its turns hold, however long the conversation behind them is.
func TestTurnWindowDoesNotReadTheHistoryBehindIt(t *testing.T) {
	for _, lines := range []int{1000, 10000} {
		rows, read := windowRows(lines, 7, 40), 0
		if _, err := ReadBatches(WithTurnWindow(t.Context(), 1), 0, lines, 10000, true, lineReader(rows, true, &read)); err != nil {
			t.Fatal(err)
		}
		if read > 70 {
			t.Fatalf("the last turn of %d lines read %d rows", lines, read)
		}
	}
	// A forward read has no last turns: the hint leaves it whole.
	rows, read := windowRows(1000, 1000, 40), 0
	got, err := ReadBatches(WithTurnWindow(t.Context(), 1), 0, 1000, 500, false, lineReader(rows, false, &read))
	if err != nil || len(got) != 500 {
		t.Fatalf("forward read of 500 rows = %d, %v", len(got), err)
	}
}

func TestReadBatchesStopsAtAnErrorAndAtACancel(t *testing.T) {
	rows, failed := windowRows(900, 7, 0), errors.New("changed between batches")
	read, batches := 0, 0
	next := lineReader(rows, true, &read)
	got, err := ReadBatches(WithTurnWindow(t.Context(), 1), 0, 900, 2000, true, func(after, through, n int) ([]logwire.Item, error) {
		if batches++; batches == 3 {
			return nil, failed
		}
		return next(after, through, n)
	})
	if !errors.Is(err, failed) || got != nil || batches != 3 {
		t.Fatalf("%d rows after %d batches, %v; want only the error of the third", len(got), batches, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	if _, err := ReadBatches(ctx, 0, 900, 2000, true, func(after, through, n int) ([]logwire.Item, error) {
		cancel()
		return next(after, through, n)
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("a read cancelled between batches answered %v", err)
	}
}
