package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
)

func getRaw(t *testing.T, h http.Handler, method, target string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, target, nil)
	r.RemoteAddr = "127.0.0.1:43210"
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func decodeJSONObject(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode JSON %q: %v", string(body), err)
	}
	return out
}

func mapKeysSorted(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// signInTestStore provides settings + bus/manager identities in memory for sign-in identity tests.
type signInTestStore struct {
	*settingsStore
	mu     sync.Mutex
	idents map[string]db.BusIdentity
	byHash map[string]string
}

func newSignInTestStore() *signInTestStore {
	return &signInTestStore{settingsStore: &settingsStore{vals: map[string][]byte{}}, idents: map[string]db.BusIdentity{}, byHash: map[string]string{}}
}
func (s *signInTestStore) SaveBusIdentity(_ context.Context, b db.BusIdentity, tokenHash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.idents[b.ID] = b
	if tokenHash != "" {
		s.byHash[tokenHash] = b.ID
	}
	return nil
}
func (s *signInTestStore) BusIdentityByHash(_ context.Context, hash string) (*db.BusIdentity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.byHash[hash]; ok {
		if b, ok := s.idents[id]; ok {
			return &b, nil
		}
	}
	return nil, nil
}
func (s *signInTestStore) BusIdentities(context.Context) ([]db.BusIdentity, error) {
	out := make([]db.BusIdentity, 0, len(s.idents))
	for _, b := range s.idents {
		out = append(out, b)
	}
	return out, nil
}
func (s *signInTestStore) DeleteBusIdentity(_ context.Context, id string) (bool, error) {
	_, ok := s.idents[id]
	delete(s.idents, id)
	return ok, nil
}
func (s *signInTestStore) BusIdentityByID(_ context.Context, id string) (*db.BusIdentity, error) {
	if b, ok := s.idents[id]; ok {
		return &b, nil
	}
	return nil, nil
}
func (s *signInTestStore) SeeBusIdentity(context.Context, string, *db.BusIdentity) error { return nil }
func (s *signInTestStore) RenameBusIdentity(_ context.Context, id, name string) (bool, error) {
	b, ok := s.idents[id]
	if !ok {
		return false, nil
	}
	b.Name = name
	s.idents[id] = b
	return true, nil
}
func (s *signInTestStore) AddManagerInstallCode(context.Context, string, db.ManagerInstallCode) error {
	return nil
}
func (s *signInTestStore) RedeemManagerInstallCode(context.Context, string, string) (*db.ManagerInstallCode, string, error) {
	return nil, "", nil
}
func (s *signInTestStore) ExpireManagerInstallCode(context.Context, string) (bool, error) {
	return false, nil
}
func (s *signInTestStore) ManagerInstallCodeByHash(context.Context, string) (*db.ManagerInstallCode, error) {
	return nil, nil
}
func (s *signInTestStore) PendingManagerInstalls(context.Context) ([]db.ManagerInstallCode, error) {
	return nil, nil
}

func TestSignInIdentityMinimalFieldsAndProtectedFiles(t *testing.T) {
	h := newTestHub(t)
	h.cfg.Name = "Private Home Hub"
	st := newSignInTestStore()
	h.store = st
	h.bus.idents = st
	mux := h.routes()
	master := h.cfg.Token

	// 1. Default built-in look with no custom name (and unrenamed seed): only assistant_name/look_id, avatars 404.
	if err := st.SaveBusIdentity(t.Context(), db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager, Name: defaultBuiltinMgrName}, "hash"); err != nil {
		t.Fatal(err)
	}
	w := getRaw(t, mux, http.MethodGet, signInIdentityPath, nil)
	obj := decodeJSONObject(t, w.Body.Bytes())
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" ||
		!reflect.DeepEqual(mapKeysSorted(obj), []string{"assistant_name", "look_id"}) ||
		obj["assistant_name"] != "Persona" || obj["look_id"] != "persona" {
		t.Fatalf("default identity: %d %q %+v", w.Code, w.Header().Get("Cache-Control"), obj)
	}
	for _, variant := range []string{"light", "dark"} {
		if w := getRaw(t, mux, http.MethodGet, signInAvatarPathPrefix+variant, nil); w.Code != http.StatusNotFound {
			t.Fatalf("default look %s avatar = %d, want 404", variant, w.Code)
		}
	}

	// 2. Choose an extension look (aurora: light/dark SVGs, accent colors, localized names).
	reportLooks(h, lookReport(t, exampleLooksDir(t)))
	if code, out := call(t, mux, http.MethodPut, "/api/v1/looks/current", master, `{"id":"aurora"}`); code != http.StatusOK {
		t.Fatalf("choose aurora: %d %+v", code, out)
	}
	wantCustomKeys := []string{"accent", "assistant_name", "avatar_dark", "avatar_light", "look_id", "look_rev"}
	for _, tc := range []struct{ lang, want string }{
		{"en-US,en;q=0.9", "Aurora"}, {"ja-JP,ja;q=0.9", "オーロラ"}, {"zh-CN,zh;q=0.9", "极光"},
	} {
		w := getRaw(t, mux, http.MethodGet, signInIdentityPath, map[string]string{"Accept-Language": tc.lang})
		got := decodeJSONObject(t, w.Body.Bytes())
		accent, ok := got["accent"].(map[string]any)
		if w.Code != http.StatusOK || !reflect.DeepEqual(mapKeysSorted(got), wantCustomKeys) ||
			got["assistant_name"] != tc.want || got["look_id"] != "aurora" || got["look_rev"] == "" ||
			!ok || !reflect.DeepEqual(mapKeysSorted(accent), []string{"dark", "light"}) ||
			accent["light"] != "#3f4fe0" || accent["dark"] != "#8c98ff" {
			t.Fatalf("identity (%s): %d %+v", tc.lang, w.Code, got)
		}
	}
	// Verify light and dark avatar files are served without auth with MIME/CSP/cache headers.
	custom := decodeJSONObject(t, getRaw(t, mux, http.MethodGet, signInIdentityPath, map[string]string{"Accept-Language": "en"}).Body.Bytes())
	lightURL, darkURL, rev := custom["avatar_light"].(string), custom["avatar_dark"].(string), custom["look_rev"].(string)
	if lightURL != signInAvatarPathPrefix+"light?rev="+rev || darkURL != signInAvatarPathPrefix+"dark?rev="+rev {
		t.Fatalf("unexpected avatar URLs: light=%q dark=%q rev=%q", lightURL, darkURL, rev)
	}
	lightResp, darkResp := getRaw(t, mux, http.MethodGet, lightURL, nil), getRaw(t, mux, http.MethodGet, darkURL, nil)
	if lightResp.Code != http.StatusOK || darkResp.Code != http.StatusOK ||
		lightResp.Header().Get("Content-Type") != "image/svg+xml" || darkResp.Header().Get("Content-Type") != "image/svg+xml" ||
		!strings.Contains(lightResp.Header().Get("Content-Security-Policy"), "sandbox") ||
		!strings.Contains(lightResp.Header().Get("Cache-Control"), "immutable") ||
		bytes.Equal(lightResp.Body.Bytes(), darkResp.Body.Bytes()) {
		t.Fatalf("avatar response mismatch: light=%d/%q dark=%d/%q", lightResp.Code, lightResp.Header(), darkResp.Code, darkResp.Header())
	}
	if stale := getRaw(t, mux, http.MethodGet, signInAvatarPathPrefix+"light?rev=stale", nil); stale.Code != http.StatusOK || stale.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("stale rev avatar: %d %q", stale.Code, stale.Header().Get("Cache-Control"))
	}

	// 3. All other look files and APIs stay protected without auth.
	for _, protected := range []string{
		"/api/v1/looks", "/api/v1/personas", "/api/v1/personas/aurora/looks/aurora/avatar.svg",
		"/api/v1/personas/aurora/looks/aurora/idle.png", "/api/v1/personas/aurora/persona.json", "/api/v1/personas/pebble/looks/pebble/avatar.svg",
	} {
		if resp := getRaw(t, mux, http.MethodGet, protected, nil); resp.Code != http.StatusUnauthorized {
			t.Errorf("unauthenticated %s: status %d, want 401", protected, resp.Code)
		}
	}
	for _, bad := range []string{"idle", "persona.json", "light/extra", "%2e%2e/pebble", ""} {
		if resp := getRaw(t, mux, http.MethodGet, signInAvatarPathPrefix+bad, nil); resp.Code != http.StatusNotFound {
			t.Errorf("invalid avatar variant %q: status %d, want 404", bad, resp.Code)
		}
	}
	dotDot := getRaw(t, mux, http.MethodGet, signInAvatarPathPrefix+"../pebble", nil)
	if dotDot.Code != http.StatusTemporaryRedirect {
		t.Errorf("dot-dot avatar path: status %d, want 307", dotDot.Code)
	} else if loc := dotDot.Header().Get("Location"); loc != "" {
		if follow := getRaw(t, mux, http.MethodGet, loc, nil); follow.Code != http.StatusUnauthorized {
			t.Errorf("dot-dot redirect target %s: status %d, want 401", loc, follow.Code)
		}
	}
	for _, p := range []string{signInIdentityPath, signInAvatarPathPrefix + "light"} {
		if w := getRaw(t, mux, http.MethodPost, p, nil); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s: status %d, want 405", p, w.Code)
		}
	}
	pubReq, pubW := httptest.NewRequest(http.MethodGet, signInIdentityPath, nil), httptest.NewRecorder()
	pubReq.RemoteAddr = "198.51.100.20:43210"
	if mux.ServeHTTP(pubW, pubReq); pubW.Code != http.StatusForbidden {
		t.Errorf("public plaintext %s: status %d, want 403", signInIdentityPath, pubW.Code)
	}

	// Look without a dark variant (pebble): /avatar/dark falls back to light.
	if code, out := call(t, mux, http.MethodPut, "/api/v1/looks/current", master, `{"id":"pebble"}`); code != http.StatusOK {
		t.Fatalf("choose pebble: %d %+v", code, out)
	}
	peb := decodeJSONObject(t, getRaw(t, mux, http.MethodGet, signInIdentityPath, map[string]string{"Accept-Language": "en"}).Body.Bytes())
	pebLight, pebDark := getRaw(t, mux, http.MethodGet, peb["avatar_light"].(string), nil), getRaw(t, mux, http.MethodGet, peb["avatar_dark"].(string), nil)
	if !reflect.DeepEqual(mapKeysSorted(peb), []string{"assistant_name", "avatar_dark", "avatar_light", "look_id", "look_rev"}) ||
		pebLight.Code != http.StatusOK || pebDark.Code != http.StatusOK || !bytes.Equal(pebLight.Body.Bytes(), pebDark.Body.Bytes()) {
		t.Fatalf("pebble fallback mismatch: %+v light=%d dark=%d", peb, pebLight.Code, pebDark.Code)
	}
	if code, out := call(t, mux, http.MethodPut, "/api/v1/looks/current", master, `{"id":"aurora"}`); code != http.StatusOK {
		t.Fatalf("re-choose aurora: %d %+v", code, out)
	}
	// 4. Renaming default manager overrides look name across all languages.
	if code, out := call(t, mux, http.MethodPatch, "/api/v1/managers/"+assistantwire.AssistantID, master, `{"name":"Nova"}`); code != http.StatusOK {
		t.Fatalf("rename default manager: %d %+v", code, out)
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		if got := decodeJSONObject(t, getRaw(t, mux, http.MethodGet, signInIdentityPath, map[string]string{"Accept-Language": lang}).Body.Bytes()); got["assistant_name"] != "Nova" {
			t.Fatalf("renamed assistant (%s): got %v, want Nova", lang, got["assistant_name"])
		}
	}
	// 5. Switching default manager follows new default manager's name.
	_ = st.SaveBusIdentity(t.Context(), db.BusIdentity{ID: "m-work01", Role: bus.RoleManager, Name: "Studio"}, "hash-2")
	h.ownersChanged()
	if code, out := call(t, mux, http.MethodPatch, "/api/v1/managers/m-work01", master, `{"default":true}`); code != http.StatusOK {
		t.Fatalf("switch default manager: %d %+v", code, out)
	}
	if got := decodeJSONObject(t, getRaw(t, mux, http.MethodGet, signInIdentityPath, map[string]string{"Accept-Language": "en"}).Body.Bytes()); got["assistant_name"] != "Studio" {
		t.Fatalf("switched default manager: got %v, want Studio", got["assistant_name"])
	}
	// 6. Reverse-proxy sub-path (X-Forwarded-Prefix) is preserved in avatar URLs.
	if prefixed := decodeJSONObject(t, getRaw(t, mux, http.MethodGet, signInIdentityPath, map[string]string{"X-Forwarded-Prefix": "/persona"}).Body.Bytes()); prefixed["avatar_light"] != "/persona"+signInAvatarPathPrefix+"light?rev="+rev {
		t.Fatalf("prefixed avatar_light = %v", prefixed["avatar_light"])
	}
}

