package models_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type reconnectingIntegrationNode struct {
	pickNode
	machineName        string
	listed             atomic.Bool
	afterListDevices   atomic.Int32
	offlineAfterListed int32
	refreshErr         error
	listLaunchers      []proto.Launcher
	recoveryWaitSec    int
}

func (n *reconnectingIntegrationNode) Hello(ctx context.Context) (assistantwire.Hello, error) {
	h, err := n.Node.Hello(ctx)
	if n.recoveryWaitSec > 0 {
		h.Models.LauncherRecovery = map[string]assistantwire.LauncherRecovery{
			n.Machine: {WaitSeconds: n.recoveryWaitSec},
		}
	}
	return h, err
}

func (n *reconnectingIntegrationNode) DeviceCall(ctx context.Context, call assistantwire.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistantwire.DeviceDevicesList:
		online := true
		if n.offlineAfterListed > 0 && n.listed.Load() {
			if n.afterListDevices.Add(1) >= n.offlineAfterListed {
				online = false
			}
		}
		return json.Marshal(map[string]any{
			"complete": true,
			"devices": []assistantwire.Device{{
				ID:                 n.Machine,
				Name:               n.machineName,
				Online:             online,
				Reachable:          true,
				ModelConfiguration: true,
				ClaudeVersion:      "2.1.0",
			}},
		})
	case assistantwire.DeviceLaunchersList:
		var args map[string]any
		_ = json.Unmarshal(call.Params, &args)
		if args["refresh"] == true && n.refreshErr != nil {
			return nil, n.refreshErr
		}
		n.listed.Store(true)
		n.afterListDevices.Store(0)
		return json.Marshal(models.LauncherListing{Launchers: n.listLaunchers})
	}
	return n.pickNode.DeviceCall(ctx, call)
}

func assertReconnectingHTTP(t *testing.T, code int, raw []byte, wantMachine string) {
	t.Helper()
	if code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 (body: %s)", code, string(raw))
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("unmarshal: %v (raw: %s)", err, string(raw))
	}
	if body["code"] != devicewire.CodeNodeReconnecting || body["retryable"] != true || body["delivered"] != "none" {
		t.Fatalf("body = %v, want code=node_reconnecting retryable=true delivered=none", body)
	}
	if wantMachine != "" && body["machine_name"] != wantMachine {
		t.Fatalf("machine_name = %v, want %q (body: %v)", body["machine_name"], wantMachine, body)
	}
	if body["action"] == "connect_model" {
		t.Fatalf("must not emit connect_model action: %v", body)
	}
}

// SendParams (start.go:sendModel) must pass through node_reconnecting as 503 instead
// of converting it to a 400 badRequest when launcher recovery refresh fails on disconnect.
func TestSendModelPassesThroughNodeReconnectingAs503(t *testing.T) {
	store := &g.Store{}
	g.Put(t, store, settings.ProfileKey, map[string]any{"machine_id": "server", "main": "main", "launcher": "entry-alpha"})
	g.Put(t, store, models.ModelKey(models.PurposeMain), models.ModelRecord{
		Binding: assistantwire.ModelBinding{Provider: "launcher.entry-alpha"},
	})
	g.Put(t, store, models.DiscoveredOptInKey, map[string]any{
		"initialized": true,
		"enabled": []proto.DiscoveredOptInEntry{
			{Machine: "server", Launcher: "entry-alpha", Enabled: true},
			{Machine: "server", Launcher: "entry-other", Enabled: true},
		},
	})
	n := &reconnectingIntegrationNode{
		pickNode:        pickNode{g.Inventory("server", "main")},
		machineName:     "node-alpha",
		recoveryWaitSec: 1,
		refreshErr:      &rpc.Error{Code: devicewire.CodeNodeClosed, Message: "connection closed"},
		listLaunchers:   []proto.Launcher{{Name: "entry-other", Source: "zshrc"}},
	}
	n.Rows[0].Launcher = "entry-alpha"
	svc := assistant.New(assistant.Options{ID: "assistant", Hub: n, Store: func() assistant.Store { return store }})

	_, err := svc.SendParams(t.Context(), assistant.SendParams{
		MachineID: "server",
		SessionID: "main",
		Lang:      "en",
		Params:    map[string]any{"text": "hello"},
	})
	if err == nil {
		t.Fatal("expected node_reconnecting error from SendParams, got nil")
	}
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != devicewire.CodeNodeReconnecting {
		t.Fatalf("SendParams err = %T (%v), want *rpc.Error{Code:%q}", err, err, devicewire.CodeNodeReconnecting)
	}
	rec := httptest.NewRecorder()
	apierr.Call(rec, err)
	assertReconnectingHTTP(t, rec.Code, rec.Body.Bytes(), "node-alpha")
}

