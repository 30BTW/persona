package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestWorkspaceManifest(t *testing.T) {
	if err := wire.ValidateJSON("Manifest", manifest); err != nil {
		t.Fatal(err)
	}
	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil || len(m.ConversationScopes) != 1 {
		t.Fatalf("conversation scopes: %+v, %v", m.ConversationScopes, err)
	}
	s := m.ConversationScopes[0]
	if s.ID != "space" || !slices.Equal(s.UI, []wire.WorkspaceUIID{"space"}) ||
		!slices.Equal(s.Operations, []wire.WorkspaceOperation{wire.WorkspaceOperationRead}) || len(s.Prompts) != 0 {
		t.Fatalf("unexpected declaration: %+v", s)
	}
}

func workspaceTrack(slug string) map[string]any {
	tr := spaceTrack(slug, "Reading")
	tr["template"] = "space"
	return tr
}

func panelRequest(ui, slug string) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Contribution: ui, State: slug, UIVersion: 6,
		ConversationPresentations: []wire.WorkspacePresentation{wire.WorkspacePresentationPanel}}}
}

func panelButton(t *testing.T, app *App, req *ext.UIRequest) *wire.Component {
	t.Helper()
	v, err := app.render(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	assertUniqueStreamActionIDs(t, req.Contribution, v)
	for _, section := range v.Sections {
		for _, item := range section.Items {
			if item.Action != nil && item.Action.ID == workspaceAction {
				return &item
			}
		}
	}
	return nil
}

func TestWorkspaceNavigation(t *testing.T) {
	app := (&fakeHub{tracks: []map[string]any{workspaceTrack("reading")}}).start(t)
	req := panelRequest("home", allValue)
	req.Action, req.Values = "switch", map[string]string{"space": "reading"}
	res, err := app.action(t.Context(), req)
	if err != nil || res.Push == nil || res.Push.UI != "space" || res.Push.State != "reading" {
		t.Fatalf("select: %+v, %v", res, err)
	}
	req.Contribution, req.State = res.Push.UI, res.Push.State
	req.Values["space"] = allValue
	res, err = app.action(t.Context(), req)
	if err != nil || res.Push == nil || res.Push.UI != "home" || res.Push.State != allValue {
		t.Fatalf("leave: %+v, %v", res, err)
	}
	req.Contribution, req.State, req.ConversationPresentations = "home", allValue, nil
	req.Values["space"] = "reading"
	res, err = app.action(t.Context(), req)
	if err != nil || res.Push != nil || res.View == nil || res.View.State != "reading" {
		t.Fatalf("legacy selection: %+v, %v", res, err)
	}
}

func TestWorkspaceMessagesFollowLocale(t *testing.T) {
	app := (&fakeHub{tracks: []map[string]any{workspaceTrack("reading")}}).start(t)
	for _, tc := range []struct {
		locale, buttonTitle, noticePrefix string
	}{
		{"en-US", "Open side conversation", "Couldn't open"},
		{"ja", "サイド会話を開く", "サイド会話を開けません"},
		{"zh-Hans", "打开侧边对话", "暂时无法打开"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			req := panelRequest("space", "reading")
			req.Locale = tc.locale
			if b := panelButton(t, app, req); b == nil || b.Title != tc.buttonTitle {
				t.Fatalf("missing panel button %q", tc.buttonTitle)
			}
			req.Action = workspaceAction
			res, err := app.action(t.Context(), req)
			if err != nil || res == nil || !strings.HasPrefix(res.Toast, tc.noticePrefix) {
				t.Fatalf("expected a localized refusal, got %+v, %v", res, err)
			}
		})
	}
}

func TestWorkspaceOpenAndResume(t *testing.T) {
	var previous wire.WorkspaceObjectRef
	for _, slug := range []string{"reading", "travel"} {
		hub := &fakeHub{tracks: []map[string]any{workspaceTrack(slug)}}
		app := hub.start(t)
		var ref wire.WorkspaceObjectRef
		for range 2 {
			req := panelRequest("space", slug)
			b := panelButton(t, app, req)
			if b == nil || b.Action.Submit {
				t.Fatalf("%s: expected a panel button independent of the new chat form", slug)
			}
			req.Action, req.Values = b.Action.ID, b.Action.Values
			res, err := app.action(t.Context(), req)
			if err != nil || res == nil || res.Conversation == nil {
				t.Fatalf("%s: open = %+v, %v", slug, res, err)
			}
			intent := res.Conversation
			if err := wire.Validate("ConversationIntent", intent); err != nil {
				t.Fatal(err)
			}
			if intent.Scope != "space" || intent.Presentation != wire.WorkspacePresentationPanel ||
				intent.ObjectRef == previous || ref != "" && intent.ObjectRef != ref {
				t.Fatalf("%s: unstable or shared intent %+v", slug, intent)
			}
			ref = intent.ObjectRef
			if err := wire.Validate("ActionResult", res); err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(intent)
			var fields map[string]string
			if err != nil || json.Unmarshal(raw, &fields) != nil || len(fields) != 3 ||
				fields["scope"] != "space" || fields["object_ref"] != ref.String() || fields["presentation"] != "panel" {
				t.Fatalf("unexpected intent fields: %s, %v", raw, err)
			}
		}
		previous = ref
		for _, call := range hub.called() {
			if !strings.HasPrefix(call, "GET ") {
				t.Fatalf("opening a panel must not send a message: %s", call)
			}
		}
	}
}

