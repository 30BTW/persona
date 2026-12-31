package extmgr

import (
	"context"
	"fmt"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/workspacetarget/workspacetargettest"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/claimtest"
)

const workspaceURL = "/api/v1/extensions/example-lists/-/ui/lists/conversation/"
const workspaceResolve = `{"intent":` + listIntent + `}`

func workspaceSend(operation string) string {
	return `{"intent":` + listIntent + `,"operation_id":"` + operation + `","text":"Review"}`
}

func workspaceReplace(operation string, revision int64) string {
	return fmt.Sprintf(`{"revision":%d,`, revision) + workspaceSend(operation)[1:]
}

func TestWorkspaceHTTPFirstTurn(t *testing.T) {
	manager, _, _, store := workspaceTurnFixture(t)
	route := workspacetargettest.NewRoute(manager.routes(), "example-lists", "lists", manager.cfg.Token, listIntent)
	route.CheckFirstTurn(t, map[string]string{firstWorkspaceOp: deviceToken(firstWorkspaceOp, roleFull), otherWorkspaceOp: deviceToken(otherWorkspaceOp, roleFull)}, func(n int) { checkWorkspaceRows(t, store, n) })
}

func TestWorkspaceHTTPProtectedSpace(t *testing.T) {
	for _, domain := range []struct{ id, page, scope, space string }{
		{healthhost.ProviderID, "home", "health", "health"},
		{"space-conversations", "space", "space", "reading-room"},
	} {
		t.Run(domain.id, func(t *testing.T) {
			manager, ctx, _, store := workspaceTurnFixture(t)
			var revoke, restore, invalidate func()
			var track connector.SpaceBinding
			if domain.id == healthhost.ProviderID {
				base, claim, _, installed := newClaimedUpgradeHarness(t, claimedUpgradeOptions{})
				claim.ownership.Evidence = modapi.PackageEvidence{PackageVersion: installed.Record.Version, PackageDigest: installed.Record.PackageDigest}
				manager.extensions, manager.opts.Store = base.extensions, base.opts.Store
				manager.moduleSwitch.Store(base.moduleSwitch.Load())
				manager.opts.ClaimedModule = workspacetargettest.WithWorkspaceSpace(claim, healthhost.ClaimedModule(nil))
				proc := host.Start(ctx, host.Spec{ID: domain.id, Command: selfExecutable(), Env: []string{"PERSONA_TEST_PLUGIN=mcptools"}, CleanEnv: true, RPC: true, Startup: true})
				t.Cleanup(proc.Stop)
				waitLong(t, "claimed runtime ready", proc.Ready)
				manager.extensions.byID = map[string]*hubExtension{domain.id: {id: domain.id, proc: proc, recallNotBefore: installed.Record.InstalledAt, recordUpdatedAt: installed.Record.UpdatedAt}}
				revoke = func() { claim.ownership.State = modapi.ModuleOwnershipFrozen }
				restore = func() { claim.ownership.State = modapi.ModuleOwnershipClaimed }
				invalidate = func() { claim.ownership.Target.SpaceID = "other-storage" }
			} else {
				manifest := claimtest.Manifest(t, "../../../extensions/space-conversations/persona-extension.json")
				if err := manager.extensions.reg.AddHubJSON(manifest, nil, true); err != nil {
					t.Fatal(err)
				}
				source := manager.extensions.reg.GetExact(domain.id)
				track = workspacetargettest.RegisterTrack(t, store, source, domain.space)
				grants := source.Record.Granted.Hub
				revoke = func() { source.Record.Granted.Hub = nil }
				restore = func() { source.Record.Granted.Hub = grants }
				invalidate = func() { track = connector.SpaceBinding{} }
			}
			installed := manager.extensions.reg.GetExact(domain.id)
			if err := store.PutExtension(ctx, installed.Record); err != nil {
				t.Fatal(err)
			}
			turns := manager.opts.WorkspaceTurns().(startops.WorkspaceTurns).WithAuthority(manager, func(_ context.Context, slug string) (connector.SpaceBinding, bool) {
				return track, track.Space() == slug
			})
			manager.opts.WorkspaceTurns = func() WorkspaceTurns { return turns }
			route := workspacetargettest.NewRoute(manager.routes(), domain.id, domain.page, manager.cfg.Token, fmt.Sprintf(`{"scope":%q,"object_ref":"obj_7f2a"}`, domain.scope))
			route.CheckProtectedBinding(t, domain.space, firstWorkspaceOp, otherWorkspaceOp, func(root string) error {
				return store.PutSetting(ctx, "assistant.archived", map[string]time.Time{root: time.Now()})
			})
			revoke()
			t.Run("revoked", func(t *testing.T) { route.CheckUnavailable(t, firstWorkspaceOp) })
			restore()
			installed.Record.Enabled = false
			t.Run("disabled", func(t *testing.T) { route.CheckUnavailable(t, firstWorkspaceOp) })
			installed.Record.Enabled = true
			installed.Record.InstalledAt = installed.Record.InstalledAt.Add(time.Second)
			t.Run("reinstalled", func(t *testing.T) { route.CheckUnavailable(t, firstWorkspaceOp) })
			installed.Record.InstalledAt = installed.Record.InstalledAt.Add(-time.Second)
			invalidate()
			t.Run("invalid_space_policy", func(t *testing.T) { route.CheckUnavailable(t, firstWorkspaceOp) })
		})
	}
}

