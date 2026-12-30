package workouts

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
)

// fakeStore is the manager's store as the uploads see it: the settings and the send receipts.
type fakeStore struct {
	*platformtest.MemStore
	platformtest.SendReceipts
}

// fakeHost is the workout uploads' Host in their tests: the platform's fake, a schedule held in memory that counts what
// is added to it, and the Health module's report.
type fakeHost struct {
	*platformtest.FakeBase
	store     *fakeStore
	sc        *schedule.Schedule
	added     map[string]int // task id -> how often it was made
	lockErr   error
	saveErr   error
	report    assistantwire.StrengthReportPrompt
	reportOK  bool
	reportErr error
	languages []string
}

var _ Host = (*fakeHost)(nil)

func newFake(t *testing.T) (*Component, *fakeHost) {
	h := &fakeHost{FakeBase: platformtest.NewBase(t), sc: &schedule.Schedule{Loaded: true}, added: map[string]int{},
		store: &fakeStore{MemStore: &platformtest.MemStore{}}}
	h.SetStore(h.store)
	return New(h), h
}

func (h *fakeHost) HealthWorkoutReport(_ context.Context, _, language string) (assistantwire.StrengthReportPrompt, bool, error) {
	h.languages = append(h.languages, language)
	return h.report, h.reportOK, h.reportErr
}

func (h *fakeHost) LockedSchedule(context.Context) (*schedule.Schedule, error) {
	if h.lockErr != nil {
		return nil, h.lockErr
	}
	h.sc.Mu.Lock()
	return h.sc, nil
}

func (h *fakeHost) SaveLocked(sc *schedule.Schedule, tasks []schedule.Task) error {
	if h.saveErr != nil {
		return h.saveErr
	}
	for _, task := range tasks[len(sc.Tasks):] {
		h.added[task.ID]++
	}
	sc.Tasks = tasks
	return nil
}

// When the report task runs, the Health module's prompt replaces the stored one and names the workout's local start
// day; without it, or when it fails, the stored prompt stays.
func TestPromptNowAssemblesTheStrengthReport(t *testing.T) {
	c, h := newFake(t)
	h.SetHello(assistantwire.Hello{Locale: "ja"})
	h.SetLocation(time.FixedZone("UTC+9", 9*3600))
	stored := schedule.Task{ID: "workout-w", WorkoutID: "w", Space: identity.SpaceHealth, Prompt: "stored", PromptSelections: true}
	if got, day := c.PromptNow(t.Context(), stored); got.Prompt != "stored" || day != "" {
		t.Fatalf("without the module: %q %q", got.Prompt, day)
	}
	h.report = assistantwire.StrengthReportPrompt{Prompt: "assembled", Start: time.Date(2026, 12, 10, 20, 0, 0, 0, time.UTC)}
	h.reportOK = true
	got, day := c.PromptNow(t.Context(), stored)
	if got.Prompt != "assembled" || got.PromptSelections || day != "2026-12-11" {
		t.Fatalf("assembled: %+v, day %q", got, day)
	}
	if want := answerlang.Of("ja"); want == "" || h.languages[len(h.languages)-1] != want {
		t.Fatalf("languages = %q, want the owner's %q", h.languages, want)
	}
	h.reportErr = errors.New("assembly failed")
	if got, day := c.PromptNow(t.Context(), stored); got.Prompt != "stored" || day != "" {
		t.Fatalf("on a failure: %q %q", got.Prompt, day)
	}
	asked := len(h.languages)
	for _, other := range []schedule.Task{{ID: "x", Prompt: "p"}, {ID: "y", WorkoutID: "w", Prompt: "p"}} {
		if got, day := c.PromptNow(t.Context(), other); got.Prompt != "p" || day != "" {
			t.Fatalf("not a Health workout report: %+v %q", got, day)
		}
	}
	if len(h.languages) != asked {
		t.Fatal("the module was asked about a task that is no Health workout report")
	}
}