func TestSignInIndexHTMLInjectionAndCaching(t *testing.T) {
	h, st := newTestHub(t), newSignInTestStore()
	h.store, h.bus.idents = st, st
	webDir := filepath.Join(h.cfg.dir, "web")
	const sampleIndex = `<!doctype html><html><head><base href="/" /><link rel="icon" href="app-icon-64.png" type="image/png" media="(prefers-color-scheme: light)" /><link rel="icon" href="app-icon-dark-64.png" type="image/png" media="(prefers-color-scheme: dark)" /><link rel="manifest" href="manifest.webmanifest" /><meta name="apple-mobile-web-app-title" content="Persona" /><title>Persona</title></head><body><div id="root"></div></body></html>`
	const sampleManifest = `{"name":"Persona","short_name":"Persona"}`
	if err := os.MkdirAll(webDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte(sampleIndex), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webDir, "manifest.webmanifest"), []byte(sampleManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	mux, master := h.routes(), h.cfg.Token
	wDefault := getRaw(t, mux, http.MethodGet, "/", nil)
	etagDefault := wDefault.Header().Get("ETag")
	if wDefault.Code != http.StatusOK || etagDefault == "" || !strings.Contains(wDefault.Body.String(), `<title>Persona</title>`) ||
		!strings.Contains(wDefault.Body.String(), `<script id="persona-signin-identity" type="application/json">{"assistant_name":"Persona","look_id":"persona"}</script>`) {
		t.Fatalf("unexpected default index.html: %d %q %s", wDefault.Code, etagDefault, wDefault.Body.String())
	}
	if w304 := getRaw(t, mux, http.MethodGet, "/", map[string]string{"If-None-Match": etagDefault}); w304.Code != http.StatusNotModified {
		t.Fatalf("conditional GET /: got %d, want 304", w304.Code)
	}
	reportLooks(h, lookReport(t, exampleLooksDir(t)))
	if code, out := call(t, mux, http.MethodPut, "/api/v1/looks/current", master, `{"id":"aurora"}`); code != http.StatusOK {
		t.Fatalf("choose aurora: %d %+v", code, out)
	}
	if err := st.SaveBusIdentity(t.Context(), db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager, Name: `Mochi & </script><Friends>`}, "hash"); err != nil {
		t.Fatal(err)
	}
	h.managersChanged()
	wCustom := getRaw(t, mux, http.MethodGet, "/", map[string]string{"If-None-Match": etagDefault})
	bodyCustom := wCustom.Body.String()
	if wCustom.Code != http.StatusOK || !strings.Contains(bodyCustom, `<title>Mochi &amp; &lt;/script&gt;&lt;Friends&gt;</title>`) ||
		strings.Count(bodyCustom, "</script>") != 1 || !strings.Contains(bodyCustom, `href="api/v1/auth/identity/avatar/light?rev=`) {
		t.Fatalf("unexpected custom index.html: %d %s", wCustom.Code, bodyCustom)
	}
	if wMan := getRaw(t, mux, http.MethodGet, "/manifest.webmanifest", nil); wMan.Code != http.StatusOK || wMan.Body.String() != sampleManifest {
		t.Fatalf("manifest changed: %d %s", wMan.Code, wMan.Body.String())
	}
}

