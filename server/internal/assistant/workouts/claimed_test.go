package workouts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

// fakePlugin is the Health extension behind the upload route: it asks the host for a report's task, then keeps its
// receipt, which it may lose.
type fakePlugin struct {
	c           *Component
	mu          sync.Mutex
	receipts    map[string]bool
	loseReceipt bool
	unclaimed   bool
	frozen      bool
	uploads     [][]byte
}

func (p *fakePlugin) HealthClaimed(context.Context) bool         { return !p.frozen && !p.unclaimed }
func (p *fakePlugin) HealthWorkoutsBlocked(context.Context) bool { return p.frozen }

func (p *fakePlugin) SubmitClaimedWorkout(ctx context.Context, raw []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.uploads = append(p.uploads, raw)
	var report struct{ ID string }
	if json.Unmarshal(raw, &report) != nil || report.ID == "" {
		return ErrInvalidReport
	}
	if p.receipts[report.ID] {
		return nil
	}
	if _, _, err := p.c.EnsureClaimedTask(ctx, "workout-"+report.ID, report.ID, "Run", "Running", string(raw)); err != nil {
		return err
	}
	if p.loseReceipt {
		return errors.New("the receipt was not written")
	}
	p.receipts[report.ID] = true
	return nil
}

func newClaimed(t *testing.T) (*fakePlugin, *fakeHost) {
	t.Helper()
	_, h := newFake(t)
	p := &fakePlugin{receipts: map[string]bool{}}
	p.start(h)
	return p, h
}

// start is a manager that starts on what h kept.
func (p *fakePlugin) start(h *fakeHost) {
	p.c = New(h, WithAuthority(p))
	p.c.Routes()
}

func upload(h *fakeHost, role, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/health/workouts", strings.NewReader(body))
	if role != "" {
		r.Header.Set(assistantwire.RoleHeader, role)
	}
	w := httptest.NewRecorder()
	h.Route("POST /api/v1/assistant/health/workouts")(w, r)
	return w
}

func workout(id string) string { return fmt.Sprintf(`{"id":%q,"future_field":{"keep":true}}`, id) }

// remove is what the schedule does to a task it deletes or prunes, under its lock: only once KeepReceipt allows it.
func (p *fakePlugin) remove(h *fakeHost, id string) error {
	h.sc.Mu.Lock()
	defer h.sc.Mu.Unlock()
	i := h.sc.IndexLocked("workout-" + id)
	if i < 0 {
		return nil
	}
	if err := p.c.KeepReceipt(context.Background(), h.sc.Tasks[i]); err != nil {
		return err
	}
	h.sc.Tasks = slices.Delete(slices.Clone(h.sc.Tasks), i, i+1)
	return nil
}

func TestUploadRoute(t *testing.T) {
	p, h := newClaimed(t)
	for name, tc := range map[string]struct {
		role, body string
		set        func()
		code       int
	}{
		"answer-only device": {role: "answer", body: workout("w"), code: http.StatusForbidden},
		"too large":          {body: `{"id":"` + strings.Repeat("x", workoutBodyMax) + `"}`, code: http.StatusRequestEntityTooLarge},
		"refused for good":   {body: `{}`, code: http.StatusBadRequest},
		"schedule unread":    {body: workout("w"), set: func() { h.lockErr = schedule.ErrScheduleUnavailable }, code: http.StatusServiceUnavailable},
		"task not saved":     {body: workout("w"), set: func() { h.saveErr = errors.New("disk full") }, code: http.StatusServiceUnavailable},
		"frozen":             {body: workout("w"), set: func() { p.frozen = true }, code: http.StatusServiceUnavailable},
		"receipts unread":    {body: workout("w"), set: func() { h.SetStore(&unreadStore{h.store}) }, code: http.StatusServiceUnavailable},
		"nobody owns Health": {body: workout("w"), set: func() { p.unclaimed = true }, code: http.StatusNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			p, h = newClaimed(t)
			if tc.set != nil {
				tc.set()
			}
			if w := upload(h, tc.role, tc.body); w.Code != tc.code || len(h.sc.Tasks)+len(p.receipts) != 0 {
				t.Fatalf("%d %s, tasks %v, receipts %v; want %d and nothing kept", w.Code, w.Body, h.sc.Tasks, p.receipts, tc.code)
			}
			if !h.sc.Mu.TryLock() {
				t.Fatal("left the schedule locked")
			}
		})
	}
	p, h = newClaimed(t)
	if w := upload(h, "full", workout("w")); w.Code != http.StatusOK || w.Body.String() != `{"accepted":true}` ||
		len(h.sc.Tasks) != 1 || string(p.uploads[0]) != workout("w") || !strings.Contains(h.sc.Tasks[0].Prompt, "future_field") {
		t.Fatalf("upload: %d %s, tasks %+v", w.Code, w.Body, h.sc.Tasks)
	}
}