func TestWorkspaceUnavailable(t *testing.T) {
	other := workspaceTrack("travel")
	archived := workspaceTrack("archive")
	archived["archived"] = true
	for _, tc := range []struct {
		name  string
		field string
		value any
		extra map[string]any
	}{
		{name: "archived", field: "archived", value: true},
		{name: "builtin", field: "builtin", value: true},
		{name: "foreign kind", field: "kind", value: "other"},
		{name: "wrong template", field: "template", value: "other"},
		{name: "no revision", field: "revision", value: 0},
		{name: "stale selection", field: "slug", value: "travel"},
		{name: "ambiguous", extra: other},
		{name: "archived sibling", extra: archived},
		{name: "duplicate", extra: workspaceTrack("reading")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := workspaceTrack("reading")
			if tc.field != "" {
				tr[tc.field] = tc.value
			}
			hub := &fakeHub{tracks: []map[string]any{tr}}
			if tc.extra != nil {
				hub.tracks = append(hub.tracks, tc.extra)
			}
			assertPanelRefused(t, hub.start(t), panelRequest("space", "reading"))
		})
	}
	for _, slug := range []string{"", "all", "new", "health", "../reading", "bad_slug", " reading "} {
		app := (&fakeHub{tracks: []map[string]any{workspaceTrack(slug)}}).start(t)
		assertPanelRefused(t, app, panelRequest("space", slug))
	}
	app := (&fakeHub{tracks: []map[string]any{workspaceTrack("reading")}}).start(t)
	assertPanelRefused(t, app, panelRequest("home", "reading"))
	old := panelRequest("space", "reading")
	old.UIVersion = 3
	assertPanelRefused(t, app, old)
	for _, presentations := range [][]wire.WorkspacePresentation{nil, {wire.WorkspacePresentationPage}} {
		req := panelRequest("space", "reading")
		req.ConversationPresentations = presentations
		assertPanelRefused(t, app, req)
	}
}

func assertPanelRefused(t *testing.T, app *App, req *ext.UIRequest) {
	t.Helper()
	if b := panelButton(t, app, req); b != nil {
		t.Fatalf("unexpected panel button for %q: %+v", req.State, b)
	}
	req.Action, req.Values = "workspace", map[string]string{"slug": req.State, "revision": "1"}
	assertNoIntent(t, app, req)
}

func assertNoIntent(t *testing.T, app *App, req *ext.UIRequest) {
	t.Helper()
	res, err := app.action(t.Context(), req)
	if err != nil || res == nil || res.Toast == "" || res.Conversation != nil || res.OpenURL != "" || res.Push != nil {
		t.Fatalf("expected a refusal without navigation, got %+v, %v", res, err)
	}
}

func TestWorkspaceRechecksAccess(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/assistant/tracks":
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []any{workspaceTrack("reading")}})
			case "/api/v1/assistant/tracks/reading/conversations":
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":"track is not a space","scope":"spaces"}`))
			default:
				_, _ = w.Write([]byte(`{}`))
			}
		}))
		t.Cleanup(srv.Close)
		app := &App{client: NewClient(srv.URL, "test-token")}
		assertPanelRefused(t, app, panelRequest("space", "reading"))
	}
}

func TestWorkspaceStaleButton(t *testing.T) {
	tr := workspaceTrack("reading")
	hub := &fakeHub{tracks: []map[string]any{tr}}
	app := hub.start(t)
	req := panelRequest("space", "reading")
	b := panelButton(t, app, req)
	if b == nil {
		t.Fatal("missing workspace button")
	}
	req.Action, req.Values = b.Action.ID, b.Action.Values
	req.Contribution = "edit"
	assertNoIntent(t, app, req)
	req.Contribution = "space"
	req.State = "travel"
	assertNoIntent(t, app, req)
	req.State = "reading"
	req.Values["slug"] = "travel"
	assertNoIntent(t, app, req)
	req.Values["slug"] = "reading"
	tr["revision"] = 2
	assertNoIntent(t, app, req)
	tr["archived"] = true
	assertNoIntent(t, app, req)
	hub.tracks = nil
	assertNoIntent(t, app, req)
}

func TestWorkspaceInFlightRevocation(t *testing.T) {
	for _, reset := range []bool{false, true} {
		app := &App{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/assistant/tracks":
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []any{workspaceTrack("reading")}})
			case "/api/v1/assistant/tracks/reading/conversations":
				// A concurrent revocation supersedes this otherwise successful probe.
				if reset {
					app.cache.reset()
				} else {
					app.cache.invalidateSpace("reading")
				}
				_, _ = w.Write([]byte(`{"conversations":[]}`))
			default:
				t.Errorf("unexpected fallback: %s", r.URL.Path)
			}
		}))
		t.Cleanup(srv.Close)
		app.client = NewClient(srv.URL, "test-token")
		req := panelRequest("space", "reading")
		req.Action, req.Values = "workspace", map[string]string{"slug": "reading", "revision": "1"}
		assertNoIntent(t, app, req)
	}
}
