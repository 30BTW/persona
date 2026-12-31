package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
)

const conversationPreferencesTestPath = "/__health_compat/v1/preferences/conversation"

func startConversationPreferencesTest(t *testing.T, records *quickTellRecordHost, access healthapi.Access) (*service, *exttest.Host) {
	t.Helper()
	svc := newService(Options{Clock: fixedNowClock{}, Access: access})
	host := exttest.StartWith(t, manifest, exttest.Serve(t, svc.program()), func(p *wire.InitializeParams) {
		p.Hub.OwnerRef = "owner-test"
		p.Hub.InstallationRef = testRecordInstallationRef
		p.Granted.Storage = &wire.StoragePermission{Records: []string{"state"}}
	})
	host.Answer("storage.request", records.request)
	host.Answer("storage.records.get", records.get)
	host.Answer("storage.records.commit", records.commit)
	return svc, host
}

func renderConversationPreferencesHome(t *testing.T, host *exttest.Host, locale, platform string) wire.View {
	t.Helper()
	params := uiRequest(locale, "", "").UIParams
	params.Platform = platform
	var view wire.View
	if err := host.Call("ui.render", params, &view); err != nil {
		t.Fatal(err)
	}
	return view
}

func sendConversationPreferencesAction(host *exttest.Host, control *wire.RowControl, on bool, result *wire.ActionResult) error {
	params := uiRequest("en", "", control.Action.ID).UIParams
	params.Values = map[string]string{
		control.Name: strconv.FormatBool(on),
		"revision":   control.Action.Values["revision"],
	}
	return host.Call("ui.action", params, result)
}

func requireConversationPreferencesSnapshot(t *testing.T, svc *service, want conversationPreferences) {
	t.Helper()
	w := compatTestRequest(t, svc.compatHTTP(), http.MethodGet, conversationPreferencesTestPath, "", nil)
	body := fmt.Sprintf("{\"ongoing_main_chat\":%t,\"initialized\":%t,\"revision\":%d}\n",
		want.OngoingMainChat, want.Initialized, want.Revision)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" || w.Body.String() != body {
		t.Fatalf("GET status=%d body=%s, want %s", w.Code, w.Body, body)
	}
}

func TestConversationPreferencesLazyImport(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		want        conversationPreferences
	}{
		{"true", `{"enabled":true,"legacy_ongoing_chat":true}`, conversationPreferences{OngoingMainChat: true, Initialized: true, Revision: 1}},
		{"false", `{"enabled":true,"legacy_ongoing_chat":false}`, conversationPreferences{Initialized: true, Revision: 1}},
		{"absent", `{"enabled":true}`, conversationPreferences{}},
		{"null", `{"enabled":true,"legacy_ongoing_chat":null}`, conversationPreferences{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := newQuickTellRecordHost()
			svc, host := startConversationPreferencesTest(t, records, nil)
			var stateCalls, syncCalls atomic.Int32
			host.Answer("host.health.state", func(json.RawMessage) (any, error) {
				stateCalls.Add(1)
				return json.RawMessage(tc.state), nil
			})
			host.Answer("host.health.preferences.sync", func(json.RawMessage) (any, error) {
				syncCalls.Add(1)
				return nil, nil
			})
			requireConversationPreferencesSnapshot(t, svc, conversationPreferences{})
			if stateCalls.Load() != 0 {
				t.Fatal("compat GET consulted legacy state")
			}
			for range 2 {
				view := renderConversationPreferencesHome(t, host, "en", "web")
				control := rowByKey(t, &view, conversationPreferencesKey).Control
				if control == nil || control.On != tc.want.OngoingMainChat ||
					control.Action.Values["revision"] != strconv.FormatInt(tc.want.Revision, 10) {
					t.Fatalf("unexpected switch: %+v", control)
				}
				requireConversationPreferencesSnapshot(t, svc, tc.want)
			}
			if syncCalls.Load() != int32(tc.want.Revision) {
				t.Fatalf("sync calls = %d, want %d", syncCalls.Load(), tc.want.Revision)
			}
			if got := records.seq["state"]; got != tc.want.Revision {
				t.Fatalf("state writes = %d, want %d", got, tc.want.Revision)
			}
		})
	}
}

