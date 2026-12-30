package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRoutineRejectsCursorLauncherBeforeSave(t *testing.T) {
	c, f, store := newModelCompatibilityFixture(t)
	f.launcherList = append(f.launcherList, proto.Launcher{Name: "cursor", Agent: "cursor", Source: "zshrc", Assistant: true})
	setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.cursor"})

	_, err := c.ToolScheduleRoutine(t.Context(), "server", "", json.RawMessage(`{"title":"Morning","prompt":"Check inbox","time":"09:00","launcher":"cursor"}`))
	if !errors.Is(err, models.ErrScheduledLauncherUnsupported) {
		t.Fatalf("routine save error = %v, want scheduled launcher refusal", err)
	}
	if store.taskPuts != 0 || len(c.TasksView(t.Context(), nil)) != 0 {
		t.Fatalf("routine was written before validation: %d schedule writes", store.taskPuts)
	}

	// An old client's unversioned pin may equal the inherited binding. It must still be validated.
	task := Task{ID: "job", Title: "Morning", Prompt: "Check inbox", Repeat: RepeatDaily, Time: "09:00", Enabled: true}
	_, err = c.prepareTaskExecutionEdit(t.Context(), task, &task, map[string]json.RawMessage{"launcher": json.RawMessage(`"cursor"`)})
	if !errors.Is(err, models.ErrScheduledLauncherUnsupported) {
		t.Fatalf("routine execution edit error = %v, want scheduled launcher refusal", err)
	}
}

func TestRoutineDispatchWithCursorMainChatDefault(t *testing.T) {
	for _, tc := range []struct {
		name             string
		pin              bool
		manual           bool
		configureDefault bool
	}{
		{name: "inherited"},
		{name: "run now inherits", manual: true},
		{name: "stored explicit pin", pin: true, configureDefault: true},
		{name: "owner configured scheduled default", configureDefault: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			c, f, h := scheduledDefaultsDispatchFixture(t)
			f.launcherList = append(f.launcherList, proto.Launcher{Name: "cursor", Agent: "cursor", Source: "zshrc", Assistant: true})
			setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.cursor"})
			now := time.Now().UTC()
			task := Task{ID: "job", Title: "Morning", Prompt: "Check inbox", Repeat: RepeatDaily, At: now, Enabled: true}
			setTasks(c, task)
			if tc.configureDefault {
				setModel(t, c, models.PurposeScheduleDefault, assistantwire.ModelBinding{Provider: "launcher.sched-cli", Model: "sched-model", Effort: "low"})
			}
			if tc.pin {
				setModel(t, c, "task.job", assistantwire.ModelBinding{Provider: "launcher.cursor"})
			}

			res := c.runTaskOnce(task, now, now, tc.manual, false, 0, &scheduledDispatchTracker{ctx: ctx})
			h.mu.Lock()
			defer h.mu.Unlock()
			if tc.configureDefault && !tc.pin {
				if res.err != nil || len(h.started) != 1 || h.started[0].Launcher != "sched-cli" || h.started[0].Model != "sched-model" || len(h.sourceSends) != 0 {
					t.Fatalf("configured scheduled route: result=%+v starts=%+v source sends=%v", res, h.started, h.sourceSends)
				}
				return
			}
			if !errors.Is(res.err, models.ErrScheduledLauncherUnsupported) || res.unknown || len(h.started) != 0 || len(h.sourceSends) != 0 {
				t.Fatalf("expected a confirmed pre-send refusal: result=%+v starts=%+v source sends=%v", res, h.started, h.sourceSends)
			}
		})
	}
}

func TestRoutineCursorRefusalDoesNotTriggerFallbackWithUnreadableCatalog(t *testing.T) {
	runCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c, h := newFallbackHarness(t, true, runCtx)
	setModel(t, c, "task.job", assistantwire.ModelBinding{Provider: "launcher.cursor"})
	now := time.Now().UTC()
	task := fallbackTask(now)
	task.RunSessionID, task.RunLauncher = "", ""
	setTasks(c, task)

	if _, err := c.RunTask(task, now, now, false, false); !errors.Is(err, models.ErrScheduledLauncherUnsupported) {
		t.Fatalf("routine dispatch error = %v, want scheduled launcher refusal", err)
	}
	started, asked, _, _ := h.snapshot()
	sent, _ := h.sendRecords()
	if len(started) != 0 || len(sent) != 0 || len(asked) != 0 {
		t.Fatalf("preflight launched or sent work: starts=%v sends=%v fallback queries=%v", started, sent, asked)
	}
}

func TestScheduledFallbackFiltersMainChatOnlyLaunchers(t *testing.T) {
	f := newFakeHubST().withMachine()
	f.launcherList = []proto.Launcher{
		{Name: "cursor", Agent: "cursor", Source: "zshrc", Assistant: true},
		{Name: "cursor-alias", Agent: "cursor", Source: "zshrc", Assistant: true},
		{Name: "codex", Agent: "codex", Source: "zshrc"},
		{Name: "claude", Agent: "claude", Source: "zshrc"},
	}
	c := newTestServiceST(t, f)
	setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.cursor"})
	putTierProfiles(t, c, "economy", map[string]models.ModelTier{
		"dev": {CandidatePolicy: models.CandidatePolicyOrdered, Candidates: []models.TierCandidate{
			{Launcher: "cursor-alias"}, {Launcher: "codex"}, {Launcher: "cursor"}, {Launcher: "claude"},
		}},
	}, nil)
	for _, tier := range []string{"", "dev"} {
		got := c.FallbackLaunchers(t.Context(), tier, "server")
		var providers []string
		for _, b := range got {
			providers = append(providers, b.Provider)
		}
		if want := []string{"launcher.codex", "launcher.claude"}; !slices.Equal(providers, want) {
			t.Errorf("fallback for tier %q = %v, want %v", tier, providers, want)
		}
	}
}
