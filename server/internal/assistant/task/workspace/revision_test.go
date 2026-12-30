package workspace

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/projection"
	todoproj "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type stubRevisionStore struct {
	ver string
	err error
}

func (s stubRevisionStore) TodoListSourceVersion(context.Context) (string, error) {
	return s.ver, s.err
}

func TestBoardRevisionDigestDeterminismAndSensitivity(t *testing.T) {
	ctxEn := i18n.With(context.Background(), i18n.En)
	ctxZh := i18n.With(context.Background(), i18n.ZhHans)
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	labels := map[string]string{"dir1": "Alpha"}

	makeSrc := func(ver string, err error, scoped bool, rows, cats, gen, moves uint64) todolist.Source {
		return todolist.NewSource(stubRevisionStore{ver: ver, err: err}, scoped, func() time.Time { return now }, func() todolist.Version {
			return todolist.NewVersion(rows, cats, gen, "")
		}).WithTaskChanges(0, moves)
	}

	fpA := [32]byte{1}
	fpB := [32]byte{2}
	fpBReordered := [32]byte{3}
	base, err := BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 1, 2, 3, 4), "inst-1", now, time.UTC, "p1", labels, nil, [][32]byte{fpA, fpB})
	if err != nil || base == "" {
		t.Fatalf("base digest = (%q, %v)", base, err)
	}
	again, err := BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 1, 2, 3, 4), "inst-1", now, time.UTC, "p1", labels, nil, [][32]byte{fpB, fpA})
	if err != nil || again != base {
		t.Fatalf("repeat digest with permuted taskFPs = %q, want %q", again, base)
	}
	// Run move counters alone must not bust the settled board validator once settled views and task fingerprints match.
	moved, err := BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 1, 2, 3, 9), "inst-1", now, time.UTC, "p1", labels, nil, [][32]byte{fpA, fpB})
	if err != nil || moved != base {
		t.Fatalf("moves-only digest = (%q, %v), want %q", moved, err, base)
	}
	scoped, err := BoardRevisionDigest(ctxEn, makeSrc("10", nil, true, 1, 2, 3, 4), "inst-1", now, time.UTC, "p1", labels, nil, [][32]byte{fpA, fpB})
	if err != nil || scoped != "" {
		t.Fatalf("scoped digest = (%q, %v), want empty", scoped, err)
	}

	cases := []struct {
		name string
		call func() (string, error)
	}{
		{"store_version", func() (string, error) {
			return BoardRevisionDigest(ctxEn, makeSrc("11", nil, false, 1, 2, 3, 4), "inst-1", now, time.UTC, "p1", labels, nil, [][32]byte{fpA, fpB})
		}},
		{"rows", func() (string, error) {
			return BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 2, 2, 3, 4), "inst-1", now, time.UTC, "p1", labels, nil, [][32]byte{fpA, fpB})
		}},
		{"categories", func() (string, error) {
			return BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 1, 9, 3, 4), "inst-1", now, time.UTC, "p1", labels, nil, [][32]byte{fpA, fpB})
		}},
		{"gen", func() (string, error) {
			return BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 1, 2, 9, 4), "inst-1", now, time.UTC, "p1", labels, nil, [][32]byte{fpA, fpB})
		}},
		{"day", func() (string, error) {
			return BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 1, 2, 3, 4), "inst-1", now.Add(24*time.Hour), time.UTC, "p1", labels, nil, [][32]byte{fpA, fpB})
		}},
		{"lang", func() (string, error) {
			return BoardRevisionDigest(ctxZh, makeSrc("10", nil, false, 1, 2, 3, 4), "inst-1", now, time.UTC, "p1", labels, nil, [][32]byte{fpA, fpB})
		}},
		{"prefs", func() (string, error) {
			return BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 1, 2, 3, 4), "inst-1", now, time.UTC, "p2", labels, nil, [][32]byte{fpA, fpB})
		}},
		{"labels", func() (string, error) {
			return BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 1, 2, 3, 4), "inst-1", now, time.UTC, "p1", map[string]string{"dir1": "Beta"}, nil, [][32]byte{fpA, fpB})
		}},
		{"views", func() (string, error) {
			var views todoproj.RevisionViews
			views.Add("t1", todoproj.HistoryClass("h1"))
			return BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 1, 2, 3, 4), "inst-1", now, time.UTC, "p1", labels, views, [][32]byte{fpA, fpB})
		}},
		{"task_fingerprints_rank_wait_change", func() (string, error) {
			return BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 1, 2, 3, 4), "inst-1", now, time.UTC, "p1", labels, nil, [][32]byte{fpA, fpBReordered})
		}},
	}
	for _, tc := range cases {
		got, err := tc.call()
		if err != nil {
			t.Fatalf("%s: unexpected err: %v", tc.name, err)
		}
		if got == base {
			t.Errorf("%s did not change digest %q", tc.name, base)
		}
	}

	if _, err := BoardRevisionDigest(ctxEn, makeSrc("", errors.New("boom"), false, 1, 2, 3, 4), "inst-1", now, time.UTC, "p1", labels, nil, nil); err == nil {
		t.Fatal("expected store error to propagate")
	}
}

