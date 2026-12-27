package kb

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type searchPurgeStore struct{ raw json.RawMessage }

func (s *searchPurgeStore) Setting(_ context.Context, _ string, out any) (bool, error) {
	if s.raw == nil {
		return false, nil
	}
	return true, json.Unmarshal(s.raw, out)
}

func (s *searchPurgeStore) UpdateSetting(_ context.Context, _ string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	next, err := edit(s.raw)
	if err == nil && next != nil {
		s.raw = next
	}
	return s.raw, err
}

func TestPurgeFencesForegroundSearch(t *testing.T) {
	ctx := t.Context()
	for _, scenario := range []struct {
		name       string
		returnsErr bool
		search     func(*Engine) (bool, error)
	}{
		{"find", false, func(e *Engine) (bool, error) {
			return len(e.FindContext(ctx, "needle", 10)) != 0, nil
		}},
		{"ranked", false, func(e *Engine) (bool, error) {
			return len(e.SearchRankedFiltered("needle", false, 10, nil)) != 0, nil
		}},
		{"filtered", true, func(e *Engine) (bool, error) {
			hits, err := e.SearchFilteredContext(ctx, "needle", false, 10, nil)
			return len(hits) != 0, err
		}},
		{"kind", true, func(e *Engine) (bool, error) {
			hits, err := e.SearchKindFilteredContext(ctx, "needle", KindChat, false, 10, nil)
			return len(hits) != 0, err
		}},
		{"tiered results", false, func(e *Engine) (bool, error) {
			return len(e.SearchTieredResultsContext(ctx, "needle", KindChat, false, 10, nil)) != 0, nil
		}},
		{"tiered text", false, func(e *Engine) (bool, error) {
			return e.SearchTieredText("needle", false, 10, nil) != "", nil
		}},
		{"kind text", false, func(e *Engine) (bool, error) {
			return e.SearchKindText("needle", KindChat, false, 10, nil) != "", nil
		}},
		{"coverage", true, func(e *Engine) (bool, error) {
			text, total, ids, _, _, _, err := e.SearchCoverageContext(ctx, "needle", KindChat, false, 10, nil)
			return text != "" || total != 0 || len(ids) != 0, err
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			e := testEngine(t, nil)
			if err := e.Store.PutChat(&Chat{ID: "erase-chat", Source: "erase", Kind: "dm", Name: "Example chat"}); err != nil {
				t.Fatal(err)
			}
			if err := e.Store.PutSummary(KindChat, "erase-chat", "A confidential needle"); err != nil {
				t.Fatal(err)
			}
			if found, err := scenario.search(e); !found || err != nil {
				t.Fatalf("fixture was not searchable: %v, %v", found, err)
			}
			var once sync.Once
			var accepted bool
			var acceptErr error
			oldHook := findReadHook
			findReadHook = func(path string) {
				if filepath.Base(path) == "summary.md" {
					once.Do(func() {
						_, acceptErr = memorypurge.Accept(ctx, &searchPurgeStore{}, "purge-search", assistantwire.PurgeSelector{Source: "erase"}, nil)
						accepted = true
					})
				}
			}
			t.Cleanup(func() { findReadHook = oldHook })
			late := &Engine{Store: e.Store}
			found, err := scenario.search(late)
			if !accepted || acceptErr != nil {
				t.Fatalf("purge did not fence the in-flight search: %v", acceptErr)
			}
			if found || scenario.returnsErr && !errors.Is(err, memorypurge.ErrRevoked) || !scenario.returnsErr && err != nil {
				t.Fatalf("old-generation search returned data or the wrong error: %v, %v", found, err)
			}
			if late.SearchActive() {
				t.Fatal("revoked search leaked a foreground slot")
			}
		})
	}
}