func TestConversationPreferencesExplicitChoiceWinsAfterRestart(t *testing.T) {
	records := newQuickTellRecordHost()
	svc, host := startConversationPreferencesTest(t, records, nil)
	host.Answer("host.health.state", func(json.RawMessage) (any, error) {
		return json.RawMessage(`{"legacy_ongoing_chat":true}`), nil
	})
	view := renderConversationPreferencesHome(t, host, "en", "web")
	control := rowByKey(t, &view, conversationPreferencesKey).Control
	if !control.On {
		t.Fatal("legacy choice did not set the initial switch")
	}
	var saved wire.ActionResult
	if err := sendConversationPreferencesAction(host, control, false, &saved); err != nil {
		t.Fatal(err)
	}
	want := conversationPreferences{Initialized: true, Revision: 2}
	requireConversationPreferencesSnapshot(t, svc, want)

	restarted, restartedHost := startConversationPreferencesTest(t, records, nil)
	restartedHost.Answer("host.health.state", func(json.RawMessage) (any, error) {
		return json.RawMessage(`{"legacy_ongoing_chat":true}`), nil
	})
	view = renderConversationPreferencesHome(t, restartedHost, "en", "web")
	if rowByKey(t, &view, conversationPreferencesKey).Control.On {
		t.Fatal("legacy true overrode the saved choice")
	}
	store := restarted.currentConversationPreferences()
	// Simulate an import that read the legacy value before the explicit save.
	got, created, err := store.CreateIfAbsent(t.Context(), true)
	if err != nil || created || got != want {
		t.Fatalf("CreateIfAbsent after explicit save = %+v, %v, %v", got, created, err)
	}
	requireConversationPreferencesSnapshot(t, restarted, want)
}