func TestWorkspaceHTTPAuthority(t *testing.T) {
	manager, _, _, store := workspaceTurnFixture(t)
	manager.opts.WorkspaceTurns = workspaceTurnHostWithList(store, "machine", "local", nil, apierr.ErrReconnecting)
	handler := manager.routes()
	paired := deviceToken("paired", roleFull)
	testDevices.Store(paired, principal{ID: "paired", Role: roleFull, Paired: true})
	issued := manager.extTokens.issue("example-lists", "Lists", nil)
	request := httptest.NewRequest("POST", workspaceURL+"resolve", strings.NewReader(workspaceResolve))
	request.Header.Set(extwire.HeaderRole, roleFull)
	request.Header.Set(extwire.HeaderOwner, "1")
	response := httptest.NewRecorder()
	manager.ServeHTTP(response, request)
	if response.Code != 403 {
		t.Fatalf("missing hub identity: %d", response.Code)
	}
	for _, token := range []string{deviceToken("", roleFull), deviceToken("reader", "answer"), paired, issued} {
		for action, payload := range map[string]string{"resolve": workspaceResolve, "send": workspaceSend(firstWorkspaceOp), "replace": workspaceReplace(firstWorkspaceOp, 1)} {
			if code, body := call(t, handler, "POST", workspaceURL+action, token, payload); code != 403 || body["conversation"] != nil || body["start_unavailable_reason"] != nil {
				t.Fatalf("unauthorized %s: %d %v", action, code, body)
			}
		}
	}
	bad := func(action, payload string) {
		t.Helper()
		if code, body := call(t, handler, "POST", workspaceURL+action, manager.cfg.Token, payload); code != 400 || body["conversation"] != nil {
			t.Fatalf("invalid %s: %d %v", action, code, body)
		}
	}
	for _, field := range []string{"owner", "installation", "session_id", "machine_id", "space_id", "system_prompt", "tools", "send_now"} {
		extra := `"` + field + `":"injected",`
		bad("send", `{`+extra+workspaceSend(firstWorkspaceOp)[1:])
		bad("resolve", `{"intent":{`+extra+listIntent[1:]+`}`)
	}
	bad("resolve", strings.Replace(workspaceResolve, "checklist", "unknown", 1))
	bad("resolve", `{"intent":{},`+workspaceResolve[1:])
	bad("resolve", workspaceResolve+`{}`)
	bad("resolve", workspaceSend(firstWorkspaceOp))
	bad("send", workspaceReplace(firstWorkspaceOp, 1))
	bad("send", workspaceSend("invalid"))
	bad("send", strings.Replace(workspaceSend(firstWorkspaceOp), "Review", " ", 1))
	bad("replace", workspaceSend(firstWorkspaceOp))
	bad("replace", workspaceReplace(firstWorkspaceOp, 0))
	bad("send", strings.Replace(workspaceSend(firstWorkspaceOp), "Review", strings.Repeat("x", 100<<10), 1))
	if code, _ := call(t, handler, "POST", strings.Replace(workspaceURL, "/lists/", "/other/", 1)+"resolve", manager.cfg.Token, workspaceResolve); code != 400 {
		t.Fatalf("undeclared page: %d", code)
	}
	checkWorkspaceRows(t, store, 0)
}

