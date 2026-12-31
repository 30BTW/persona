package workspacetarget_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/boundthread"
	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/workspacetarget"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

const (
	intent = `{"scope":"notes","object_ref":"obj_1234"}`
	first  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	second = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
)

type fixture struct {
	workspacetarget.Host
	modapi.ClaimedModulePolicy
	source *extension.Extension
	tracks []db.Track
	status modapi.InstallationProviderStatus
}

func (f *fixture) Contract() modapi.ClaimedModuleContract {
	return modapi.ClaimedModuleContract{ID: modapi.ModuleID(f.source.Record.ID)}
}
func (f *fixture) ModuleProviderStatus(context.Context) (modapi.InstallationProviderStatus, error) {
	return f.status, nil
}
func (f *fixture) WorkspaceSpace(modapi.InstallationProviderStatus) (string, bool) {
	if f.source.Record.ID == healthhost.ProviderID {
		b, ok := healthhost.Binding(f.status)
		return b.Space(), ok
	}
	return "private", true
}
func (f *fixture) Tracks(context.Context) ([]db.Track, error) { return f.tracks, nil }
func (f *fixture) VerifyWorkspaceTrack(ctx context.Context, b connector.SpaceBinding) bool {
	live, ok := f.track(ctx, b.Space())
	return ok && live == b && slices.Contains(f.source.Record.Granted.Hub, extension.ScopeSpaces) && b.Kind() == "notebook" && len(f.source.Manifest.TrackKinds()) == 1
}
func (f *fixture) VerifyWorkspace(ctx context.Context, row *db.ExtensionConversationBinding) (connector.SpaceBinding, error) {
	return f.Check(ctx, row)
}
func (f *fixture) track(_ context.Context, slug string) (connector.SpaceBinding, bool) {
	row := f.tracks[0]
	return connector.NewSpaceBinding(row.Slug, row.Kind, row.BoundExtension, row.BoundInstallation), row.Slug == slug
}

func newFixture(t *testing.T, store *db.DB, claimed bool) *fixture {
	t.Helper()
	return workspaceFixture(t, store, "example", claimed, !claimed)
}

func workspaceFixture(t *testing.T, store *db.DB, id string, claimed, tracked bool) *fixture {
	t.Helper()
	m := &extension.Manifest{ID: id, Version: "1.0.0", Permissions: extension.Permissions{Hub: []string{extension.ScopeSpaces}},
		Contributes:        map[string]json.RawMessage{"ui": json.RawMessage(`[{"id":"page","title":"Notes","placement":"extension_page"}]`)},
		ConversationScopes: []wire.ConversationScope{{ID: "notes", UI: []wire.WorkspaceUIID{"page"}, Operations: []wire.WorkspaceOperation{wire.WorkspaceOperationRead}}}}
	if tracked {
		m.Contributes["track_kinds"] = json.RawMessage(`[{"id":"notebook","title":"Notes","config":{"schema":1}}]`)
	}
	reg := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	if err := reg.AddHubJSON(m, nil, true); err != nil {
		t.Fatal(err)
	}
	src := reg.GetExact(id)
	now := time.Unix(1700000000, 123000)
	src.Record.InstalledAt, src.Record.UpdatedAt = now, now
	f := &fixture{source: src, tracks: []db.Track{{Slug: "private", Kind: "notebook", Template: "space", Revision: 1, BoundExtension: id, BoundInstallation: db.ExtensionInstallationScope(id, now)}}}
	var policy modapi.ClaimedModulePolicy
	if claimed {
		policy = f
		f.status = modapi.InstallationProviderStatus{Authority: modapi.ModuleOwnershipClaimed, Epoch: 2, Enabled: true, Matched: true, Active: true, Provider: &modapi.InstallationProvider{Extension: id, StorageKey: id, SpaceID: "space", InstallationGeneration: now.UnixMicro()}}
	}
	var reader any = f
	if store != nil {
		reader = store
		if err := store.PutExtension(t.Context(), src.Record); err != nil {
			t.Fatal(err)
		}
		if tracked {
			if err := store.InsertTrack(t.Context(), f.tracks[0]); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.Host = workspacetarget.New("manager", reg, reader, f, policy)
	return f
}

func (f *fixture) verify(ctx context.Context) (workspacetarget.VerifiedWorkspaceTarget, error) {
	return f.Verify(ctx, "owner", f.source, "page", json.RawMessage(intent))
}

func TestWorkspaceRequiresUniqueRegisteredSpace(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t, nil, false)
	if target, err := f.verify(ctx); err != nil || target.SpaceID() != "private" {
		t.Fatalf("registered space: %q, %v", target.SpaceID(), err)
	}
	other := f.tracks[0]
	other.Slug = "other"
	f.tracks = append(f.tracks, other)
	if target, err := f.verify(ctx); !errors.Is(err, workspacetarget.ErrUnavailable) || target.SpaceID() != "" {
		t.Fatal("ambiguous object selected a track")
	}
	f.tracks = nil
	if target, err := f.verify(ctx); !errors.Is(err, workspacetarget.ErrUnavailable) || target.SpaceID() != "" {
		t.Fatal("missing track downgraded to main")
	}
}

func TestWorkspaceClaimGeneration(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t, nil, true)
	target, err := f.verify(ctx)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := f.Scope(ctx, "owner", f.source, target, 0)
	if err != nil || scope.Policy.Space != "private" || target.SpaceID() != "private" {
		t.Fatalf("claim: %q, %v", target.SpaceID(), err)
	}
	f.status.Epoch++
	if _, err := f.Scope(ctx, "owner", f.source, target, 0); err == nil {
		t.Fatal("superseded claim")
	}
	f.status.Provider.InstallationGeneration++
	if target, err := f.verify(ctx); !errors.Is(err, workspacetarget.ErrUnavailable) || target.SpaceID() != "" {
		t.Fatal("another installation")
	}
	f.status.Active = false
	f.status.Provider.InstallationGeneration--
	if target, err := f.verify(ctx); !errors.Is(err, workspacetarget.ErrUnavailable) || target.SpaceID() != "" {
		t.Fatal("inactive claim")
	}
}

