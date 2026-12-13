package integration_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/reviews"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestWeeklyReviewSettingThroughAssistant(test *testing.T) {
	if _, ok := builtinext.LookupProgram(reviews.WeeklyID); !ok || os.Getenv(dbtest.Env) == "" {
		test.Skip("requires the weekly review program and a test database")
	}
	ctx := test.Context()
	store, err := db.Open(ctx, os.Getenv(dbtest.Env), db.ManagerSet)
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(store.Close)
	if err := store.TruncateForTest(ctx); err != nil {
		test.Fatal(err)
	}
	lease, err := store.AcquireManagerWriterLease(ctx, "settings-test", time.Minute)
	if err != nil || lease == nil {
		test.Fatalf("writer lease: %v", err)
	}
	store.SetWriterLease(lease)
	if err := store.PutSetting(ctx, db.ModulesSettingKey, db.ModuleSwitch{Disabled: []string{reviews.WeeklyID}}); err != nil {
		test.Fatal(err)
	}
	hub := newBatchTestHub("en", false, assistant.Device{ID: "server", Online: true})
	service := newBatchService(test, hub, store)
	dir, err := os.MkdirTemp("", "review-")
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(func() { os.RemoveAll(dir) })
	market := extension.Official
	extension.Official = extension.OfficialMarket{}
	test.Cleanup(func() { extension.Official = market })
	host := extmgr.New(extmgr.Options{
		Dir: dir, Store: store, Config: &extmgr.Config{Listen: ":18660", Token: rand.Text(), PublicURL: "http://hub.example:18660"},
		Modules:              moduleswitch.Off(assistant.ReadModuleSwitch(ctx, store, test.Logf)...),
		BuiltinBootstraps:    map[string]extension.BuiltinBootstrap{reviews.WeeklyID: reviews.WeeklyBootstrap(true, time.UTC)},
		BuiltinModuleAliases: []string{reviews.WeeklyID},
	})
	service.SetExtensions(host)
	run, cancel := context.WithCancel(ctx)
	stopped := make(chan error, 1)
	go func() { stopped <- host.Run(run) }()
	test.Cleanup(func() {
		cancel()
		if err := <-stopped; err != nil {
			test.Error(err)
		}
	})
	select {
	case <-host.Started():
	case <-time.After(15 * time.Second):
		test.Fatal("extension host did not start")
	}
	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		req.Header.Set(assistant.RoleHeader, "full")
		req.Header.Set(assistantwire.ManagerHeader, assistantwire.AssistantID)
		response := httptest.NewRecorder()
		service.ServeHTTP(response, req)
		return response
	}
	checkSwitch := func(method, body string, enabled bool) {
		test.Helper()
		response := request(method, assistantwire.ModulesPath, body)
		var view assistantwire.ModuleSwitchView
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &view) != nil || !slices.Contains(view.HotReload, reviews.WeeklyID) ||
			slices.Contains(view.Disabled, reviews.WeeklyID) == enabled || slices.Contains(view.Loaded, reviews.WeeklyID) != enabled {
			test.Fatalf("module view: %d %s", response.Code, response.Body)
		}
	}
	get := func() proto.ToolResult {
		return callSettingsTool(ctx, service, "conversation", json.RawMessage(`{"action":"get","key":"assistant.weekly_review"}`))
	}
	checkSwitch("GET", "", false)
	if !get().IsError || request("GET", "/api/v1/weekly-reviews", "").Code != http.StatusOK {
		test.Fatal("disabled review must expose only history")
	}
	checkSwitch("PUT", `{"module":"weekly-review","state":"enabled"}`, true)
	checkSwitch("GET", "", true)
	checkSetting := func(want string) {
		test.Helper()
		result := get()
		var value assistantwire.WeeklyReviewSettings
		if result.IsError || len(result.Content) != 1 || json.Unmarshal([]byte(result.Content[0].Text), &value) != nil || value.Time != want {
			test.Fatalf("want %s, got %+v", want, result)
		}
	}
	const custom = `{"enabled":false,"weekday":2,"time":"14:30","call":"notify","sources":{"knowledge":false}}`
	for _, step := range []struct {
		value, before, after string
		allow                bool
	}{{custom, "17:00", "17:00", false}, {custom, "17:00", "14:30", true}, {"null", "14:30", "17:00", true}} {
		done := make(chan proto.ToolResult, 1)
		go func() {
			done <- callSettingsTool(ctx, service, "conversation", json.RawMessage(`{"action":"set","key":"assistant.weekly_review","value":`+step.value+`}`))
		}()
		card := awaitBatchCard(test, hub)
		if card.SessionID != "conversation" || !card.ExpiresAt.After(card.CreatedAt) || card.DecisionClass != proto.SettingDecisionClass(reviews.WeeklySetting, "set", false) ||
			card.ToolName != "persona_settings" || card.Kind != proto.IxPermission || !strings.Contains(string(card.ToolInput), reviews.WeeklySetting) || !strings.Contains(card.Summary, "14:30") {
			test.Fatalf("wrong approval card: %+v", card)
		}
		checkSetting(step.before)
		answerCard(test, ctx, service, card.ID, step.allow)
		if result := <-done; result.IsError && step.allow {
			test.Fatalf("approved write: %+v", result)
		}
		checkSetting(step.after)
	}
}
