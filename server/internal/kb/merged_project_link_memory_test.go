package kb

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestExtensionLinkExclusionsFollowProjectMerges(t *testing.T) {
	e := testEngine(t, nil)
	for _, p := range []*Project{
		{Slug: "old", Status: "merged", MergedInto: "middle"},
		{Slug: "middle", Status: "merged", MergedInto: "survivor"},
		{Slug: "survivor", Status: "active"},
		{Slug: "other", Status: "active"},
		{Slug: "dangling", Status: "merged", MergedInto: "absent"},
		{Slug: "loop", Status: "merged", MergedInto: "loop"},
	} {
		p.Name = p.Slug
		if err := e.Store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Store.PutChat(&Chat{ID: "sample", Name: "Sample chat", Kind: "group"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutPerson(&Person{ID: "sample", Name: "Sample person"}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{KindDoc, KindMeeting, KindEvent} {
		if err := e.Store.PutItem(&Item{ID: "sample", Kind: kind, Title: "Sample item"}); err != nil {
			t.Fatal(err)
		}
	}
	const recordingID = "11111111-1111-4111-8111-111111111111"
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	putRecording(t, e, recordingID, recUpload(1, now, true, "Sample recording"), now)

	for _, kind := range []string{KindChat, KindPerson, KindDoc, KindMeeting, KindEvent, KindRecording} {
		t.Run(kind, func(t *testing.T) {
			id := "sample"
			if kind == KindRecording {
				id = recordingID
			}
			off := new(false)
			applyUser(t, e, kind, id, UserUpdate{Update: Update{Projects: []string{"survivor"}, Lock: off}})
			applyUser(t, e, kind, id, UserUpdate{Update: Update{RemoveProjects: []string{"survivor"}}, LockLists: off})

			res, err := e.ApplyExtension(kind, id, Update{
				Projects: []string{"old", "middle", "loop", "dangling", "other", "other"},
				Lock:     off,
			}, ExtensionWrite{Extension: "sample-extension"})
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Ignored) != 1 || res.Ignored[0].Field != "projects" ||
				!strings.Contains(res.Ignored[0].Reason, "removed the link to survivor") {
				t.Errorf("ignored = %+v, want one exclusion for the survivor", res.Ignored)
			}

			var entity struct {
				Projects []string
			}
			if found, err := e.Store.readEntityJSON(kind, id, &entity); err != nil || !found {
				t.Fatalf("read %s/%s: found=%v, err=%v", kind, id, found, err)
			}
			if !slices.Equal(entity.Projects, []string{"other"}) {
				t.Errorf("entity projects = %v, want [other]", entity.Projects)
			}
			list, member := refList(kind + "/" + id)
			for _, slug := range []string{"survivor", "old", "middle", "loop", "dangling", "other"} {
				p, found := e.Store.Project(slug)
				if !found {
					t.Fatalf("project %s is missing", slug)
				}
				if got := slices.Contains(*p.list(list), member); got != (slug == "other") {
					t.Errorf("project %s lists %s: %v", slug, member, got)
				}
			}
		})
	}
}

func TestProjectMemoryWritesFollowProjectMerges(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	workerBatch := []ProjectMemoryRecord{
		{ID: "sample-decision", Type: ProjectMemoryDecision, Decision: "Use the sample format"},
		{ID: "sample-outcome", Type: ProjectMemoryOutcome, Conclusion: "Finished the sample task"},
	}
	accepted := NewAcceptedProjectMemoryInput("sample-task", "sample-agent", now, "Verified the sample result", nil, nil)
	accepted.AddDecision("Which format?", "Use the sample format", "It is supported")

	for _, tc := range []struct {
		name  string
		write func(*Engine, string) error
		ids   []string
	}{
		{"worker batch", func(e *Engine, slug string) error {
			return e.AppendProjectMemoryBatch(slug, workerBatch)
		}, []string{"sample-decision", "sample-outcome"}},
		{"accepted memory", func(e *Engine, slug string) error {
			return e.SettleAcceptedProjectMemory(slug, accepted)
		}, []string{accepted.settlementID() + "/decision/1", accepted.settlementID()}},
		{"lessons", func(e *Engine, slug string) error {
			_, err := e.UpdateProjectLessons(slug, func(cur ProjectLessons) ([]ProjectMemoryRecord, error) {
				if cur.IDs["sample-lesson"] {
					return nil, nil
				}
				return []ProjectMemoryRecord{lessonRecord("sample-lesson", LessonImprovement, "Run the focused tests.")}, nil
			})
			return err
		}, []string{"sample-lesson"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("delayed write", func(t *testing.T) {
				e := testEngine(t, nil)
				for _, slug := range []string{"old", "middle", "survivor"} {
					putMemoryProject(t, e, slug)
				}
				selected, ok := e.Store.Project("old")
				if !ok || !selected.Live() {
					t.Fatal("expected a live project when the task selected it")
				}
				if err := e.MergeProjects("middle", selected.Slug, "sample merge"); err != nil {
					t.Fatal(err)
				}
				if err := e.MergeProjects("survivor", "middle", "sample merge"); err != nil {
					t.Fatal(err)
				}

				var changes []Change
				e.Changed = func(c Change) { changes = append(changes, c) }
				e.ObserveChanges()
				if err := tc.write(e, selected.Slug); err != nil {
					t.Fatalf("delayed write: %v", err)
				}
				if err := tc.write(e, "survivor"); err != nil {
					t.Fatalf("retry at survivor: %v", err)
				}
				var ids []string
				for _, r := range readProjectMemoryFile(t, e, "survivor") {
					ids = append(ids, r.ID)
				}
				if !slices.Equal(ids, tc.ids) {
					t.Errorf("survivor record IDs = %v, want %v", ids, tc.ids)
				}
				if want := []Change{{Kind: KindProject, ID: "survivor", What: "memory"}}; !slices.Equal(changes, want) {
					t.Errorf("observed changes = %+v, want %+v", changes, want)
				}
				assertNoProjectMemoryFiles(t, e, "old", "middle")
			})
			t.Run("write boundaries", func(t *testing.T) {
				e := testEngine(t, nil)
				for _, p := range []*Project{
					{Slug: "dangling", Name: "Dangling", Status: "merged", MergedInto: "absent"},
					{Slug: "cycle-a", Name: "Cycle A", Status: "merged", MergedInto: "cycle-b"},
					{Slug: "cycle-b", Name: "Cycle B", Status: "merged", MergedInto: "cycle-a"},
					{Slug: "ref-old", Name: "Ref Old", Status: "merged", MergedInto: "ref-live"},
					{Slug: "ref-live", Name: "Ref Live", Status: "active", Mode: referenceOnly},
				} {
					if err := e.Store.PutProject(p); err != nil {
						t.Fatal(err)
					}
				}
				for _, slug := range []string{"dangling", "cycle-a"} {
					if err := tc.write(e, slug); !errors.Is(err, ErrNotFound) {
						t.Errorf("write to %s = %v, want ErrNotFound", slug, err)
					}
				}
				if err := tc.write(e, "ref-old"); !errors.Is(err, ErrReferenceOnly) {
					t.Errorf("write to ref-old = %v, want ErrReferenceOnly", err)
				}
				assertNoProjectMemoryFiles(t, e, "dangling", "absent", "cycle-a", "cycle-b", "ref-old", "ref-live")
			})
		})
	}
}

func assertNoProjectMemoryFiles(t *testing.T, e *Engine, slugs ...string) {
	t.Helper()
	for _, slug := range slugs {
		if _, err := os.Stat(e.Store.path(KindProject, slug, "memory.jsonl")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("project %s memory file: expected absent, stat error = %v", slug, err)
		}
	}
}
