package histguard

import (
	"errors"
	"testing"
)

func TestLogicalPageLimit(t *testing.T) {
	cases := []struct {
		name       string
		hasThrough bool
		hasAfter   bool
		turns      int
		limit      int
		want       int
	}{
		{"through wins", true, true, 5, 20, 1000},
		{"after wins over turns", false, true, 5, 20, 500},
		{"turns cap", false, false, 3, 20, 2000},
		{"explicit valid limit", false, false, 0, 120, 120},
		{"default when zero", false, false, 0, 0, 80},
		{"default when oversized", false, false, 0, 999, 80},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := LogicalPageLimit(tc.hasThrough, tc.hasAfter, tc.turns, tc.limit); got != tc.want {
				t.Fatalf("LogicalPageLimit = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestPageWindow(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	t.Run("newest full tail", func(t *testing.T) {
		from, through, newest, ok := PageWindow(10, nil, nil, nil, nil)
		if !ok || !newest || from != 0 || through != 10 {
			t.Fatalf("got (%d,%d,%v,%v), want (0,10,true,true)", from, through, newest, ok)
		}
	})
	t.Run("before clamps through", func(t *testing.T) {
		from, through, newest, ok := PageWindow(10, nil, nil, nil, intPtr(6))
		if !ok || !newest || from != 0 || through != 5 {
			t.Fatalf("got (%d,%d,%v,%v), want (0,5,true,true)", from, through, newest, ok)
		}
	})
	t.Run("after forward window", func(t *testing.T) {
		from, through, newest, ok := PageWindow(10, intPtr(4), nil, nil, nil)
		if !ok || newest || from != 4 || through != 10 {
			t.Fatalf("got (%d,%d,%v,%v), want (4,10,false,true)", from, through, newest, ok)
		}
	})
	t.Run("through overrides after and before clamps", func(t *testing.T) {
		from, through, newest, ok := PageWindow(20, intPtr(1), intPtr(3), intPtr(12), intPtr(9))
		if !ok || newest || from != 2 || through != 8 {
			t.Fatalf("got (%d,%d,%v,%v), want (2,8,false,true)", from, through, newest, ok)
		}
	})
	t.Run("empty inverted range returns ok=false", func(t *testing.T) {
		if _, _, _, ok := PageWindow(10, intPtr(12), nil, nil, nil); ok {
			t.Fatal("expected ok=false when through < from")
		}
	})
}

func TestNormalizeBackwardToSeq(t *testing.T) {
	if got := NormalizeBackwardToSeq(5, 10, true, true); got != 9 {
		t.Fatalf("got %d, want 9", got)
	}
	if got := NormalizeBackwardToSeq(5, 10, false, true); got != 5 {
		t.Fatalf("explicit to_seq must not be overwritten: got %d", got)
	}
	if got := NormalizeBackwardToSeq(5, 10, true, false); got != 5 {
		t.Fatalf("non-inner active segment must keep to_seq: got %d", got)
	}
	if got := NormalizeBackwardToSeq(9, 10, true, true); got != 9 {
		t.Fatalf("already adjacent to_seq changed: got %d", got)
	}
}

func TestBackwardPageStep(t *testing.T) {
	t.Run("turns read continues backward within segment when supervision items yield zero prompts", func(t *testing.T) {
		next, cont, moreOlder, stop := BackwardPageStep(4, 2000, 2, func() int { return 0 }, 0, 11, 7, true, 6, true)
		if !cont || next != 7 || moreOlder || stop {
			t.Fatalf("got next=%d cont=%v moreOlder=%v stop=%v, want 7 true false false", next, cont, moreOlder, stop)
		}
	})

	t.Run("turns read stops once prompt budget reached and preserves moreOlder from older segments", func(t *testing.T) {
		next, cont, moreOlder, stop := BackwardPageStep(8, 2000, 2, func() int { return 2 }, 1, 7, 1, false, 0, true)
		if cont || next != 0 || !moreOlder || !stop {
			t.Fatalf("got next=%d cont=%v moreOlder=%v stop=%v, want 0 false true true", next, cont, moreOlder, stop)
		}
	})

	t.Run("exhausted segment advances to older segment without stopping", func(t *testing.T) {
		next, cont, moreOlder, stop := BackwardPageStep(2, 2000, 2, func() int { return 1 }, 0, 0, 1, false, 0, true)
		if cont || next != 0 || moreOlder || stop {
			t.Fatalf("got next=%d cont=%v moreOlder=%v stop=%v, want 0 false false false", next, cont, moreOlder, stop)
		}
	})

	t.Run("limit read never skips unread segment items into older segment", func(t *testing.T) {
		next, cont, moreOlder, stop := BackwardPageStep(2, 80, 0, nil, 0, 11, 9, true, 8, true)
		if cont || next != 0 || !moreOlder || !stop {
			t.Fatalf("got next=%d cont=%v moreOlder=%v stop=%v, want 0 false true true", next, cont, moreOlder, stop)
		}
	})

	t.Run("turns read stops with has_more at MaxSegmentBackwardPages cap", func(t *testing.T) {
		next, cont, moreOlder, stop := BackwardPageStep(16, 2000, 2, func() int { return 0 }, MaxSegmentBackwardPages-1, 20, 15, true, 14, true)
		if cont || next != 0 || !moreOlder || !stop {
			t.Fatalf("got next=%d cont=%v moreOlder=%v stop=%v, want 0 false true true", next, cont, moreOlder, stop)
		}
	})

	t.Run("non-decreasing firstItemSeq prevents infinite inner loop", func(t *testing.T) {
		next, cont, moreOlder, stop := BackwardPageStep(4, 2000, 2, func() int { return 0 }, 1, 7, 7, true, 6, false)
		if cont || next != 0 || !moreOlder || !stop {
			t.Fatalf("got next=%d cont=%v moreOlder=%v stop=%v, want 0 false true true", next, cont, moreOlder, stop)
		}
	})

	t.Run("hitting item limit stops and reports moreOlder when segment or older segments remain", func(t *testing.T) {
		next, cont, moreOlder, stop := BackwardPageStep(80, 80, 0, nil, 0, 0, 1, false, 0, true)
		if cont || next != 0 || !moreOlder || !stop {
			t.Fatalf("got next=%d cont=%v moreOlder=%v stop=%v, want 0 false true true", next, cont, moreOlder, stop)
		}
		_, cont, moreOlder, stop = BackwardPageStep(80, 80, 0, nil, 0, 0, 1, false, 0, false)
		if cont || moreOlder || !stop {
			t.Fatalf("got cont=%v moreOlder=%v stop=%v, want false false true", cont, moreOlder, stop)
		}
	})
}

func TestPersistWithRetry(t *testing.T) {
	errChanged := errors.New("changed")
	errUnavail := errors.New("unavailable")
	errDB := errors.New("db down")
	isChanged := func(err error) bool { return errors.Is(err, errChanged) }
	isUnavail := func(err error) bool { return errors.Is(err, errUnavail) }

	t.Run("same generation newer tail is a no-op", func(t *testing.T) {
		calls := 0
		rotated := 0
		err := PersistWithRetry("prev", "h1", true, 100,
			func(string, int64) error {
				calls++
				return errChanged
			},
			func() (string, string, int64, bool) { return "latest", "h1", 200, true },
			isChanged, isUnavail,
			func() { rotated++ },
		)
		if err != nil || calls != 1 || rotated != 0 {
			t.Fatalf("got err=%v calls=%d rotated=%d, want nil 1 0", err, calls, rotated)
		}
	})

	t.Run("same generation non-tail retries once with max revision", func(t *testing.T) {
		var revs []int64
		var prevs []string
		err := PersistWithRetry("prev", "h1", false, 100,
			func(prev string, rev int64) error {
				prevs = append(prevs, prev)
				revs = append(revs, rev)
				if len(revs) == 1 {
					return errChanged
				}
				return nil
			},
			func() (string, string, int64, bool) { return "latest", "h1", 200, true },
			isChanged, isUnavail, nil,
		)
		if err != nil || len(revs) != 2 || revs[1] != 200 || prevs[1] != "latest" {
			t.Fatalf("got err=%v prevs=%v revs=%v, want nil [prev latest] [100 200]", err, prevs, revs)
		}
	})

	t.Run("same generation retry surfacing real error returns it", func(t *testing.T) {
		calls := 0
		err := PersistWithRetry("prev", "h1", false, 100,
			func(string, int64) error {
				calls++
				if calls == 1 {
					return errChanged
				}
				return errDB
			},
			func() (string, string, int64, bool) { return "latest", "h1", 200, true },
			isChanged, isUnavail, nil,
		)
		if !errors.Is(err, errDB) || calls != 2 {
			t.Fatalf("got err=%v calls=%d, want errDB 2", err, calls)
		}
	})

	t.Run("different generation marks dirty and wakes sync without error", func(t *testing.T) {
		calls := 0
		rotated := 0
		err := PersistWithRetry("prev", "h2", true, 150,
			func(string, int64) error {
				calls++
				return errChanged
			},
			func() (string, string, int64, bool) { return "latest", "h1", 100, true },
			isChanged, isUnavail,
			func() { rotated++ },
		)
		if err != nil || calls != 1 || rotated != 1 {
			t.Fatalf("got err=%v calls=%d rotated=%d, want nil 1 1", err, calls, rotated)
		}
	})

	t.Run("unavailable generation passes through without reloading", func(t *testing.T) {
		reloads := 0
		err := PersistWithRetry("prev", "", true, 100,
			func(string, int64) error { return errUnavail },
			func() (string, string, int64, bool) { reloads++; return "", "", 0, false },
			isChanged, isUnavail, nil,
		)
		if !errors.Is(err, errUnavail) || reloads != 0 {
			t.Fatalf("got err=%v reloads=%d, want errUnavail 0", err, reloads)
		}
	})
}
