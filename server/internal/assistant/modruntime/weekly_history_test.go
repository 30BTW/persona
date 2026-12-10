package modruntime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/reviews"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	_ "github.com/nwverse/persona/server/internal/modules/all"
)

type weeklyReviewJobKey struct{}

type reviewJobRead struct {
	cancelled <-chan struct{}
	release   chan struct{}
}

type weeklyReviewJobsStore struct {
	platformtest.MemStore
	indexReads chan reviewJobRead
}

func (st *weeklyReviewJobsStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == "weekly_review."+modapi.WeeklyReviewIndexKey && ctx.Value(weeklyReviewJobKey{}) != nil {
		read := reviewJobRead{cancelled: ctx.Done(), release: make(chan struct{})}
		select {
		case st.indexReads <- read:
		case <-ctx.Done():
			return false, ctx.Err()
		}
		<-read.release
	}
	return st.MemStore.Setting(ctx, key, out)
}

func TestHotWeeklyReviewJoinsBothJobsAndKeepsHistory(t *testing.T) {
	const moduleID = "weekly-review"
	mods := kernel.Builtin()
	idx := slices.IndexFunc(mods, func(m modapi.Module) bool { return m.Info().ID == moduleID })
	if idx < 0 {
		t.Skip("weekly review is outside this build")
	}
	synctest.Test(t, func(t *testing.T) {
		st := &weeklyReviewJobsStore{indexReads: make(chan reviewJobRead)}
		s, archive := newWeeklyHistoryRuntime(t, st, mods[idx:idx+1])
		staticReview := seedWeeklyReviewHistory(t, archive)
		path := "/api/v1/weekly-reviews/" + string(staticReview.ID)
		assertHistory := func(on bool) {
			t.Helper()
			want := http.StatusNotFound
			if on {
				want = http.StatusOK
			}
			if w := weeklyRequest(t, s, http.MethodGet, "/api/v1/weekly-review/settings"); w.Code != want {
				t.Fatalf("weekly review settings = %d %s, want %d", w.Code, w.Body, want)
			}
			var details assistantwire.WeeklyReview
			w := weeklyRequest(t, s, http.MethodGet, path)
			if err := json.Unmarshal(w.Body.Bytes(), &details); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusOK || details.Title != staticReview.Title || len(details.Pages) != 1 || (details.Meeting != nil) != on {
				t.Fatalf("historic review while enabled=%v: %d %s", on, w.Code, w.Body)
			}
			w = weeklyRequest(t, s, http.MethodGet, "/api/v1/weekly-reviews")
			var list assistantwire.WeeklyReviewList
			if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusOK || len(list.Reviews) != 1 || list.Reviews[0].ID != staticReview.ID {
				t.Fatalf("historic list: %d %s", w.Code, w.Body)
			}
		}
		ctx := context.WithValue(t.Context(), weeklyReviewJobKey{}, true)
		stop := s.StartJobs(ctx, make(chan struct{}), func(context.Context) {})
		readJobs := func() []reviewJobRead {
			t.Helper()
			return []reviewJobRead{<-st.indexReads, <-st.indexReads}
		}
		assertHistory(true)
		old := readJobs()
		off := make(chan error, 1)
		go func() {
			off <- s.Publish(settings.ModuleSwitch{Disabled: []string{moduleID}}, func(bool) {})
		}()
		for _, job := range old {
			<-job.cancelled
		}
		synctest.Wait()
		if len(off) != 0 {
			t.Error("switch returned before either job exited")
		}
		assertHistory(false)
		if w := weeklyRequest(t, s, http.MethodPost, path+"/meeting"); w.Code != http.StatusNotFound {
			t.Errorf("disabled meeting action = %d, want 404", w.Code)
		}
		if w := weeklyRequest(t, s, http.MethodPost, "/api/v1/weekly-reviews"); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("disabled preparation = %d, want 405", w.Code)
		}
		close(old[0].release)
		synctest.Wait()
		if len(off) != 0 {
			t.Error("switch returned while a job was still exiting")
		}
		close(old[1].release)
		if err := <-off; err != nil {
			t.Fatal(err)
		}
		if err := s.Publish(settings.ModuleSwitch{}, func(bool) {}); err != nil {
			t.Fatal(err)
		}
		assertHistory(true)
		last := readJobs()
		stopped := make(chan struct{})
		go func() { stop(); close(stopped) }()
		for _, job := range last {
			<-job.cancelled
			close(job.release)
		}
		<-stopped
	})
}