// PUT .../model and POST .../model/restore must pass through 503 node_reconnecting
// instead of downgrading to 400 or 500 when the target machine drops offline.
func TestModelPickAndRestoreRoutesPassThroughNodeReconnecting(t *testing.T) {
	t.Run("PUT /api/v1/assistant/conversations/{id}/model", func(t *testing.T) {
		store := &g.Store{}
		g.Put(t, store, settings.ProfileKey, map[string]any{"machine_id": "server", "main": "main", "launcher": "claude"})
		g.Put(t, store, models.DiscoveredOptInKey, map[string]any{
			"initialized": true,
			"enabled":     []proto.DiscoveredOptInEntry{{Machine: "server", Launcher: "entry-other", Enabled: true}},
		})
		n := &reconnectingIntegrationNode{
			pickNode:      pickNode{g.Inventory("server", "main")},
			machineName:   "node-alpha",
			listLaunchers: []proto.Launcher{{Name: "entry-other", Source: "zshrc"}},
			// Event-invalidated devicelist caching serves intermediate reads; ModelPickRefusal's final
			// live online guard is the single post-list devices.list call.
			offlineAfterListed: 1,
		}
		n.Rows[0].Launcher = "claude"
		svc := assistant.New(assistant.Options{ID: "assistant", Hub: n, Store: func() assistant.Store { return store }})

		r := g.HTTP(t.Context(), svc, "full", http.MethodPut, "/api/v1/assistant/conversations/main/model", `{"launcher":"entry-alpha"}`)
		assertReconnectingHTTP(t, r.Code, r.Body.Bytes(), "node-alpha")
		var body map[string]any
		_ = json.Unmarshal(r.Body.Bytes(), &body)
		wantMsg := i18n.T(i18n.Default, "apierr-apierr.computer_reconnecting", i18n.Args{"machine": "node-alpha"})
		if body["user_message"] != wantMsg {
			t.Fatalf("user_message = %q, want %q", body["user_message"], wantMsg)
		}
	})

	t.Run("POST /api/v1/assistant/conversations/{id}/model/restore", func(t *testing.T) {
		store := &g.Store{}
		g.Put(t, store, settings.ProfileKey, map[string]any{"machine_id": "server", "main": "main", "launcher": "claude"})
		g.Put(t, store, models.DiscoveredOptInKey, map[string]any{
			"initialized": true,
			"enabled": []proto.DiscoveredOptInEntry{
				{Machine: "server", Launcher: "entry-alpha", Enabled: true},
				{Machine: "server", Launcher: "entry-other", Enabled: true},
			},
		})
		g.Put(t, store, models.LaunchersZshrcKey, map[string][]proto.Launcher{
			"server": {{Name: "entry-alpha", Source: "zshrc"}},
		})
		g.Put(t, store, models.LastGoodKey, map[string]proto.LastGoodSpec{
			"main": {
				Machine: "server",
				Spec: proto.ExecutionSpec{
					Runtime: "claude",
					Channel: proto.ShellChannel("entry-alpha"),
				},
			},
		})
		n := &reconnectingIntegrationNode{
			pickNode:           pickNode{g.Inventory("server", "main")},
			machineName:        "node-alpha",
			listLaunchers:      []proto.Launcher{{Name: "entry-other", Source: "zshrc"}},
			offlineAfterListed: 1,
		}
		n.Rows[0].Launcher = "claude"
		svc := assistant.New(assistant.Options{ID: "assistant", Hub: n, Store: func() assistant.Store { return store }})

		r := g.HTTP(t.Context(), svc, "full", http.MethodPost, "/api/v1/assistant/conversations/main/model/restore", `{}`)
		assertReconnectingHTTP(t, r.Code, r.Body.Bytes(), "node-alpha")
	})
}

// When startMain validates a carried pick and the node drops offline right before
// refusal, start.go must retain the carried pick (not call dropCarriedPick) and
// return node_reconnecting instead of 400 PickError.
func TestStartMainRetainsCarriedPickOnNodeReconnecting(t *testing.T) {
	const handoffKey = "assistant.main_handoff"
	store := &g.Store{}
	g.Put(t, store, settings.ProfileKey, map[string]any{"machine_id": "server", "main": "", "launcher": "claude"})
	g.Put(t, store, models.DiscoveredOptInKey, map[string]any{
		"initialized": true,
		"enabled":     []proto.DiscoveredOptInEntry{{Machine: "server", Launcher: "entry-other", Enabled: true}},
	})
	g.Put(t, store, handoffKey, map[string]any{
		"from":       "old-main",
		"machine_id": "server",
		"until":      time.Now().Add(time.Hour),
		"pick":       map[string]any{"machine_id": "server", "launcher": "entry-alpha"},
	})
	n := &reconnectingIntegrationNode{
		pickNode:           pickNode{g.Inventory("server")},
		machineName:        "node-alpha",
		listLaunchers:      []proto.Launcher{{Name: "entry-other", Source: "zshrc"}},
		offlineAfterListed: 2,
	}
	svc := assistant.New(assistant.Options{ID: "assistant", Hub: n, Store: func() assistant.Store { return store }})

	_, err := svc.Start(t.Context(), assistant.StartParams{Main: true, Text: "hello"})
	if err == nil {
		t.Fatal("expected node_reconnecting error from Start, got nil")
	}
	var pe *models.PickError
	if errors.As(err, &pe) {
		t.Fatalf("node_reconnecting must not be wrapped as PickError: %v", pe)
	}
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != devicewire.CodeNodeReconnecting {
		t.Fatalf("Start err = %T (%v), want *rpc.Error{Code:%q}", err, err, devicewire.CodeNodeReconnecting)
	}

	var kept struct {
		Pick *models.ModelPick `json:"pick"`
	}
	if ok, serr := store.Setting(t.Context(), handoffKey, &kept); serr != nil || !ok || kept.Pick == nil || kept.Pick.Launcher != "entry-alpha" {
		t.Fatalf("carried pick was dropped on node_reconnecting: ok=%v err=%v kept=%+v", ok, serr, kept)
	}
}