// The task is there and the extension's receipt is not. Whatever then takes the task away, the phone's next try must
// not bring it back.
// unreadStore cannot say which workouts already had a task.
type unreadStore struct{ *fakeStore }

func (*unreadStore) ReadSendReceipt(context.Context, string) (db.SendReceipt, bool, error) {
	return db.SendReceipt{}, false, errors.New("receipts are away")
}

// A body that broke off on its way is not a bad report: the phone must send it again.
func TestBrokenUploadIsNotRefusedForGood(t *testing.T) {
	p, h := newClaimed(t)
	body := io.MultiReader(strings.NewReader(`{"id":"w",`), iotest.ErrReader(io.ErrUnexpectedEOF))
	w := httptest.NewRecorder()
	h.Route("POST /api/v1/assistant/health/workouts")(w, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/health/workouts", body))
	if w.Code != http.StatusServiceUnavailable || len(h.sc.Tasks)+len(p.uploads) != 0 {
		t.Fatalf("%d %s, tasks %v, handed on %q", w.Code, w.Body, h.sc.Tasks, p.uploads)
	}
}

// The owner moved a report's task out of Health and switched it off while its receipt was missing. The upload again only
// adds the receipt, and the workouts behind it get their turn.
func TestMovedTaskStillCountsAsMade(t *testing.T) {
	p, h := newClaimed(t)
	p.loseReceipt = true
	upload(h, "", workout("w"))
	h.sc.Tasks[0].Space, h.sc.Tasks[0].Enabled = "", false
	moved := h.sc.Tasks[0]
	p.loseReceipt = false
	for _, id := range []string{"w", "next"} { // the phone stops at the first one it must send again
		if w := upload(h, "", workout(id)); w.Code != http.StatusOK || !p.receipts[id] {
			t.Fatalf("%s: %d %s, receipts %v", id, w.Code, w.Body, p.receipts)
		}
	}
	if len(h.sc.Tasks) != 2 || !reflect.DeepEqual(h.sc.Tasks[0], moved) || h.added["workout-w"] != 1 {
		t.Fatalf("tasks %+v, want %+v left alone", h.sc.Tasks, moved)
	}
	id, created, err := p.c.EnsureClaimedTask(t.Context(), "workout-w", "w", "Run", "Running", "{}")
	if err != nil || created || id != "workout-w" {
		t.Fatalf("again = %q created %v err=%v", id, created, err)
	}
	if _, _, err := p.c.EnsureClaimedTask(t.Context(), "workout-w", "other", "Run", "Running", "{}"); err == nil || !strings.Contains(err.Error(), "another workout") {
		t.Fatalf("another workout's task = %v", err)
	}
}

func TestLostReceiptThenRemovedTaskIsNotMadeAgain(t *testing.T) {
	p, h := newClaimed(t)
	p.loseReceipt = true
	if w := upload(h, "", workout("w")); w.Code != http.StatusServiceUnavailable || len(h.sc.Tasks) != 1 {
		t.Fatalf("first upload: %d, tasks %+v", w.Code, h.sc.Tasks)
	}
	if err := p.remove(h, "w"); err != nil || len(h.sc.Tasks) != 0 {
		t.Fatalf("removal: %v, tasks %+v", err, h.sc.Tasks)
	}
	p.start(h)
	p.loseReceipt = false
	if w := upload(h, "", workout("w")); w.Code != http.StatusOK || len(h.sc.Tasks) != 0 || !p.receipts["w"] {
		t.Fatalf("again: %d, tasks %+v, receipts %v", w.Code, h.sc.Tasks, p.receipts)
	}
	if w := upload(h, "", workout("other")); w.Code != http.StatusOK || len(h.sc.Tasks) != 1 {
		t.Fatalf("another workout: %d, tasks %+v", w.Code, h.sc.Tasks)
	}
}

func TestTaskStaysWhileItsReceiptCannotBeKept(t *testing.T) {
	for name, set := range map[string]func(*fakePlugin, *fakeHost){
		"write fails": func(_ *fakePlugin, h *fakeHost) { h.store.LoseSettles = 1 },
		"frozen":      func(p *fakePlugin, _ *fakeHost) { p.frozen = true },
		"no receipts": func(_ *fakePlugin, h *fakeHost) { h.SetStore(h.store.MemStore) },
	} {
		t.Run(name, func(t *testing.T) {
			p, h := newClaimed(t)
			upload(h, "", workout("w"))
			set(p, h)
			if err := p.remove(h, "w"); err == nil || len(h.sc.Tasks) != 1 {
				t.Fatalf("removal = %v, tasks %+v", err, h.sc.Tasks)
			}
			p.frozen = false
			h.SetStore(h.store)
			if err := p.remove(h, "w"); err != nil || len(h.sc.Tasks) != 0 {
				t.Fatalf("removal later = %v, tasks %+v", err, h.sc.Tasks)
			}
		})
	}
}

// A task from before the claim keeps the receipt the claim imports, and a task that reports no workout keeps none.
func TestUnclaimedTaskKeepsTheImportedReceipt(t *testing.T) {
	p, h := newClaimed(t)
	p.unclaimed = true
	for id, want := range map[string]bool{"w": true, "": false} {
		if err := p.c.KeepReceipt(t.Context(), schedule.Task{ID: "task", WorkoutID: id}); err != nil {
			t.Fatal(err)
		}
		var kept bool
		if _, err := h.store.Setting(t.Context(), "health.workout.receipt."+id, &kept); err != nil || kept != want {
			t.Fatalf("receipt of %q = %v err=%v", id, kept, err)
		}
	}
	if _, found, _ := h.store.ReadSendReceipt(t.Context(), retiredID("w")); found {
		t.Fatal("an unclaimed task was marked as the extension's")
	}
}

// Uploads, lost receipts, removals, failed writes, freezes and restarts in any order make a workout's task at most once,
// and an accepted workout had one.
func TestWorkoutTaskIsMadeAtMostOnceRapid(t *testing.T) {
	rapid.Check(t, func(r *rapid.T) {
		p, h := newClaimed(t)
		ids := []string{"a", "b"}
		for range rapid.IntRange(1, 40).Draw(r, "steps") {
			id := rapid.SampledFrom(ids).Draw(r, "workout")
			switch rapid.SampledFrom([]string{"upload", "upload", "together", "remove", "move", "restart", "freeze", "break"}).Draw(r, "op") {
			case "upload":
				if w := upload(h, "", workout(id)); w.Code == http.StatusOK && h.added["workout-"+id] != 1 {
					r.Fatalf("%s accepted after %d tasks", id, h.added["workout-"+id])
				}
			case "together":
				var wg sync.WaitGroup
				for range 3 {
					wg.Go(func() { upload(h, "", workout(id)) })
				}
				wg.Go(func() { _ = p.remove(h, id) })
				wg.Wait()
			case "remove":
				before := len(h.sc.Tasks)
				if err := p.remove(h, id); err != nil && len(h.sc.Tasks) != before {
					r.Fatalf("a refused removal took the task: %v", err)
				}
			case "move":
				if i := h.sc.IndexLocked("workout-" + id); i >= 0 {
					h.sc.Tasks[i].Space = rapid.SampledFrom([]string{"", "health"}).Draw(r, "space")
				}
			case "restart":
				p.start(h)
			case "freeze":
				p.frozen = !p.frozen
			case "break":
				p.loseReceipt = rapid.Bool().Draw(r, "lose receipt")
				h.store.LoseSettles = rapid.IntRange(0, 1).Draw(r, "lose settle")
				h.saveErr = nil
				if rapid.Bool().Draw(r, "save fails") {
					h.saveErr = errors.New("disk full")
				}
			}
			for _, id := range ids {
				if n := h.added["workout-"+id]; n > 1 {
					r.Fatalf("%s got %d tasks", id, n)
				}
			}
		}
		// Whatever happened, a workout sent again is taken once nothing is broken: none holds up the phone's others.
		p.frozen, p.loseReceipt, h.store.LoseSettles, h.saveErr = false, false, 0, nil
		for _, id := range ids {
			if w := upload(h, "", workout(id)); w.Code != http.StatusOK || h.added["workout-"+id] != 1 {
				r.Fatalf("%s in the end: %d %s, %d tasks", id, w.Code, w.Body, h.added["workout-"+id])
			}
		}
	})
}