func TestWorkspaceHTTPStartUnavailableReasons(t *testing.T) {
	tests := []struct {
		reason    extwire.StartUnavailableReason
		machine   string
		launchers []assistantwire.ConfiguredLauncher
		listErr   error
	}{
		{reason: extwire.StartLauncherUnsupported, machine: "machine", launchers: []assistantwire.ConfiguredLauncher{{Launcher: proto.Launcher{Name: "local", Agent: "agy"}}}},
		{reason: extwire.StartMachineOffline, machine: "machine", listErr: apierr.ErrOffline},
		{reason: extwire.StartNodeReconnecting, machine: "machine", listErr: apierr.ErrReconnecting},
		{reason: extwire.StartNoDevice},
		{reason: extwire.StartLauncherUnavailable, machine: "machine"},
	}
	for _, status := range []string{"unbound", "invalidated"} {
		t.Run(status, func(t *testing.T) {
			manager, ctx, target, store := workspaceTurnFixture(t)
			handler := manager.routes()
			action, payload, rows := "send", workspaceSend(firstWorkspaceOp), 0
			var revision int64
			if status == "invalidated" {
				if _, binding, err := manager.SendWorkspaceFirstTurn(ctx, target, firstWorkspaceOp, "Review"); err != nil {
					t.Fatal(err)
				} else if err := manager.WorkspaceObjectDeleted(ctx, target, binding.revision); err != nil {
					t.Fatal(err)
				}
				_, _, current, err := manager.ResolveWorkspaceConversation(ctx, target)
				if err != nil || current <= 0 {
					t.Fatalf("invalidated revision: %d, %v", current, err)
				}
				revision = current
				action, payload, rows = "replace", workspaceReplace(otherWorkspaceOp, revision), 1
			}
			if code, body := call(t, handler, "POST", workspaceURL+"resolve", manager.cfg.Token, workspaceResolve); code != 200 ||
				body["start_available"] != true || body["start_unavailable_reason"] != nil {
				t.Fatalf("native Claude: %d %v", code, body)
			}
			for _, test := range tests {
				t.Run(string(test.reason), func(t *testing.T) {
					manager.opts.WorkspaceTurns = workspaceTurnHostWithList(store, test.machine, "local", test.launchers, test.listErr)
					code, resolved := call(t, handler, "POST", workspaceURL+"resolve", manager.cfg.Token, workspaceResolve)
					if code != 200 || resolved["status"] != status || resolved["revision"] != float64(revision) ||
						resolved["start_available"] != false || resolved["start_unavailable_reason"] != string(test.reason) || resolved["conversation"] != nil {
						t.Fatalf("resolve: %d %v", code, resolved)
					}
					code, rejected := call(t, handler, "POST", workspaceURL+action, manager.cfg.Token, payload)
					if code != 503 || rejected["code"] != "start_unavailable" || rejected["error"] == nil ||
						rejected["start_unavailable_reason"] != resolved["start_unavailable_reason"] || rejected["turn_id"] != nil {
						t.Fatalf("%s: %d %v", action, code, rejected)
					}
				})
			}
			checkWorkspaceRows(t, store, rows)
		})
	}
}

func TestWorkspaceHTTPRevokedDuringStartCheck(t *testing.T) {
	for action, payload := range map[string]string{"resolve": workspaceResolve, "send": workspaceSend(firstWorkspaceOp), "replace": workspaceReplace(firstWorkspaceOp, 1)} {
		t.Run(action, func(t *testing.T) {
			manager, _, target, store := workspaceTurnFixture(t)
			turns := startops.NewWorkspaceTurns(store, func(context.Context) (string, string) { return "machine", "local" },
				func(ctx context.Context, _ string) ([]assistantwire.ConfiguredLauncher, error) {
					if err := manager.extensions.reg.SetEnabled(ctx, target.installed.Record.ID, false, "test"); err != nil {
						t.Fatal(err)
					}
					return nil, apierr.ErrOffline
				}, nil, nil)
			manager.opts.WorkspaceTurns = func() WorkspaceTurns { return turns }
			code, body := call(t, manager.routes(), "POST", workspaceURL+action, manager.cfg.Token, payload)
			if code != 404 || body["code"] != "workspace_unavailable" || body["start_unavailable_reason"] != nil ||
				body["start_available"] != nil || body["conversation"] != nil {
				t.Fatalf("revoked %s: %d %v", action, code, body)
			}
			checkWorkspaceRows(t, store, 0)
		})
	}
}