func TestMeshMemberMatchesCenterSignInIdentity(t *testing.T) {
	center := startTestHub(t, hubA, "Primary Hub", nil, nil)
	member := startTestHub(t, hubB, "Entry Hub", nil, nil)

	// Keep each connected manager's store and token, changing only its local name.
	setName := func(mh *testHub, name string) {
		t.Helper()
		ident := db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager, Name: name}
		if err := mh.h.busStore().SaveBusIdentity(t.Context(), ident, hashToken(mh.mgr.a.token)); err != nil {
			t.Fatal(err)
		}
		mh.h.managersChanged()
	}
	setName(center, "Astra")
	setName(member, "WrongLocalName")

	const sampleIndex = `<!doctype html><html><head><base href="/" /><link rel="icon" href="app-icon-64.png" type="image/png" media="(prefers-color-scheme: light)" /><link rel="icon" href="app-icon-dark-64.png" type="image/png" media="(prefers-color-scheme: dark)" /><link rel="manifest" href="manifest.webmanifest" /><meta name="apple-mobile-web-app-title" content="Persona" /><title>Persona</title></head><body><div id="root"></div></body></html>`
	for _, mh := range []*testHub{center, member} {
		webDir := filepath.Join(mh.h.cfg.dir, "web")
		if err := os.MkdirAll(webDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte(sampleIndex), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Only center has aurora; member has pebble chosen locally.
	dir := exampleLooksDir(t)
	reportLooks(center.h, lookReport(t, dir, "aurora"))
	reportLooks(member.h, lookReport(t, dir, "pebble"))
	if code, body := center.do(t, http.MethodPut, "/api/v1/looks/current", center.h.cfg.Token, `{"id":"aurora"}`); code != http.StatusOK {
		t.Fatalf("center choose aurora: %d %s", code, body)
	}
	if code, body := member.do(t, http.MethodPut, "/api/v1/looks/current", member.h.cfg.Token, `{"id":"pebble"}`); code != http.StatusOK {
		t.Fatalf("member choose pebble: %d %s", code, body)
	}

	// Pair member into center's group.
	joinAtCenter(t, member, center, center.id())

	// 1. Unauthenticated GET /api/v1/auth/identity on BOTH hubs returns the exact same center identity.
	fetchNoAuth := func(mh *testHub, target string) (int, http.Header, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, mh.srv.URL+target, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := mh.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, resp.Header, b
	}

	cCode, _, cBody := fetchNoAuth(center, signInIdentityPath)
	mCode, _, mBody := fetchNoAuth(member, signInIdentityPath)
	if cCode != http.StatusOK || mCode != http.StatusOK {
		t.Fatalf("identity status: center=%d (%s) member=%d (%s)", cCode, cBody, mCode, mBody)
	}
	cObj := decodeJSONObject(t, cBody)
	mObj := decodeJSONObject(t, mBody)
	if !reflect.DeepEqual(cObj, mObj) {
		t.Fatalf("member identity differs from center:\ncenter: %+v\nmember: %+v", cObj, mObj)
	}
	if cObj["assistant_name"] != "Astra" || cObj["look_id"] != "aurora" {
		t.Fatalf("unexpected center identity: %+v", cObj)
	}

	// 2. Unauthenticated avatar light/dark on member serves center's exact aurora still avatar bytes
	// even though member does not have aurora locally.
	for _, key := range []string{"avatar_light", "avatar_dark"} {
		u := cObj[key].(string)
		cc, _, cb := fetchNoAuth(center, u)
		mc, _, mb := fetchNoAuth(member, u)
		if cc != http.StatusOK || mc != http.StatusOK || !bytes.Equal(cb, mb) {
			t.Fatalf("%s mismatch: center=(%d, %dB) member=(%d, %dB)", key, cc, len(cb), mc, len(mb))
		}
	}

	// 3. Member's index.html SSR syncs center's identity via hubRecord and never leaks WrongLocalName or pebble.
	eventually(t, 10*time.Second, "member index.html reflects center Astra + aurora", func() bool {
		code, _, body := fetchNoAuth(member, "/")
		s := string(body)
		return code == http.StatusOK &&
			strings.Contains(s, `<title>Astra</title>`) &&
			strings.Contains(s, `"look_id":"aurora"`) &&
			!strings.Contains(s, "WrongLocalName") &&
			!strings.Contains(s, "pebble")
	})

	// 4. Switching center back to default look and renaming updates member's index.html and API too.
	if code, body := center.do(t, http.MethodPut, "/api/v1/looks/current", center.h.cfg.Token, `{"id":"persona"}`); code != http.StatusOK {
		t.Fatalf("center reset look: %d %s", code, body)
	}
	setName(center, defaultBuiltinMgrName)

	eventually(t, 10*time.Second, "member index.html reverts to default Persona branding", func() bool {
		code, _, body := fetchNoAuth(member, "/")
		s := string(body)
		return code == http.StatusOK &&
			strings.Contains(s, `<title>Persona</title>`) &&
			strings.Contains(s, `href="app-icon-64.png"`) &&
			strings.Contains(s, `"look_id":"persona"`)
	})
	mCode, _, mBody = fetchNoAuth(member, signInIdentityPath)
	mObj = decodeJSONObject(t, mBody)
	if mCode != http.StatusOK || mObj["assistant_name"] != "Persona" || mObj["look_id"] != "persona" {
		t.Fatalf("member reverted identity = %d %+v", mCode, mObj)
	}
}
