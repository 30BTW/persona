//go:build !persona_core_only && !persona_without_second_opinion

package secondopinionadapt_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	secondopinion "github.com/nwverse/persona/server/extensions/second-opinion"
	"github.com/nwverse/persona/server/internal/assistant/secondopinionadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
)

const reviewID = secondopinionadapt.ID

func TestMain(main *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == reviewID {
		if err := secondopinion.Run(context.Background(), "dev"); err != nil {
			panic(err)
		}
		return
	}
	extension.Official = extension.OfficialMarket{}
	builtinext.RegisterStandard(builtinext.StandardExtension{Module: reviewID, Subcommand: reviewID, Manifest: secondopinion.Manifest, Locales: secondopinion.Locales, Run: secondopinion.Run, EnabledByDefault: true})
	os.Exit(dbtest.Main(main))
}

type storedHost struct {
	*fakeHost
	store *db.DB
}

func (host storedHost) ReviewSettings() secondopinionadapt.Settings { return host.store }

func TestSecondOpinionHandoff(test *testing.T) {
	if os.Getenv(dbtest.Env) == "" {
		test.Skip(dbtest.Env + " not set")
	}
	ctx := test.Context()
	store, err := db.Open(ctx, os.Getenv(dbtest.Env), db.ManagerSet)
	checkReview(test, err)
	test.Cleanup(store.Close)
	checkReview(test, store.TruncateForTest(ctx))
	lease, err := store.AcquireManagerWriterLease(ctx, "review-test", 5*time.Minute)
	checkReview(test, err)
	store.SetWriterLease(lease)
	checkReview(test, store.PutSetting(ctx, "extension_sandbox", json.RawMessage(`{"seeded":true,"on":{"second-opinion":false}}`)))
	checkReview(test, store.PutSetting(ctx, secondopinionadapt.PolicySettingKey, json.RawMessage(`{"daily_limit":4,"provider_repo_allowlist":{"launcher.reviewer":["example.com/team/project"]}}`)))
	checkReview(test, store.PutSetting(ctx, "second_opinion.quota.v1", map[string]int{"project|2026-12-06": 1}))
	var calls atomic.Int32
	started, resume := make(chan struct{}), make(chan struct{})
	fake, _ := reviewFixture(test, func(out http.ResponseWriter, req *http.Request) {
		if calls.Add(1) == 4 {
			close(started)
			select {
			case <-resume:
			case <-req.Context().Done():
				return
			}
		}
		fmt.Fprintf(out, `{"model":"review-model","stop_reason":"end_turn","content":[{"type":"text","text":%q}]}`, `{"outcome":"no_blocking_found","summary":"Review complete","findings":[],"uncovered_scope":["deployment"]}`)
	})
	dir, err := os.MkdirTemp("", "so-")
	checkReview(test, err)
	test.Cleanup(func() { os.RemoveAll(dir) })
	config := &extmgr.Config{Listen: ":18660", Token: rand.Text(), PublicURL: "http://hub.example:18660"}
	config.ExtensionMarket.CAFile = reviewMarket(test, store, reviewPackage(test))
	var market marketClient
	var mux *http.ServeMux
	var client *secondopinionadapt.Client
	var stop func()
	start := func() {
		test.Helper()
		if stop != nil {
			stop()
		}
		var manager *extmgr.Manager
		mux = http.NewServeMux()
		client = secondopinionadapt.Bind(storedHost{fake, store}, func() any { return manager }, func(context.Context) i18n.Lang { return i18n.En }, func(pattern string, handler http.HandlerFunc) { mux.HandleFunc(pattern, handler) })
		manager = extmgr.New(extmgr.Options{
			Dir: dir, Config: config, Store: store, ScopedReview: client, Lang: func() i18n.Lang { return i18n.En },
			BuiltinBootstraps: map[string]extension.BuiltinBootstrap{reviewID: db.BootstrapDefaultOnBuiltin}, BuiltinModuleAliases: []string{reviewID},
		})
		market.host = manager
		run, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- manager.Run(run) }()
		stop = sync.OnceFunc(func() { cancel(); checkReview(test, <-done) })
		test.Cleanup(stop)
		select {
		case <-manager.Started():
		case <-time.After(15 * time.Second):
			test.Fatal("extension manager did not start")
		}
	}
	start()
	ready := func() {
		test.Helper()
		wait, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for !client.Available(wait) {
			select {
			case <-wait.Done():
				test.Fatalf("review extension unavailable: %v", wait.Err())
			case <-ticker.C:
			}
		}
	}
	ready()
	web := func(body string, status int) assistantwire.SecondOpinionResponse {
		test.Helper()
		req := httptest.NewRequestWithContext(ctx, "POST", assistantwire.SecondOpinionPath+"/review", strings.NewReader(body))
		req.Header.Set(assistantwire.RoleHeader, "full")
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, req)
		var report assistantwire.SecondOpinionResponse
		if out.Code != status || status == 200 && json.Unmarshal(out.Body.Bytes(), &report) != nil {
			test.Fatalf("review: %d want %d: %s", out.Code, status, out.Body)
		}
		return report
	}
	const plan = `{"kind":"plan","plan_id":"plan"}`
	web(`{"kind":"plan","plan_id":"plan","draft_tasks":[{},{}]}`, 400)
	web(`{"kind":"plan","plan_id":"plan","unknown":true}`, 400)
	web(`{"kind":"plan","plan_id":"unknown"}`, 404)
	web(`{"kind":"decision","todo_id":"decision","context_files":["file.txt"]}`, 400)
	first := web(plan, 200)
	if first.Cached || !first.AdvisoryOnly || first.Quota.Used != 2 || first.Quota.Limit != 4 || first.Summary != "Review complete" {
		test.Fatalf("legacy plan: %+v", first)
	}
	owner := connector.WithOwnerCaller(connector.WithToolCallScope(ctx, true, false))
	owner = connector.WithCallContext(owner, connector.CallContext{ConversationID: "conversation"})
	call := func(ctx context.Context, session, args string, assistant bool) assistantwire.SecondOpinionResponse {
		test.Helper()
		result := client.Call(ctx, "local", session, json.RawMessage(args), assistant)
		var report assistantwire.SecondOpinionResponse
		if result.IsError || len(result.Content) != 1 || json.Unmarshal([]byte(result.Content[0].Text), &report) != nil {
			test.Fatalf("review tool: %+v", result)
		}
		return report
	}
	if cached := call(owner, "conversation", plan, true); !cached.Cached || cached.OpinionID != first.OpinionID || calls.Load() != 1 {
		test.Fatalf("shared cache: %+v", cached)
	}
	agent := connector.WithToolCallScope(ctx, true, false)
	if !client.Call(agent, "local", "agent", json.RawMessage(plan), false).IsError {
		test.Fatal("agent could read an owner plan")
	}
	const decision = `{"kind":"decision","todo_id":"decision","context_files":["file.txt"]}`
	if report := call(agent, "agent", decision, false); len(report.ContextFiles) != 1 || report.Quota.Used != 3 {
		test.Fatalf("agent file review: %+v", report)
	}
	switchTo := func(state assistantwire.ModuleSwitchState) {
		test.Helper()
		checkReview(test, market.host.SwitchModuleAlias(ctx, assistantwire.ModuleSwitchUpdate{Module: reviewID, State: state}, "test"))
	}
	stopped := func() {
		test.Helper()
		var view assistantwire.ModuleSwitchView
		checkReview(test, market.host.ProjectModuleAliases(ctx, &view))
		if !slices.Contains(view.Disabled, reviewID) || slices.Contains(view.Loaded, reviewID) || !slices.Contains(view.HotReload, reviewID) {
			test.Fatalf("inactive review alias: %+v", view)
		}
		web(plan, 404)
		if client.Available(ctx) || !client.Call(owner, "local", "conversation", json.RawMessage(plan), true).IsError {
			test.Fatal("disabled alias remained active")
		}
	}
	start()
	ready()
	market.handoff(test)
	ready()
	if cached := web(plan, 200); !cached.Cached || cached.OpinionID != first.OpinionID {
		test.Fatalf("market handoff lost cache: %+v", cached)
	}
	if report := call(owner, "conversation", `{"kind":"plan","plan_id":"plan","force_refresh":true}`, true); report.Cached || report.Quota.Used != 4 {
		test.Fatalf("market review: %+v", report)
	}
	web(`{"kind":"plan","plan_id":"plan","force_refresh":true}`, 429)
	market.admin(test, "POST", reviewAdmin+"rollback", "{}", 200)
	ready()
	switchTo("disabled")
	stopped()
	start()
	stopped()
	switchTo("enabled")
	ready()
	if report := web(plan, 200); !report.Cached || report.Quota.Used != 4 || calls.Load() != 3 {
		test.Fatalf("rollback reset quota or cache: %+v", report)
	}
	client.RecordPlanOutcome(ctx, "plan", assistantwire.SecondOpinionActionApprovedAsIs, "edited-hash")
	outcome := fake.events[len(fake.events)-1]
	if outcome.Kind != "second_opinion_outcome" || outcome.Detail["stale"] != true || outcome.Detail["action"] != "edited" {
		test.Fatalf("incorrect adoption record: %+v", outcome)
	}
	fake.now = fake.now.Add(24 * time.Hour)
	_, err = client.SavePolicy(ctx, assistantwire.SecondOpinionPolicy{DailyLimit: 1})
	checkReview(test, err)
	if !client.Call(agent, "local", "agent", json.RawMessage(decision), false).IsError {
		test.Fatal("cached file review bypassed the revoked allowlist")
	}
	request := assistantwire.SecondOpinionRequest{Kind: "plan", PlanID: "plan", DraftTasks: []assistantwire.SecondOpinionDraftTask{{Prompt: "Edited plan"}}}
	completed := make(chan error, 1)
	go func() {
		report, err := client.Review(ctx, assistantwire.SecondOpinionCaller{FromHTTP: true}, request)
		if err == nil && (report.ContentHash == first.ContentHash || report.Quota.Used != 1) {
			err = fmt.Errorf("stale draft or daily quota: %+v", report)
		}
		completed <- err
	}()
	select {
	case <-started:
	case err := <-completed:
		test.Fatalf("review did not reach the model: %v", err)
	case <-time.After(10 * time.Second):
		test.Fatal("review did not start")
	}
	switchTo("disabled")
	web(plan, 404)
	switchTo("enabled")
	ready()
	web(`{"kind":"plan","plan_id":"plan","force_refresh":true}`, 429)
	close(resume)
	checkReview(test, <-completed)
	for _, keep := range []bool{true, false} {
		market.handoff(test)
		ready()
		market.admin(test, "DELETE", fmt.Sprintf("%s?keep_data=%t", reviewAdmin, keep), "", 200)
		stopped()
		start()
		stopped()
		if keep {
			switchTo("enabled")
			ready()
		}
	}
}
