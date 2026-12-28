package historyadapt

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"pgregory.net/rapid"
)

type sourceListHost struct {
	*pageHost
	list    []history.ArchiveSource
	notices int
}

func (h *sourceListHost) Archives(context.Context) ([]history.ArchiveSource, error) {
	return h.list, nil
}

func (h *sourceListHost) Notify(context.Context, string, string) { h.notices++ }

func sourceList(t *testing.T) (*stepFixture, *sourceListHost) {
	t.Helper()
	f := pairedSources(t)
	h := &sourceListHost{pageHost: f.h}
	for _, s := range f.h.config.Sources {
		h.list = append(h.list, history.ArchiveSource{ID: s.Name, History: true, HistoryAnchors: true, HistoryPageLimit: 10})
	}
	f.r = &stepRound{host: h, assets: h.assets, id: "open", revision: h.assets.HistoryRevision(), chats: map[string]*boundChat{}}
	return f, h
}

func TestStepAvailableSources(t *testing.T) {
	for _, failure := range []string{"account", "plan", "search file"} {
		t.Run(failure, func(t *testing.T) {
			f, h := sourceList(t)
			ctx := t.Context()
			first := f.c.id
			progress := f.c.checkpoint().Next
			progress.Read, progress.Cursor = 17, "older"
			if err := h.assets.PutHistoryState(first, progress); err != nil {
				t.Fatal(err)
			}
			before, exists, err := h.assets.HistoryState(first)
			if err != nil || !exists {
				t.Fatal("missing initial checkpoint", err)
			}
			if failure != "account" {
				name := "plan-private-source.json"
				if failure == "search file" {
					name = "anchors-private-source.json"
				}
				if err := os.WriteFile(filepath.Join(f.store.Dir, "history", name), []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err = f.r.offerSources(ctx, func(_ context.Context, id string) (string, func(func() error) error, error) {
				if failure == "account" && id == h.list[0].ID {
					return "", nil, errors.New("signed out")
				}
				return f.owner, f.bind(), nil
			})
			if err != nil || len(f.r.sources) != 1 || len(f.r.chats) != 1 || h.logs != 1 || h.notices != 0 {
				t.Fatalf("sources=%d chats=%d logs=%d notices=%d err=%v", len(f.r.sources), len(f.r.chats), h.logs, h.notices, err)
			}
			f.c = f.r.sources[0].chats[0]
			if f.c.read.Source != h.list[1].ID {
				t.Fatal("wrong source")
			}
			h.answer = history.HistoryPage{Messages: []history.SourceMessage{{ID: "second", Text: "kept", At: f.now, Mine: true}}}
			op := f.issue(t)
			op.Finish = true
			if err := f.send(ctx, op); err != nil {
				t.Fatal(err)
			}
			saved, found, err := h.assets.HistoryState(f.c.id)
			if err != nil || !found || saved.State != history.HistoryDone || saved.Written != 1 {
				t.Fatal("active chat did not finish", saved, err)
			}
			after, found, err := h.assets.HistoryState(first)
			if err != nil || !found || !reflect.DeepEqual(before, after) {
				t.Fatal("advanced skipped source", after, err)
			}
		})
	}
}

func TestStepNoAvailableSource(t *testing.T) {
	f, h := sourceList(t)
	err := f.r.offerSources(t.Context(), func(context.Context, string) (string, func(func() error) error, error) {
		return "", nil, errors.New("signed out")
	})
	if err == nil || len(f.r.sources) != 0 || h.logs != 2 || h.notices != 1 {
		t.Fatalf("logs=%d notices=%d err=%v", h.logs, h.notices, err)
	}
}

func TestStepSourceSelectionUnavailable(t *testing.T) {
	f, h := sourceList(t)
	f.r.assets = newPageHost(f.store, h.config, func() *kb.Selection { s := kb.KeepEverything(); return &s }).assets
	calls := 0
	err := f.r.offerSources(t.Context(), func(context.Context, string) (string, func(func() error) error, error) {
		calls++
		return f.owner, f.bind(), nil
	})
	if err == nil || calls > 1 || len(f.r.sources) > 0 || h.notices != 1 {
		t.Fatalf("selection error was not global, calls=%d notices=%d err=%v", calls, h.notices, err)
	}
}

func TestStepReviewAvailableSources(t *testing.T) {
	for _, failure := range []string{"account", "plan", "fence"} {
		t.Run(failure, func(t *testing.T) {
			f, h := sourceList(t)
			if failure == "plan" {
				if err := os.WriteFile(filepath.Join(f.store.Dir, "history", "plan-private-source.json"), []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			h.list[1].Media = true // second source needs a new disclosure
			bind := func(_ context.Context, id string) (string, func(func() error) error, error) {
				if id == h.list[0].ID {
					if failure == "fence" {
						return f.owner, func(func() error) error { return errors.New("retired") }, nil
					}
					return "", nil, errors.New("signed out")
				}
				return f.owner, f.bind(), nil
			}
			var s stepReview
			tools := &ownerTools{}
			text, err := s.review(t.Context(), h, tools, "kb_history_plan", nil, bind)
			if err != nil || !strings.HasPrefix(text, "owner action\n") || !strings.Contains(text, h.list[0].ID) || !strings.Contains(text, i18n.T("en", "assistant-kb_history.step_review")) || len(s.shown) != 1 || s.shown[h.list[1].ID].owner != f.owner {
				t.Fatalf("lost plan, source warning or handoff prompt: %q, %v", text, err)
			}
			text, err = s.review(t.Context(), h, tools, "kb_history_resume", json.RawMessage(`{"source":"private-source"}`), bind)
			if err != nil || text != i18n.T("en", "assistant-kb_history.step_access") || tools.resumes != 0 {
				t.Fatal("resumed unavailable source", text, err)
			}
		})
	}
}

func TestStepSourceSubset(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		f, h := sourceList(t)
		available := map[string]bool{}
		var want []string
		for _, s := range h.list {
			if rapid.Bool().Draw(rt, s.ID) {
				available[s.ID] = true
				want = append(want, s.ID)
			}
		}
		err := f.r.offerSources(t.Context(), func(_ context.Context, id string) (string, func(func() error) error, error) {
			if !available[id] {
				return "", nil, errors.New("signed out")
			}
			return f.owner, f.bind(), nil
		})
		var got []string
		for _, s := range f.r.sources {
			got = append(got, s.config.Name)
		}
		if (err != nil) != (len(want) == 0) || (h.notices == 1) != (len(want) == 0) || !reflect.DeepEqual(got, want) || len(f.r.chats) != len(want) {
			rt.Fatal("wrong set of authorized sources", got, want, h.notices, err)
		}
	})
}