func TestConversationPreferencesConcurrentWrites(t *testing.T) {
	records := newQuickTellRecordHost()
	svc, host := startConversationPreferencesTest(t, records, nil)
	store := svc.currentConversationPreferences()
	if _, _, err := store.CreateIfAbsent(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	bothRead := make(chan struct{})
	var reads atomic.Int32
	host.Answer("storage.records.get", func(raw json.RawMessage) (any, error) {
		snapshot, err := records.get(raw)
		if reads.Add(1) == 2 {
			close(bothRead)
		}
		select {
		case <-bothRead:
			return snapshot, err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	type outcome struct {
		prefs conversationPreferences
		err   error
	}
	done := make(chan outcome, 2)
	for _, enabled := range []bool{true, false} {
		go func() {
			prefs, err := store.save(ctx, 1, enabled)
			done <- outcome{prefs, err}
		}()
	}
	first, second := <-done, <-done
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || first.prefs.Revision != 2 || !errors.Is(second.err, errConversationPreferencesRevision) {
		t.Fatalf("want one revision 2 and one conflict, got %+v and %+v", first, second)
	}
	requireConversationPreferencesSnapshot(t, svc, first.prefs)
}

func TestConversationPreferencesSaveNotifiesHostAfterCommit(t *testing.T) {
	for _, tc := range []struct {
		name, rpcCode string
		wantNotice    bool
	}{
		{name: "supported"},
		{name: "old hub", rpcCode: wire.ErrorCodeUnknownMethod},
		{name: "unsupported", rpcCode: wire.ErrorCodeUnsupported},
		{name: "method not found", rpcCode: "method_not_found"},
		{name: "temporarily unavailable", rpcCode: "unavailable", wantNotice: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := newQuickTellRecordHost()
			svc, host := startConversationPreferencesTest(t, records, nil)
			var calls atomic.Int32
			host.Answer("host.health.preferences.sync", func(raw json.RawMessage) (any, error) {
				calls.Add(1)
				if got, want := string(raw), `{"ongoing_main_chat":true,"revision":1}`; got != want {
					t.Errorf("sync payload = %s, want %s", got, want)
				}
				records.mu.Lock()
				row := records.records["state"]["conversation_preferences"]
				records.mu.Unlock()
				data, err := base64.StdEncoding.DecodeString(row.DataB64)
				if err != nil || string(data) != `{"ongoing_main_chat":true,"initialized":true,"revision":1}` {
					t.Errorf("sync ran before the state write, stored %s, %v", data, err)
				}
				if tc.rpcCode != "" {
					return nil, &ext.Error{Code: tc.rpcCode, Message: "sync not available"}
				}
				return nil, nil
			})
			view := renderConversationPreferencesHome(t, host, "en", "web")
			control := rowByKey(t, &view, conversationPreferencesKey).Control
			var result wire.ActionResult
			if err := sendConversationPreferencesAction(host, control, true, &result); err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 1 || (result.Toast != "") != tc.wantNotice {
				t.Fatalf("sync calls=%d, toast=%q", calls.Load(), result.Toast)
			}
			if saved := rowByKey(t, result.View, conversationPreferencesKey).Control; !saved.On || saved.Action.Values["revision"] != "1" {
				t.Fatalf("saved switch = %+v", saved)
			}
			requireConversationPreferencesSnapshot(t, svc, conversationPreferences{true, true, 1})

			var stale wire.ActionResult
			if err := sendConversationPreferencesAction(host, control, false, &stale); err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 1 || stale.Toast != text("en", "conversation_preferences.conflict") ||
				!rowByKey(t, stale.View, conversationPreferencesKey).Control.On {
				t.Fatalf("stale save did not recover to the committed view: %+v", stale)
			}
		})
	}
}

func TestCompatConversationPreferencesIsExactAndReadOnly(t *testing.T) {
	svc, _ := startConversationPreferencesTest(t, newQuickTellRecordHost(), nil)
	handler := svc.program().HTTP
	for _, tc := range []struct {
		name, method, suffix string
		markers              []string
		status               int
	}{
		{"valid", "GET", "", []string{"1"}, http.StatusOK},
		{"missing header", "GET", "", nil, http.StatusNotFound},
		{"wrong value", "GET", "", []string{"0"}, http.StatusNotFound},
		{"duplicates", "GET", "", []string{"1", "1"}, http.StatusNotFound},
		{"joined values", "GET", "", []string{"1,1"}, http.StatusNotFound},
		{"extra path", "GET", "/extra", []string{"1"}, http.StatusNotFound},
		{"put refused", "PUT", "", []string{"1"}, http.StatusMethodNotAllowed},
		{"head refused", "HEAD", "", []string{"1"}, http.StatusMethodNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, conversationPreferencesTestPath+tc.suffix, nil)
			for _, marker := range tc.markers {
				req.Header.Add("X-Persona-Health-Compat", marker)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("status=%d, want %d: %s", w.Code, tc.status, w.Body)
			}
		})
	}
}

func TestConversationPreferencesHomeContract(t *testing.T) {
	for _, tc := range []struct {
		locale, platform, title string
	}{
		{"en", "web", "Ongoing health conversation"},
		{"ja", "ios", "健康の会話を続ける"},
		{"zh-Hans", "android", "持续健康对话"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			_, host := startConversationPreferencesTest(t, newQuickTellRecordHost(), nil)
			view := renderConversationPreferencesHome(t, host, tc.locale, tc.platform)
			row := rowByKey(t, &view, conversationPreferencesKey)
			if row.Title != tc.title || row.Control == nil || row.Control.Kind != wire.RowControlKindSwitch ||
				row.Control.On || row.Control.Name != "ongoing_main_chat" || !view.NoCache {
				t.Fatalf("unexpected switch or view: %+v, %+v", row, view)
			}
			section := view.Sections[len(view.Sections)-1]
			for _, key := range []string{"home.settings", "conversation_preferences.title", "conversation_preferences.detail",
				"conversation_preferences.invalid", "conversation_preferences.conflict", "conversation_preferences.sync_unavailable"} {
				if messages[tc.locale][key] == "" {
					t.Errorf("missing %q", key)
				}
			}
			if len(section.Items) != 2 || section.Items[1].Text != messages[tc.locale]["conversation_preferences.detail"] {
				t.Fatalf("missing translated explanation: %+v", section)
			}
			raw, err := json.Marshal(view)
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckViewJSON(raw); err != nil {
				t.Fatal(err)
			}
			const budget = 8 << 10
			if len(raw) > budget {
				t.Fatalf("Health home = %d bytes, budget = %d bytes", len(raw), budget)
			}
			t.Logf("Health home wire.View = %d / %d bytes", len(raw), budget)
		})
	}

	t.Run("without write capability", func(t *testing.T) {
		svc, host := startConversationPreferencesTest(t, newQuickTellRecordHost(), healthapi.NoAccess)
		host.Answer("host.health.state", func(json.RawMessage) (any, error) {
			return json.RawMessage(`{"legacy_ongoing_chat":true}`), nil
		})
		view := renderConversationPreferencesHome(t, host, "en", "web")
		for _, section := range view.Sections {
			if section.Key == "conversation-settings" {
				t.Fatal("read-only view exposed a settings section")
			}
		}
		params := uiRequest("en", "", saveConversationPreferences).UIParams
		params.Values = map[string]string{"ongoing_main_chat": "true", "revision": "0"}
		err := host.Call("ui.action", params, nil)
		var rpcErr *ext.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != wire.ErrorCodePermissionDenied {
			t.Fatalf("forged save returned %v, want permission_denied", err)
		}
		requireConversationPreferencesSnapshot(t, svc, conversationPreferences{})
	})
}

func TestConversationPreferencesRejectsInvalidSave(t *testing.T) {
	svc, host := startConversationPreferencesTest(t, newQuickTellRecordHost(), nil)
	for _, values := range []map[string]string{
		{"revision": "0"},
		{"ongoing_main_chat": "true"},
		{"revision": "0", "ongoing_main_chat": "1"},
		{"revision": "-1", "ongoing_main_chat": "true"},
	} {
		t.Run(fmt.Sprint(values), func(t *testing.T) {
			params := uiRequest("en", "", saveConversationPreferences).UIParams
			params.Values = values
			err := host.Call("ui.action", params, nil)
			var rpcErr *ext.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != "invalid_params" {
				t.Fatalf("invalid save returned %v, want invalid_params", err)
			}
		})
	}
	requireConversationPreferencesSnapshot(t, svc, conversationPreferences{})
}
