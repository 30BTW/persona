package workspace

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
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

	base, err := BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 1, 2, 3, 4), "inst-1", now, time.UTC, "p1", labels, nil)
	if err != nil || base == "" {
		t.Fatalf("base digest = (%q, %v)", base, err)
	}
	again, err := BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 1, 2, 3, 4), "inst-1", now, time.UTC, "p1", labels, nil)
	if err != nil || again != base {
		t.Fatalf("repeat digest = %q, want %q", again, base)
	}
	// Run move counters alone must not bust the settled board validator once settled views match.
	moved, err := BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 1, 2, 3, 9), "inst-1", now, time.UTC, "p1", labels, nil)
	if err != nil || moved != base {
		t.Fatalf("moves-only digest = (%q, %v), want %q", moved, err, base)
	}
	scoped, err := BoardRevisionDigest(ctxEn, makeSrc("10", nil, true, 1, 2, 3, 4), "inst-1", now, time.UTC, "p1", labels, nil)
	if err != nil || scoped != "" {
		t.Fatalf("scoped digest = (%q, %v), want empty", scoped, err)
	}

	cases := []struct {
		name string
		call func() (string, error)
	}{
		{"store_version", func() (string, error) {
			return BoardRevisionDigest(ctxEn, makeSrc("11", nil, false, 1, 2, 3, 4), "inst-1", now, time.UTC, "p1", labels, nil)
		}},
		{"rows", func() (string, error) {
			return BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 2, 2, 3, 4), "inst-1", now, time.UTC, "p1", labels, nil)
		}},
		{"categories", func() (string, error) {
			return BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 1, 9, 3, 4), "inst-1", now, time.UTC, "p1", labels, nil)
		}},
		{"gen", func() (string, error) {
			return BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 1, 2, 9, 4), "inst-1", now, time.UTC, "p1", labels, nil)
		}},
		{"day", func() (string, error) {
			return BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 1, 2, 3, 4), "inst-1", now.Add(24*time.Hour), time.UTC, "p1", labels, nil)
		}},
		{"lang", func() (string, error) {
			return BoardRevisionDigest(ctxZh, makeSrc("10", nil, false, 1, 2, 3, 4), "inst-1", now, time.UTC, "p1", labels, nil)
		}},
		{"prefs", func() (string, error) {
			return BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 1, 2, 3, 4), "inst-1", now, time.UTC, "p2", labels, nil)
		}},
		{"labels", func() (string, error) {
			return BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 1, 2, 3, 4), "inst-1", now, time.UTC, "p1", map[string]string{"dir1": "Beta"}, nil)
		}},
		{"views", func() (string, error) {
			var views projection.RevisionViews
			views.Add("t1", projection.HistoryClass("h1"))
			return BoardRevisionDigest(ctxEn, makeSrc("10", nil, false, 1, 2, 3, 4), "inst-1", now, time.UTC, "p1", labels, views)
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

	if _, err := BoardRevisionDigest(ctxEn, makeSrc("", errors.New("boom"), false, 1, 2, 3, 4), "inst-1", now, time.UTC, "p1", labels, nil); err == nil {
		t.Fatal("expected store error to propagate")
	}
}