func TestWorkspaceHTTPLifecycle(t *testing.T) {
	manager, ctx, target, store := workspaceTurnFixture(t)
	handler := manager.routes()
	post := func(action, payload string, want int, state string) map[string]any {
		t.Helper()
		code, body := call(t, handler, "POST", workspaceURL+action, manager.cfg.Token, payload)
		if _, space := body["space_id"]; space || code != want || body["status"] != state || (body["conversation"] != nil) != (state == "active" || state == "archived") {
			t.Fatalf("%s: %d %v, want %d %s", action, code, body, want, state)
		}
		return body
	}
	first := post("send", workspaceSend(firstWorkspaceOp), 200, "active")
	revision := int64(first["revision"].(float64))
	session := first["conversation"].(map[string]any)["sid"].(string)
	native := manager.opts.WorkspaceTurns
	manager.opts.WorkspaceTurns = workspaceTurnHostWithList(store, "machine", "local", nil, apierr.ErrOffline)
	if body := post("resolve", workspaceResolve, 200, "active"); body["start_available"] != false || body["start_unavailable_reason"] != nil {
		t.Fatalf("active discussion exposed an unrelated start reason: %v", body)
	}
	if err := store.PutSetting(ctx, "assistant.archived", map[string]time.Time{session: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if body := post("resolve", workspaceResolve, 200, "archived"); body["start_available"] != false || body["start_unavailable_reason"] != nil {
		t.Fatalf("archived discussion exposed an unrelated start reason: %v", body)
	}
	manager.opts.WorkspaceTurns = native
	post("send", workspaceSend(otherWorkspaceOp), 409, "archived")
	post("replace", workspaceReplace(otherWorkspaceOp, revision+1), 409, "archived")
	next := post("replace", workspaceReplace(otherWorkspaceOp, revision), 200, "active")
	if reflect.DeepEqual(next["conversation"], first["conversation"]) || !reflect.DeepEqual(next, post("replace", workspaceReplace(otherWorkspaceOp, revision), 200, "active")) {
		t.Fatal("replacement did not reserve exactly one new root")
	}
	if stale := post("send", workspaceSend(firstWorkspaceOp), 409, "active"); stale["turn_id"] != nil || !reflect.DeepEqual(stale["conversation"], next["conversation"]) {
		t.Fatalf("old receipt attributed to replacement: %v", stale)
	}
	if err := manager.WorkspaceObjectDeleted(ctx, target, int64(next["revision"].(float64))); err != nil {
		t.Fatal(err)
	}
	invalid := post("resolve", workspaceResolve, 200, "invalidated")
	const third = "07156a76-321a-46a6-87ac-d85d25f67022"
	post("send", workspaceSend(third), 409, "invalidated")
	fresh := post("replace", workspaceReplace(third, int64(invalid["revision"].(float64))), 200, "active")
	if err := manager.UnbindWorkspaceConversation(ctx, target, int64(fresh["revision"].(float64))); err != nil {
		t.Fatal(err)
	}
	post("resolve", workspaceResolve, 200, "unbound")
	post("send", workspaceSend("924d8bf5-68cf-42d7-a3c2-0c59460bf672"), 200, "active")
	if err := manager.extensions.reg.SetEnabled(ctx, target.installed.Record.ID, false, "test"); err != nil {
		t.Fatal(err)
	}
	if code, body := call(t, handler, "POST", workspaceURL+"resolve", manager.cfg.Token, workspaceResolve); code != 404 ||
		body["conversation"] != nil || body["start_unavailable_reason"] != nil {
		t.Fatalf("disabled installation: %d %v", code, body)
	}
}

func TestWorkspaceHTTPApprovedRefresh(t *testing.T) {
	fixture := writableWorkspace(t)
	manager := fixture.manager
	manager.extensions.h = manager
	runtime := &hubExtension{}
	manager.extensions.byID[fixture.target.installed.Record.ID] = runtime
	t.Cleanup(runtime.invalid.retire)
	if !slices.Contains(manager.report().Features, "extension_ui_conversation_v1") {
		t.Fatal("manager report omitted conversation support")
	}
	code, body := call(t, manager.routes(), "POST", workspaceURL+"resolve", manager.cfg.Token, workspaceResolve)
	if code != 200 || !reflect.DeepEqual(body["conversation"], map[string]any{"mid": fixture.root.MachineID, "sid": fixture.root.SessionID}) {
		t.Fatalf("tool binding differs from preflight: %d %v", code, body)
	}
	if result := fixture.call(fixture.ctx, workspaceRead, `{}`); result.IsError || result.Content[0].Text != exampleProjection {
		t.Fatalf("bound projection: %+v", result)
	}
	agents, only := manager.AgentTools(connector.WithWorkspaceDiscovery(fixture.ctx, fixture.root.MachineID, "ordinary"), true)
	for _, tool := range append(agents, only...) {
		if tool.Name == workspaceRead || tool.Name == workspaceApply || tool.Name == "sample_private" {
			t.Fatalf("ordinary Assistant acquired %s", tool.Name)
		}
	}
	durable := fixture.pendingChange(t)
	flush := func() []map[string]any {
		manager.extensions.tellInvalid(runtime, fixture.target.installed)
		return hubOf(manager).broadcastsOf("extension_ui")
	}
	if got := flush(); len(got) != 0 {
		t.Fatalf("refresh before approval: %v", got)
	}
	for range 2 {
		if _, err := manager.ExecuteDurableApproval(foreignResolutionCtx(), durable, workspaceAnswer(true)); err != nil {
			t.Fatal(err)
		}
		if got := flush(); len(got) != 1 || !reflect.DeepEqual(got[0], map[string]any{"type": "extension_ui", "extension": "example-lists", "id": "lists", "invalidate": true}) {
			t.Fatalf("expected one page-only refresh: %v", got)
		}
	}
	if fixture.provider.applied.Load() != 1 {
		t.Fatal("approval replay ran the connector twice")
	}
}