func TestPurgeMixedPersonProfileRecomputedAfterRetry(t *testing.T) {
	e := testEngine(t, nil)
	s := e.Store
	for _, c := range []Chat{
		{ID: "erase-a", Source: "erase", Kind: "dm", Name: "Erased chat", OneLine: "Erased preview"},
		{ID: "keep-b", Source: "keep", Kind: "mail", Name: "Kept chat", OneLine: "Kept preview"},
	} {
		if err := s.PutChat(&c); err != nil {
			t.Fatal(err)
		}
		if err := s.PutSummary(KindChat, c.ID, c.Name+" details"); err != nil {
			t.Fatal(err)
		}
	}
	p := &Person{ID: "mixed-person", Source: "keep", Name: "Example person", Chats: []string{"erase-a", "keep-b"},
		Note: "Erased note", CommunicationStyle: "Erased style", Tagging: Tagging{
			Pinned: "Owner confirmed fact", LockedFields: []string{"pinned", "note", "communication_style"},
			Provenance: map[string]Provenance{
				"note":                {By: "ext:profile", Evidence: []Evidence{{Chat: "erase-a", Note: "Erased evidence"}}},
				"communication_style": {By: "ext:profile"},
			},
		}}
	if err := s.PutPerson(p); err != nil {
		t.Fatal(err)
	}
	for writer, profile := range map[string]PersonProfile{
		"ext:profile": {
			Facts: []ProfileItem{
				{Text: "Erased mixed fact", Sources: []string{"chats/erase-a/messages/2026-11-01.md", "chats/keep-b"}},
				{Text: "Kept fact", Sources: []string{"chats/keep-b"}},
				{Text: "Erased uncertain fact", Sources: []string{"https://example.com/legacy"}},
			},
			Commitments: []ProfileCommitment{{Text: "Erased commitment", Owes: "user", Sources: []string{"chats/erase-a"}}},
		},
		UserWriter: {Facts: []ProfileItem{{Text: "Owner profile fact", Sources: []string{UserWriter}}}},
	} {
		if _, err := s.putProfile(p.ID, writer, &profile, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.writePersonSummary(p.ID); err != nil {
		t.Fatal(err)
	}
	if sum := s.Summary(KindPerson, p.ID); !strings.Contains(sum, "Erased mixed fact") || !strings.Contains(sum, "Erased chat details") {
		t.Fatalf("missing mixed-source fixture: %s", sum)
	}
	indexFailure := errors.New("index unavailable")
	if _, err := e.PurgeSourceWithPrepare("erase", nil, func(kind string, ids []string) error {
		if kind == KindPerson && slices.Contains(ids, p.ID) {
			return indexFailure
		}
		return nil
	}, nil); !errors.Is(err, indexFailure) {
		t.Fatalf("purge should remain retryable: %v", err)
	}
	if pending, _ := s.Person(p.ID); !slices.Contains(pending.Chats, "erase-a") {
		t.Fatal("source association was lost before cleaning its derivatives")
	}
	if _, err := e.PurgeSourceWithPrepare("erase", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.VerifyForgottenSource(t.Context(), "erase", nil); err != nil {
		t.Fatal(err)
	}
	current, _ := s.Person(p.ID)
	if !slices.Equal(current.Chats, []string{"keep-b"}) || current.Note != "" || current.CommunicationStyle != "" || current.Pinned != p.Pinned || len(current.Provenance) != 0 {
		t.Fatalf("stale metadata or lost owner facts: %+v", current)
	}
	detail, err := e.Get(KindPerson, p.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	profile := detail.Profiles["ext:profile"].Profile
	if len(profile.Facts) != 1 || profile.Facts[0].Text != "Kept fact" || len(profile.Commitments) != 0 || strings.Contains(detail.Summary, "Erased") {
		t.Fatalf("stale profile or summary: %+v\n%s", detail.Profiles, detail.Summary)
	}
	for _, want := range []string{"Kept chat details", "Kept fact", "Owner confirmed fact", "Owner profile fact"} {
		if !strings.Contains(detail.Summary, want) {
			t.Fatalf("missing retained material %q in %s", want, detail.Summary)
		}
	}
}

func TestPurgeMixedSourceArtifactRecomputed(t *testing.T) {
	m := &topicModel{replies: []string{`{"summary":"Retained source only","one_line":"Retained source only"}`}}
	e := testEngine(t, m)
	s := e.Store
	for _, c := range []Chat{
		{ID: "erase-a", Source: "erase", Name: "A"},
		{ID: "keep-b", Source: "keep", Name: "B"},
	} {
		if err := s.PutChat(&c); err != nil {
			t.Fatal(err)
		}
	}
	p := &Project{Slug: "mixed", Name: "Mixed project", Status: "active", Chats: []string{"erase-a", "keep-b"},
		OneLine: "Deleted material and retained material", SummaryOrigin: OriginAgent}
	if err := s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSummary(KindProject, p.Slug, "Deleted material and retained material"); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendLog(p.Slug, time.Now(), "A", "Deleted material"); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendLog(p.Slug, time.Now(), "B", "Retained material"); err != nil {
		t.Fatal(err)
	}
	putTopic(t, e, &Topic{Slug: "topic", Name: "Topic"}, topicFile{Points: []TopicPoint{
		{ID: "p1", Kind: "fact", Text: "Deleted material and retained material", Sources: []TopicSource{{Kind: KindChat, ID: "erase-a"}, {Kind: KindChat, ID: "keep-b"}}},
		{ID: "p2", Kind: "fact", Text: "Only retained", Sources: []TopicSource{{Kind: KindChat, ID: "keep-b"}}},
	}})
	if err := s.putTopicMark(KindChat, "keep-b", topicMark{Summary: "previous"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.PurgeSourceWithPrepare("erase", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.VerifyForgottenSource(t.Context(), "erase", nil); err != nil {
		t.Fatal(err)
	}
	p, ok := s.Project("mixed")
	if !ok || !p.Dirty || p.OneLine != "" || s.Summary(KindProject, "mixed") != "" || strings.Contains(strings.Join(s.timeline("mixed"), "\n"), "Deleted material") {
		t.Fatalf("project still has stale derived text: %+v", p)
	}
	f := topicFileOf(t, e, "topic")
	if len(f.Points) != 1 || f.Points[0].ID != "p2" || s.topicMark(KindChat, "keep-b").Summary != "" {
		t.Fatalf("mixed point was reused or live source not scheduled: %+v", f)
	}
	if err := e.refreshProject(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if len(m.asked) != 1 || strings.Contains(m.asked[0], "Deleted material") || !strings.Contains(m.asked[0], "Retained material") ||
		!strings.Contains(s.Summary(KindProject, "mixed"), "Retained source only") {
		t.Fatalf("recomputed summary %q; model inputs %v", s.Summary(KindProject, "mixed"), m.asked)
	}
}

func TestPurgeLateCompressionCannotWriteRecreatedChat(t *testing.T) {
	m := &topicModel{replies: []string{`{"summary":"Stale generation","one_line":"Stale generation"}`}}
	e := testEngine(t, m)
	src := &fakeSource{}
	at := time.Now().Add(-time.Hour)
	sc := SourceChat{ID: "old", Name: "Chat", Kind: "group"}
	if _, err := e.Ingest(t.Context(), src, sc, []SourceMessage{{ID: "one", At: at, Text: "Old content"}}); err != nil {
		t.Fatal(err)
	}
	id := ChatID(src.Name(), sc.ID)
	c, ok := e.Store.Chat(id)
	if !ok {
		t.Fatal("missing chat")
	}
	m.during = func() {
		if _, err := e.PurgeSourceWithPrepare(src.Name(), nil, nil, nil); err != nil {
			t.Error(err)
			return
		}
		if _, err := e.Ingest(t.Context(), src, sc, []SourceMessage{{ID: "two", At: at.Add(time.Minute), Text: "New content"}}); err != nil {
			t.Error(err)
		}
	}
	if err := e.Compress(t.Context(), c); !errors.Is(err, memorypurge.ErrRevoked) {
		t.Fatalf("late compression returned %v", err)
	}
	if sum := e.Store.Summary(KindChat, id); strings.Contains(sum, "Stale generation") {
		t.Fatalf("stale model output was written: %s", sum)
	}
}
