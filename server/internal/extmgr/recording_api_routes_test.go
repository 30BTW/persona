package extmgr

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/recordinghost"
)

type apiRouteFixture struct {
	h        *Manager
	hp       *hubExtension
	upstream *httptest.Server
	hits     atomic.Int32
}

func newAPIRouteFixture(t *testing.T, apiItems string, respond ...http.HandlerFunc) *apiRouteFixture {
	t.Helper()
	fx := &apiRouteFixture{}
	fx.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fx.hits.Add(1)
		if len(respond) > 0 && respond[0] != nil {
			respond[0](w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = fmt.Fprintf(w, "extension %s %s escaped=%s device=%s role=%s forged=%s", r.Method, r.URL.Path, r.URL.EscapedPath(),
			r.Header.Get(extwire.HeaderDevice), r.Header.Get(extwire.HeaderRole), r.Header.Get("X-Persona-Forged"))
	}))
	t.Cleanup(fx.upstream.Close)

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "record"), []byte("#!/bin/sh\nexec "+exe+" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{
		"manifest_version": 1, "id": "recording-api", "name": "Recording API", "version": "1.0.0",
		"engines": {"plugin_protocol": 1},
		"runtime": {"command": {%q: "bin/record"}, "http": true},
		"activation_events": ["on_startup"],
		"contributes": {"api": %s}
	}`, runtime.GOOS+"-"+runtime.GOARCH, apiItems)
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	reg := extension.NewRegistry(dir, nil, nil, 0)
	p, err := reg.AddDev(dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	h := newTestManager(t)
	h.extensions = newExtensionsWith(h.cfg.dir, nil, h.logf, h)
	h.extensions.reg = reg
	target, _ := url.Parse(fx.upstream.URL)
	hp := &hubExtension{id: p.Record.ID, proc: &host.Proc{}, proxy: httputil.NewSingleHostReverseProxy(target)}
	h.extensions.byID[p.Record.ID] = hp
	mux := http.NewServeMux()
	core := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = fmt.Fprintf(w, "core %s %s", r.Method, r.URL.Path)
	}
	mux.HandleFunc("/api/v1/recordings", core)
	mux.HandleFunc("/api/v1/recordings/", core)
	h.apiMux = mux
	fx.h = h
	fx.hp = hp
	return fx
}

func recordingAPIRequest(method, path, role string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	if role != "" {
		r.Header.Set(extwire.HeaderRole, role)
	}
	r.Header.Set(extwire.HeaderDevice, "phone-1")
	r.Header.Set("X-Persona-Forged", "caller")
	return r
}

func TestDelegatedRecordingRoutesByMethodAndPath(t *testing.T) {
	fx := newAPIRouteFixture(t, `[
		{"id":"recordings-write","prefix":"recordings","routes":[
			"PUT /{id}", "POST /{id}/photos", "POST /{id}/stop", "GET /{id}/audio"
		],"receipts":[{"method":"PUT","path":"/{id}","kind":"recording_update"}]},
		{"id":"recordings-legacy","prefix":"recordings"},
		{"id":"assistant-socket","prefix":"assistant"}
	]`)

	for _, tc := range []struct {
		method, path string
		want         string
	}{
		{http.MethodPut, "/api/v1/recordings/r1", "extension"},
		{http.MethodPost, "/api/v1/recordings/r1/photos", "extension"},
		{http.MethodPost, "/api/v1/recordings/r1/stop", "extension"},
		// The KB's stored media reads never leave Core, even with a whole-prefix legacy item present.
		{http.MethodGet, "/api/v1/recordings/r1/photos", "core"},
		{http.MethodHead, "/api/v1/recordings/r1/photos", "core"},
		{http.MethodGet, "/api/v1/recordings/r1/photos/2", "core"},
		{http.MethodHead, "/api/v1/recordings/r1/photos/2", "core"},
		{http.MethodGet, "/api/v1/recordings/r1/artifacts", "core"},
		{http.MethodHead, "/api/v1/recordings/r1/artifacts", "core"},
		{http.MethodGet, "/api/v1/recordings/r1/artifacts/2", "core"},
		{http.MethodHead, "/api/v1/recordings/r1/artifacts/2", "core"},
	} {
		before := fx.hits.Load()
		w := httptest.NewRecorder()
		fx.h.ServeHTTP(w, recordingAPIRequest(tc.method, tc.path, roleFull))
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: status=%d body=%q", tc.method, tc.path, w.Code, w.Body.String())
		}
		body := w.Body.String()
		if !strings.HasPrefix(body, tc.want+" ") {
			t.Errorf("%s %s: body=%q, want %s handler", tc.method, tc.path, body, tc.want)
		}
		after := fx.hits.Load()
		if tc.want == "extension" {
			if after != before+1 || !strings.Contains(body, "device=phone-1 role=full forged=") || strings.Contains(body, "forged=caller") {
				t.Errorf("%s %s: hits %d→%d body=%q", tc.method, tc.path, before, after, body)
			}
		} else if after != before {
			t.Errorf("%s %s reached the extension despite the Core reservation", tc.method, tc.path)
		}
	}

	// The audio socket is authenticated first, then delegated without entering h.serving.
	w := httptest.NewRecorder()
	fx.h.ServeHTTP(w, recordingAPIRequest(http.MethodGet, "/api/v1/recordings/r1/audio", roleFull))
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Body.String(), "extension GET ") {
		t.Fatalf("audio socket: status=%d body=%q", w.Code, w.Body.String())
	}
	if got := fx.h.Serving(); got != 0 {
		t.Fatalf("Serving()=%d after the audio socket, want 0", got)
	}

	// Dictation is not a migratable recording route even though an extension reports the assistant prefix.
	assistantCalls := 0
	fx.h.opts.AssistantSocket = func(http.ResponseWriter, *http.Request) { assistantCalls++ }
	w = httptest.NewRecorder()
	fx.h.ServeHTTP(w, recordingAPIRequest(http.MethodGet, "/api/v1/assistant/dictation", roleFull))
	if assistantCalls != 1 || fx.hits.Load() != 4 {
		t.Fatalf("dictation: assistant calls=%d extension hits=%d", assistantCalls, fx.hits.Load())
	}

	// Invalid and guest identities are stopped before either handler.
	for _, role := range []string{"", "guest"} {
		before, assistantBefore := fx.hits.Load(), assistantCalls
		w = httptest.NewRecorder()
		fx.h.ServeHTTP(w, recordingAPIRequest(http.MethodGet, "/api/v1/recordings/r1/audio", role))
		if w.Code != http.StatusForbidden || fx.hits.Load() != before || assistantCalls != assistantBefore {
			t.Fatalf("role %q: status=%d hits=%d assistant=%d", role, w.Code, fx.hits.Load(), assistantCalls)
		}
	}

	// The report carries the method/path declarations to the hub.
	rep := fx.h.report()
	var routes []string
	for _, api := range rep.APIs {
		if api.Prefix == "recordings" && len(api.Routes) > 0 {
			routes = api.Routes
		}
	}
	if !slices.Contains(routes, "GET /{id}/audio") || !slices.Contains(routes, "PUT /{id}") {
		t.Fatalf("report routes = %v", routes)
	}
}

func TestLiteralRecordingRouteRequiresExactDeclaration(t *testing.T) {
	for _, tc := range []struct {
		name    string
		routes  string
		wantDay string
	}{
		{"wildcard only", `["PUT /{id}"]`, "core"},
		// The day-audio setting is a resident Core route even when an older manifest still declares it.
		{"exact declaration", `["PUT /{id}","PUT /day-audio-upload"]`, "core"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newAPIRouteFixture(t, `[{"id":"recordings-write","prefix":"recordings","routes":`+tc.routes+`}]`)
			serve := func(path string) *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				fx.h.ServeHTTP(w, recordingAPIRequest(http.MethodPut, path, roleFull))
				return w
			}

			before := fx.hits.Load()
			w := serve("/api/v1/recordings/day-audio-upload")
			if w.Code != http.StatusOK || !strings.HasPrefix(w.Body.String(), tc.wantDay+" ") {
				t.Fatalf("day-audio-upload: status=%d body=%q, want %s", w.Code, w.Body.String(), tc.wantDay)
			}
			if tc.wantDay == "core" && fx.hits.Load() != before {
				t.Fatal("wildcard PUT /{id} captured the literal Core route")
			}

			w = serve("/api/v1/recordings/rec-1")
			if w.Code != http.StatusOK || !strings.HasPrefix(w.Body.String(), "extension PUT ") {
				t.Fatalf("ordinary recording: status=%d body=%q", w.Code, w.Body.String())
			}
			w = serve("/api/v1/recordings/r%2F1")
			if w.Code != http.StatusOK || !strings.HasPrefix(w.Body.String(), "extension PUT ") ||
				!strings.Contains(w.Body.String(), "escaped=/api/v1/recordings/r%2F1") {
				t.Fatalf("escaped recording id: status=%d body=%q", w.Code, w.Body.String())
			}
		})
	}
}

func TestAudioSocketFallsBackWithoutExtension(t *testing.T) {
	fx := newAPIRouteFixture(t, `[{"id":"recordings-write","prefix":"recordings","routes":["GET /{id}/audio"]}]`)
	p := fx.h.extensions.reg.GetExact("recording-api")
	p.Record.Enabled = false
	calls := 0
	fx.h.opts.AssistantSocket = func(http.ResponseWriter, *http.Request) { calls++ }
	w := httptest.NewRecorder()
	fx.h.ServeHTTP(w, recordingAPIRequest(http.MethodGet, "/api/v1/recordings/r1/audio", roleFull))
	if calls != 1 || fx.hits.Load() != 0 {
		t.Fatalf("assistant calls=%d extension hits=%d", calls, fx.hits.Load())
	}
}

// Without a module runtime nobody can tell who owns an upload, so it is refused; the module's other writes go on.
func TestRecordingUploadRejectedWithoutModuleRuntime(t *testing.T) {
	fx := newAPIRouteFixture(t, `[{"id":"recordings-write","prefix":"recordings","routes":["PUT /{id}","PUT /{id}/title"]}]`)
	fx.hp.id = recordingExtensionID
	for path, want := range map[string]int{"rec-1": http.StatusServiceUnavailable, "rec-1/title": http.StatusOK} {
		w := httptest.NewRecorder()
		fx.h.ServeHTTP(w, recordingAPIRequest(http.MethodPut, "/api/v1/recordings/"+path, roleFull))
		if w.Code != want {
			t.Errorf("PUT %s: status=%d body=%s, want %d", path, w.Code, w.Body.String(), want)
		}
	}
}

type recordingHostPorts struct{ c2cHostPorts }

func (recordingHostPorts) HostSessionPort() any {
	return meetingsessionapp.NewPortAdapter(meetingsessionapp.NewService(nil), nil)
}

type liveRun struct{ testRuntimeInstances }

func (liveRun) InstanceGeneration(string) uint64 { return 1 }

type handoffGrants struct{ ref string }

func (g *handoffGrants) PutOwnerActionGrant(_ context.Context, ref string, _ db.RecordingOwnerAction) error {
	g.ref = ref
	return nil
}

func (*handoffGrants) ConsumeOwnerActionGrant(context.Context, string, string, string, string, string, string, string,
	time.Time) (db.RecordingOwnerActionClaim, error) {
	return db.RecordingOwnerActionClaim{}, nil
}

// serveRecordingHost puts the real recording runtime, with one live run, and the manager's own proxy in front of the
// fixture's upstream. It returns the run's token.
func (fx *apiRouteFixture) serveRecordingHost(t *testing.T, grants *handoffGrants) string {
	t.Helper()
	svc := recordinghost.New(fx.hp.id, fx.h.cfg.dir, recordinghost.WithInstances(liveRun{testRuntimeInstances{h: fx.h}}),
		recordinghost.WithOwnerActions(grants), recordinghost.WithProvider(func() recordinghost.HostPorts { return recordingHostPorts{} }))
	svc.Start()
	t.Cleanup(svc.Close)
	var spec host.Spec
	svc.BindRun(fx.hp.id, &spec)
	token := tokenFromEnv(spec.StartEnv(), "PERSONA_RECORDING_CAPTURE_TOKEN")
	fx.h.opts.Runtime = svc
	fx.hp.setProxy(fx.hp.id)
	upstream := strings.TrimPrefix(fx.upstream.URL, "http://")
	fx.hp.proxy.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r.URL.Host = upstream
		return http.DefaultTransport.RoundTrip(r)
	})
	return token
}

// The one-time ref of a handoff is made by the host after the caller's own X-Persona-* headers are gone, and reaches the
// extension. A caller's forged one never does. The audio socket gets the run's token through the same entry.
func TestRecordingCredentialsReachTheExtensionOnlyFromTheHost(t *testing.T) {
	const refHeader = "X-Persona-Recording-Owner-Action"
	var got http.Header
	fx := newAPIRouteFixture(t, `[{"id":"r","prefix":"recordings","routes":["POST /{id}/handoff","GET /{id}/audio"]}]`,
		func(_ http.ResponseWriter, r *http.Request) { got = r.Header.Clone() })
	grants := &handoffGrants{}
	token := fx.serveRecordingHost(t, grants)
	for _, tc := range []struct {
		name, method, path, role string
		ref                      bool
	}{
		{"the owner's handoff", http.MethodPost, "/api/v1/recordings/r1/handoff", roleFull, true},
		{"an extension's handoff", http.MethodPost, "/api/v1/recordings/r1/handoff", roleExtension, false},
		{"the audio socket", http.MethodGet, "/api/v1/recordings/r1/audio", roleFull, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, grants.ref = nil, ""
			r := recordingAPIRequest(tc.method, tc.path, tc.role)
			r.Body = io.NopCloser(strings.NewReader(`{"machine_id":"m1","session_id":"s1"}`))
			r.Header.Set(refHeader, "forged")
			if tc.role == roleExtension {
				r.Header.Set(extwire.HeaderExtension, "other")
			}
			w := httptest.NewRecorder()
			fx.h.ServeHTTP(w, r)
			if got == nil {
				t.Fatalf("the extension was not reached: %d %s", w.Code, w.Body.String())
			}
			if ref := got.Get(refHeader); ref != grants.ref || (ref != "") != tc.ref {
				t.Errorf("the extension got ref %q, the host issued %q, want one: %v", ref, grants.ref, tc.ref)
			}
			if auth := got.Get("Authorization"); auth != "Bearer "+token {
				t.Errorf("Authorization = %q, want the run's token", auth)
			}
		})
	}
}

// entryWithoutAdmission is a runtime entry that goes on without asking for admission.
type entryWithoutAdmission struct{ RuntimeSeams }

func (entryWithoutAdmission) ServeExtension(_ http.ResponseWriter, r *http.Request, _ string, _ host.Caller, _ host.Admission, next func(*http.Request)) {
	next(r)
}

// A selected writer that is not ready refuses every way in, whatever the runtime entry does.
func TestRecordingWriterNotReadyRefusesEveryRequest(t *testing.T) {
	fx := newAPIRouteFixture(t, `[{"id":"r","prefix":"recordings","routes":["PUT /{id}","PUT /{id}/title","GET /{id}/audio"]}]`)
	fx.hp.id = recordingExtensionID
	fx.serveRecordingHost(t, nil)
	fx.h.opts.RecordingRuntime = meetingbook.NewRecordingRuntime(true, meetingbook.WriterCandidate, nil)
	for _, entry := range []RuntimeSeams{fx.h.opts.Runtime, entryWithoutAdmission{}, nil} {
		fx.h.opts.Runtime = entry
		for path, method := range map[string]string{"r1": http.MethodPut, "r1/title": http.MethodPut, "r1/audio": http.MethodGet} {
			w := httptest.NewRecorder()
			fx.h.ServeHTTP(w, recordingAPIRequest(method, "/api/v1/recordings/"+path, roleFull))
			if w.Code != http.StatusServiceUnavailable || fx.hits.Load() != 0 {
				t.Errorf("%T %s %s: status %d, extension hits %d, want 503 and none", entry, method, path, w.Code, fx.hits.Load())
			}
		}
	}
}
