//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/healthtell"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/proto"
)

const intakeTestID = "00000000-0000-4000-8000-000000000001"
const archiveTestID = "archive-batch-test"

// healthRouteRequests are the retired built-in Health module's routes: absent (404) when unclaimed,
// compat-forwarded to the claimed standalone extensions/health provider when claimed.
var healthRouteRequests = []struct{ method, path, body string }{
	{"GET", "/api/v1/assistant/health/items", ""},
	{"PUT", "/api/v1/assistant/health/items", `{"items":[],"revision":0}`},
	{"GET", "/api/v1/assistant/health/intake", ""},
	{"POST", "/api/v1/assistant/health/intake", `{"id":"` + intakeTestID + `","kind":"water"}`},
	{"DELETE", "/api/v1/assistant/health/intake/" + intakeTestID, ""},
	{"GET", "/api/v1/assistant/health/intake/changes", ""},
	{"POST", "/api/v1/assistant/health/intake/ui", `{"state":"{\"kind\":\"water\",\"days\":7}"}`},
	{"POST", "/api/v1/assistant/health/intake/import", ""},
	{"POST", "/api/v1/assistant/health/water/reminder", `{"reminder":"r","action":"snooze"}`},
	{"POST", "/api/v1/assistant/health/tell", `{"client_id":"module-tell-client","text":"note"}`},
	{"POST", "/api/v1/assistant/health/workouts", `{}`},
	{"POST", "/api/v1/assistant/health/archive/batches", ""},
	{"GET", "/api/v1/assistant/health/archive/batches/" + archiveTestID, ""},
	{"GET", "/api/v1/assistant/health/archive/changes", ""},
	{"GET", "/api/v1/assistant/health/archive/samples", ""},
	{"GET", "/api/v1/assistant/health/archive/status", ""},
	{"GET", "/api/v1/assistant/health/archive/settings", ""},
	{"PUT", "/api/v1/assistant/health/archive/settings", ""},
}

type healthTellModuleTestStore struct {
	*memStore
	healthtell.TellStore
}

func TestHealthFollowsItsModule(t *testing.T) {
	for _, claimed := range []bool{false, true} {
		t.Run(fmt.Sprintf("claimed=%v", claimed), func(t *testing.T) {
			f, st := healthHub(), &healthTellModuleTestStore{memStore: &memStore{}, TellStore: &healthTellMemStore{}}
			s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
			if claimed {
				newClaimedHealthExt(s)
			}
			if s.healthOn() != claimed || (scheduleHost{s: s}).SpaceDisabled(SpaceHealth) == claimed || (scheduleHost{s: s}).HealthWorkoutsDisabled() == claimed {
				t.Fatalf("Health authority or schedule gate mismatch with claimed = %v", claimed)
			}
			for _, pattern := range []string{
				"GET /api/v1/assistant",
				"GET /api/v1/assistant/memory",
				assistantwire.RouteHealthHistoryIntake,
				assistantwire.RouteHealthHistoryStrength,
				assistantwire.RouteHealthHistorySamples,
			} {
				if !slices.Contains(s.Routes(), pattern) {
					t.Fatalf("Core Health read route %s disappeared with claimed=%v", pattern, claimed)
				}
			}
			if w := intakeHTTP(s, "GET", "/api/v1/assistant?space=health", "", "full"); w.Code != http.StatusOK ||
				!strings.Contains(w.Body.String(), `"sleep-000-0000"`) || !strings.Contains(w.Body.String(), `"steps-000-0000"`) {
				t.Fatalf("Core Health conversation list with claimed=%v: %d %s", claimed, w.Code, w.Body)
			}
			if !claimed {
				for _, rq := range healthRouteRequests {
					if w := intakeHTTP(s, rq.method, rq.path, rq.body, "full"); w.Code != http.StatusNotFound {
						t.Errorf("%s %s = %d %s while unclaimed, want 404", rq.method, rq.path, w.Code, w.Body)
					}
				}
				if _, err := s.Start(context.Background(), StartParams{Space: SpaceHealth, Text: "how did I sleep?"}); err == nil {
					t.Error("starting a new Health conversation succeeded while unclaimed")
				}
				if got := s.healthPrompt(context.Background(), "server").Render(); strings.Contains(got, "`health_intake`") {
					t.Error("intake instructions remained without the retired module")
				}
				if _, err := s.healthTell().Tool(context.Background(), healthhost.ToolCall{Name: healthhost.Tool, Args: json.RawMessage(`{"action":"list"}`)}); err == nil {
					t.Error("health_intake ran while unclaimed")
				}
			}
			for _, name := range healthToolNames {
				listed := slices.ContainsFunc(s.ToolsFor(context.Background(), "server", "sleep-000-0000"), func(t proto.Tool) bool { return t.Name == name })
				if listed != claimed {
					t.Errorf("%s listed = %v with claimed = %v", name, listed, claimed)
				}
			}
		})
	}
}

// The push outbox keeps a water reminder's Health context while the hub is away.
func TestHealthWaterOutboxPreservesReminderContext(t *testing.T) {
	h := newOutboxHub(t)
	out := &memOutbox{}
	b := startOutboxManager(t, h, out)
	n := Notification{ID: "synthetic-reminder", Kind: assistantwire.NotifyHealthWater, Level: assistantwire.LevelP1,
		Title: "Time for some water", Health: &assistantwire.NotifyHealth{Reminder: "synthetic-reminder"}}
	res, err := b.NotifyRequest(context.Background(), NotifyRequest{Notification: n})
	if err != nil || !res.Queued || res.Devices != nil {
		t.Fatalf("offline: %+v %v", res, err)
	}
	items, err := out.OutboxItems(context.Background(), 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("outbox: %v %v", items, err)
	}
	var saved Notification
	if err := json.Unmarshal(items[0].Body, &saved); err != nil || saved.Health == nil || saved.Health.Reminder != n.Health.Reminder || saved.Level != assistantwire.LevelP1 || saved.RelatedKey != "" {
		t.Fatalf("queued context lost: %+v %v", saved, err)
	}
	h.up.Store(true)
	h.waitFor(t, []string{"push synthetic-reminder"})
}