func TestOrdinaryWorkspaceHasNoSpaceID(t *testing.T) {
	manifest := &extension.Manifest{ID: "example", Version: "1.0.0",
		Contributes:        map[string]json.RawMessage{"ui": json.RawMessage(`[{"id":"page","title":"Notes","placement":"extension_page"}]`)},
		ConversationScopes: []wire.ConversationScope{{ID: "notes", UI: []wire.WorkspaceUIID{"page"}, Operations: []wire.WorkspaceOperation{wire.WorkspaceOperationRead}}}}
	reg := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	if err := reg.AddHubJSON(manifest, nil, true); err != nil {
		t.Fatal(err)
	}
	source := reg.GetExact(manifest.ID)
	source.Record.InstalledAt = time.Unix(1700000000, 0)
	h := workspacetarget.New("manager", reg, nil, nil, nil)
	target, err := h.Verify(t.Context(), "owner", source, "page", json.RawMessage(intent))
	if err != nil || target.Protected() || target.SpaceID() != "" {
		t.Fatalf("ordinary workspace: %q, %v", target.SpaceID(), err)
	}
}

func knownSpace(context.Context, string, string, bool) (string, bool) {
	return "private", true
}

func TestProtectedWorkspaceLifecycle(t *testing.T) {
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip("test database unavailable")
	}
	ctx := t.Context()
	store, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, action := range []string{"archive", "revoke", "reinstall", "replace", "claim", "settings", "track"} {
		t.Run(action, func(t *testing.T) {
			if err := store.TruncateForTest(ctx); err != nil {
				t.Fatal(err)
			}
			f := newFixture(t, store, action == "claim")
			target, err := f.verify(ctx)
			if err != nil {
				t.Fatal(err)
			}
			scope, err := f.Scope(ctx, "owner", f.source, target, 0)
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			turns := startops.NewWorkspaceTurns(store, func(context.Context) (string, string) { return "machine", "local" },
				func(context.Context, string) ([]assistantwire.ConfiguredLauncher, error) {
					return []assistantwire.ConfiguredLauncher{{Launcher: proto.Launcher{Name: "local", Agent: "claude", Source: "path"}}}, nil
				},
				func() string {
					n++
					if n == 1 {
						return "root-one"
					}
					return "root-two"
				}, nil).WithAuthority(f, f.track)
			receipt, err := turns.Admit(ctx, scope, "device", first, "Hello")
			if err != nil {
				t.Fatal(err)
			}
			status, root, revision, err := f.Resolve(ctx, "owner", f.source, target)
			receiptRoot := startops.TurnReceiptTarget(receipt)
			if err != nil || status != boundthread.StatusActive() || root == nil || receiptRoot == nil || *receiptRoot != *root {
				t.Fatalf("resolve: %v %v", root, err)
			}
			row, err := store.ClaimAssistantTurn(ctx)
			if err != nil || row == nil {
				t.Fatalf("claim: %v", err)
			}
			var old struct{ Workspace, Start, Handoff json.RawMessage }
			if err := json.Unmarshal(row.Input, &old); err != nil || old.Workspace != nil || old.Start != nil || old.Handoff != nil {
				t.Fatalf("legacy runner could dispatch %s", row.Input)
			}
			var queued struct {
				Protected *db.ExtensionTurnInput `json:"protected_workspace"`
			}
			if err := json.Unmarshal(row.Input, &queued); err != nil {
				t.Fatal(err)
			}
			in, err := startops.DecodeWorkspace(nil, queued.Protected, false)
			if err != nil || in.Revision != revision {
				t.Fatalf("missing pin: %v", err)
			}
			params, err := turns.Prepare(ctx, *in, first)
			if err != nil || params.Space != "private" || params.Main || params.NewSessionID != root.SessionID {
				t.Fatalf("prepare: %+v %v", params, err)
			}
			follow := func() error { return turns.CheckFollowup(ctx, root.MachineID, root.SessionID, knownSpace) }
			if err := follow(); err != nil {
				t.Fatal(err)
			}
			if other, err := store.ProtectedWorkspace(ctx, "other", root.SessionID); err != nil || other != nil {
				t.Fatalf("cross-machine binding: %v %v", other, err)
			}
			if err := turns.CheckFollowup(ctx, root.MachineID, root.SessionID, func(context.Context, string, string, bool) (string, bool) { return "", true }); err == nil {
				t.Fatal("accepted a main-space continuation")
			}
			stale := *in
			stale.Revision++
			if _, err := turns.Prepare(ctx, stale, first); err == nil {
				t.Fatal("stale revision accepted")
			}
			scope.ReplaceRevision = revision
			switch action {
			case "archive":
				if err := store.PutSetting(ctx, "assistant.archived", map[string]time.Time{root.SessionID: time.Now()}); err != nil {
					t.Fatal(err)
				}
				if state, ref, _, err := f.Resolve(ctx, "owner", f.source, target); err != nil || state != boundthread.StatusArchived() || ref == nil {
					t.Fatalf("archive read: %v", err)
				}
				if err := store.UnbindExtensionConversation(ctx, scope.Key, revision); !errors.Is(err, db.ErrExtensionBindingConflict) {
					t.Fatalf("archive unbound: %v", err)
				}
				if _, err := turns.Admit(ctx, scope, "device", second, "Replace"); !errors.Is(err, db.ErrExtensionBindingConflict) {
					t.Fatalf("archive replaced: %v", err)
				}
			case "revoke":
				f.source.Record.Granted.Hub = nil
			case "reinstall":
				f.source.Record.InstalledAt = f.source.Record.InstalledAt.Add(time.Microsecond)
			case "replace":
				if _, err := turns.Admit(ctx, scope, "device", second, "Replace"); err != nil {
					t.Fatal(err)
				}
			case "claim":
				f.status.Epoch++
			case "settings":
				if err := store.PutExtension(ctx, f.source.Record); err != nil {
					t.Fatal(err)
				}
			case "track":
				if err := store.InsertTrack(ctx, db.Track{Slug: "other", Kind: "notebook", Template: "space", BoundExtension: "example", BoundInstallation: scope.Key.InstallationScope}); err != nil {
					t.Fatal(err)
				}
			}
			if action != "archive" && action != "replace" {
				if _, ref, _, err := f.Resolve(ctx, "owner", f.source, target); err == nil || ref != nil {
					t.Fatal("revoked root remained visible")
				}
			}
			if _, err := turns.Prepare(ctx, *in, first); err == nil || follow() == nil {
				t.Fatal("stale dispatch or follow-up accepted")
			}
		})
	}
}