func seedWeeklyReviewHistory(t *testing.T, archive reviews.WeeklyArchive) assistantwire.WeeklyReview {
	t.Helper()
	review := assistantwire.WeeklyReview{ID: "2026-W40", Title: "Earlier review", State: assistantwire.WeeklyReviewStateReady,
		Pages: []assistantwire.WeeklyReviewPage{{Title: "Earlier notes"}},
	}
	putWeeklyTestRecord(t, archive, modapi.WeeklyReviewRecordKey(review.ID), review)
	putWeeklyTestRecord(t, archive, modapi.WeeklyReviewIndexKey, assistantwire.WeeklyReviewList{
		Reviews: []assistantwire.WeeklyReviewSummary{{ID: review.ID, Title: review.Title, State: review.State}},
	})
	return review
}

func weeklyRequest(t *testing.T, s *Runtime, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, path, nil))
	return w
}

func TestWeeklyReviewArchiveWorksWithoutAnyModules(t *testing.T) {
	st := &platformtest.MemStore{}
	s, archive := newWeeklyHistoryRuntime(t, st, []modapi.Module{})
	w := weeklyRequest(t, s, http.MethodGet, "/api/v1/weekly-reviews")
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"reviews":[]}` {
		t.Fatalf("empty archive: %d %s", w.Code, w.Body)
	}
	review := seedWeeklyReviewHistory(t, archive)
	w = weeklyRequest(t, s, http.MethodGet, "/api/v1/weekly-reviews/"+string(review.ID))
	var stored assistantwire.WeeklyReview
	if err := json.Unmarshal(w.Body.Bytes(), &stored); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || stored.ID != review.ID || len(stored.Pages) != 1 || stored.Pages[0].Title != review.Pages[0].Title {
		t.Fatalf("archive without weekly review module: %d %s", w.Code, w.Body)
	}
}

type weeklyHistoryTestPort struct {
	modapi.WeeklyReviewPort
	archive reviews.WeeklyArchive
}

func (p weeklyHistoryTestPort) Load(ctx context.Context, key string) (json.RawMessage, error) {
	return p.archive.Load(ctx, key)
}
func (weeklyHistoryTestPort) Setting(context.Context) json.RawMessage { return nil }
func (weeklyHistoryTestPort) Location(context.Context) *time.Location { return time.UTC }
func (weeklyHistoryTestPort) Lang(context.Context) string             { return "en" }
func (weeklyHistoryTestPort) Todos(context.Context) ([]modapi.WeeklyReviewTodo, error) {
	return nil, nil
}
func (weeklyHistoryTestPort) OwnerMessages(context.Context, time.Time, time.Time) ([]time.Time, error) {
	return nil, nil
}
func (weeklyHistoryTestPort) QuietHours(context.Context) (int, int, bool) { return 0, 0, false }

func newWeeklyHistoryRuntime(t *testing.T, st platform.Store, mods []modapi.Module) (*Runtime, reviews.WeeklyArchive) {
	t.Helper()
	archive := reviews.NewWeeklyArchive(func() platform.Store { return st }, t.Logf)
	r := &Runtime{}
	r.Bind(assistantwire.WeeklyReviewsRoute, archive.List, true)
	r.BindModuleRead(assistantwire.WeeklyReviewRoute, archive.Open)
	r.Load(mods, nil, modapi.Ports{WeeklyReview: weeklyHistoryTestPort{archive: archive}}, nil, identity, t.Logf)
	return r, archive
}

func putWeeklyTestRecord(t *testing.T, archive reviews.WeeklyArchive, key string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err = archive.Save(t.Context(), key, raw); err != nil {
		t.Fatal(err)
	}
}