func TestBoardRevisionDigestDetectsWaitingWakeAtReorder(t *testing.T) {
	ctx := i18n.With(context.Background(), i18n.En)
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	src := todolist.NewSource(stubRevisionStore{ver: "10"}, false, func() time.Time { return now }, func() todolist.Version {
		return todolist.NewVersion(1, 2, 3, "")
	})

	// Two waiting rows keep identical RevisionViews (ClassOf omits Rank/WakeAt) when their WakeAt order swaps.
	var views todoproj.RevisionViews
	views.Add("t1", todoproj.ClassOf(assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWaiting, Section: assistantwire.TodoListSectionWaiting, Rank: 1}))
	views.Add("t2", todoproj.ClassOf(assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWaiting, Section: assistantwire.TodoListSectionWaiting, Rank: 2}))

	t1Before := projection.Fingerprint(assistantwire.TaskSummary{
		ID:    "t1",
		Phase: assistantwire.CoreTaskPhaseWaiting,
		Wait:  &assistantwire.CoreTaskWait{Kind: assistantwire.TaskWaitKindExternal, WakeAt: now.Add(10 * time.Minute)},
	})
	t2Before := projection.Fingerprint(assistantwire.TaskSummary{
		ID:    "t2",
		Phase: assistantwire.CoreTaskPhaseWaiting,
		Wait:  &assistantwire.CoreTaskWait{Kind: assistantwire.TaskWaitKindExternal, WakeAt: now.Add(20 * time.Minute)},
	})
	before, err := BoardRevisionDigest(ctx, src, "inst-1", now, time.UTC, "p1", nil, views, [][32]byte{t1Before, t2Before})
	if err != nil || before == "" {
		t.Fatalf("before digest = (%q, %v)", before, err)
	}

	// Swap WakeAt timestamps on the two waiting rows while RevisionViews and version counters stay unchanged.
	t1After := projection.Fingerprint(assistantwire.TaskSummary{
		ID:    "t1",
		Phase: assistantwire.CoreTaskPhaseWaiting,
		Wait:  &assistantwire.CoreTaskWait{Kind: assistantwire.TaskWaitKindExternal, WakeAt: now.Add(30 * time.Minute)},
	})
	t2After := projection.Fingerprint(assistantwire.TaskSummary{
		ID:    "t2",
		Phase: assistantwire.CoreTaskPhaseWaiting,
		Wait:  &assistantwire.CoreTaskWait{Kind: assistantwire.TaskWaitKindExternal, WakeAt: now.Add(5 * time.Minute)},
	})
	after, err := BoardRevisionDigest(ctx, src, "inst-1", now, time.UTC, "p1", nil, views, [][32]byte{t1After, t2After})
	if err != nil || after == "" {
		t.Fatalf("after digest = (%q, %v)", after, err)
	}
	if after == before {
		t.Fatalf("BoardRevisionDigest stayed %q after waiting rows swapped WakeAt order", after)
	}
}
