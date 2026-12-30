package httpauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/db"
)

const (
	managementPath = "/api/v1/auth/readonly-sessions"
	probeBody      = `{"profile":"probe","label":"web-public-probe","ttl":"4h","scopes":[]}`
)

type probeFixture struct {
	management *http.ServeMux
	ingress    http.Handler
	sessions   ProbeSessions
	store      func() TokenStore
	enabled    atomic.Bool
	dispatches atomic.Int32
}

func newProbeFixture(t *testing.T) *probeFixture {
	t.Helper()
	store := &readOnlyStubStore{}
	f := &probeFixture{management: http.NewServeMux(), store: func() TokenStore { return store }}
	f.enabled.Store(true)
	t.Cleanup(f.sessions.Stop)
	var nonce atomic.Uint64
	d := ReadOnlyDeps{
		Probes: &f.sessions, SessionsAllowed: f.enabled.Load,
		MasterLoopback: func(r *http.Request) bool {
			return r.Header.Get("Authorization") == "Bearer synthetic-master" && r.RemoteAddr == "127.0.0.1:1234"
		},
		Store: func() TokenStore { return f.store() }, Mu: &sync.Mutex{},
		RandomHex: func(n int) string { return fmt.Sprintf("%0*x", 2*n, nonce.Add(1)) },
		HashToken: SHA256Hex, Logf: func(string, ...any) {},
		Revoked:           func(string) { t.Error("probe revoked a device") },
		DisconnectClients: func() { t.Error("probe disconnected ordinary clients") },
		SendRevocations:   func() { t.Error("probe broadcast a device revocation") },
	}
	RegisterReadOnlySessionRoutes(f.management, d)
	app := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f.dispatches.Add(1)
		http.Error(w, "application reached", http.StatusTeapot)
	})
	static := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	f.ingress = ProbeIngress(app, d.ProbeHandler(static))
	return f
}

func probeRequest(method, target, token, body string) *http.Request {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:1234"
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	r.Header.Set("Content-Type", "application/json")
	return r
}

func checkProbeRequest(t *testing.T, h http.Handler, r *http.Request, want int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s returned %d, want %d", r.Method, r.URL.Path, w.Code, want)
	}
	return w
}

func (f *probeFixture) mint(t *testing.T, body string) readOnlySessionCreated {
	t.Helper()
	w := checkProbeRequest(t, f.management, probeRequest("POST", managementPath, "synthetic-master", body), 200)
	var result readOnlySessionCreated
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	if w.Header().Get("Cache-Control") != "no-store" || result.Token == "" || result.ID == "" ||
		result.Role != "readonly" || result.Kind != "readonly" || string(fields["readonly"]) != "true" ||
		fields["isolated"] == nil || result.IssuedAt != result.CreatedAt.UnixMilli() ||
		result.ValidUntil != result.ExpiresAt.UnixMilli() || result.ValidUntil <= result.IssuedAt ||
		result.ValidUntil-result.IssuedAt > 14400000 {
		t.Fatal("invalid issuance contract")
	}
	return result
}

func TestProbeControlledIssuance(t *testing.T) {
	f := newProbeFixture(t)
	for _, token := range []string{"", "synthetic-device", "synthetic-reader", "synthetic-master"} {
		r := probeRequest("POST", managementPath, token, probeBody)
		if token == "synthetic-master" {
			r.RemoteAddr = "192.0.2.1:1234"
		}
		r.Header.Set("X-Persona-Admin", "true")
		checkProbeRequest(t, f.management, r, 403)
	}
	f.enabled.Store(false)
	checkProbeRequest(t, f.management, probeRequest("POST", managementPath, "synthetic-master", probeBody), 403)
	f.enabled.Store(true)

	store := newRenewalMemStore("synthetic", time.Now)
	a := newRenewalTestAdmin(t, 12, store, time.Now)
	if err := store.CreateAdminSession(t.Context(), db.AdminSession{
		IDHash: SHA256Hex("synthetic-cookie"), CSRF: "synthetic-csrf", ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	for _, csrf := range []string{"", "stale", "synthetic-csrf"} {
		r := newAdminRequest("POST", true, "__Host-persona_admin", "synthetic-cookie", csrf)
		r.URL.Path = managementPath
		r.Body = io.NopCloser(strings.NewReader(probeBody))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		req, handled, allowed := a.TryReadOnlyAuth(w, r)
		if !handled || allowed != (csrf == "synthetic-csrf") {
			t.Fatal("incorrect admin admission")
		}
		if !allowed {
			if w.Code != 403 {
				t.Fatalf("csrf status %d", w.Code)
			}
			continue
		}
		checkProbeRequest(t, f.management, req, 200)
	}

	for _, fields := range []string{
		`"scopes":["health"]`, `"scopes":["usage"]`, `"scopes":["unknown"]`, `"scopes":null`, `"ttl":"1h"`,
		`"scopes":[],"label":"alternate"`, `"scopes":[],"role":"full"`, `"scopes":[],"kind":"web"`,
		`"scopes":[],"isolated":true`, `"scopes":[],"isolated":false`, `"scopes":[],"profile":""`,
		`"scopes":["health"],"Scopes":[]`, `"scopes":["usage"],"\u017fcopes":[]`, `"scopes":[],"ttl":"-1s"`, `"scopes":[],"ttl":"0s"`,
		`"scopes":[],"ttl":"4h1ns"`, `"scopes":[],"ttl_seconds":14401`,
		// Multiplication by time.Second would wrap this back to one second.
		fmt.Sprintf(`"scopes":[],"ttl_seconds":%d`, int64(1)<<55+1),
		`"scopes":[],"ttl_seconds":0`, `"scopes":[],"ttl_seconds":60,"ttl":"1m"`,
	} {
		checkProbeRequest(t, f.management, probeRequest("POST", managementPath, "synthetic-master", `{"profile":"probe",`+fields+`}`), 400)
	}
	for _, body := range []string{`{"isolated":true}`, `{"profile":"other"}`, probeBody + `{}`} {
		checkProbeRequest(t, f.management, probeRequest("POST", managementPath, "synthetic-master", body), 400)
	}
	created := f.mint(t, probeBody)
	if !created.Isolated || created.Label != probeLabel || created.Scopes == nil || len(created.Scopes) != 0 ||
		created.ValidUntil-created.IssuedAt != 14400000 {
		t.Fatal("probe attributes not forced")
	}
	f.enabled.Store(false)
	checkProbeRequest(t, f.ingress, probeRequest("GET", probeSelf, created.Token, ""), 403)
}

func assertProbeStatus(t *testing.T, raw []byte, created readOnlySessionCreated, hello bool) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"role": `"readonly"`, "kind": `"readonly"`, "read_only": "true", "scopes": "[]", "isolated": "true", "features": "[]",
		"expires_at": fmt.Sprintf("%q", created.ExpiresAt.Format(time.RFC3339Nano)), "validUntil": fmt.Sprint(created.ValidUntil)}
	if hello {
		want["type"] = `"hello"`
	}
	if len(fields) != len(want) {
		t.Fatal("unexpected probe metadata")
	}
	for k, v := range want {
		if string(fields[k]) != v {
			t.Fatalf("wrong probe field %s", k)
		}
	}
}

func TestProbeIngressNeverDispatchesBusinessRoutes(t *testing.T) {
	f := newProbeFixture(t)
	c := f.mint(t, probeBody)
	for _, method := range []string{"GET", "HEAD"} {
		for _, target := range []string{"/", "/index.html", "/assets/shell.js", "/assets/shell.css"} {
			checkProbeRequest(t, f.ingress, probeRequest(method, target, c.Token, ""), 204)
		}
	}
	w := checkProbeRequest(t, f.ingress, probeRequest("GET", probeSelf, c.Token, ""), 200)
	assertProbeStatus(t, w.Body.Bytes(), c, false)
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("cacheable probe status")
	}
	checkProbeRequest(t, f.ingress, probeRequest("HEAD", probeSelf, c.Token, ""), 200)
	checkProbeRequest(t, f.ingress, probeRequest("GET", probeSelf+"?token="+c.Token, "", ""), 200)
	checkProbeRequest(t, f.ingress, probeRequest("GET", probeSelf, c.Token+"x", ""), 401)

	// Exercise every registered route, including public routes and manager relays.
	routes, err := os.ReadFile("../testdata/route_scopes.txt")
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]bool{}
	for line := range strings.SplitSeq(string(routes), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] == "#" {
			continue
		}
		parts := strings.Split(fields[len(fields)-1], "/")
		for i, part := range parts {
			if strings.HasPrefix(part, "{") {
				parts[i] = "sample"
			}
		}
		paths["/"+strings.TrimPrefix(strings.Join(parts, "/"), "/")] = true
	}
	if !paths["/api/v1/machines"] || !paths["/api/v1/sessions"] {
		t.Fatal("missing route inventory")
	}
	for _, target := range []string{"/api/v1/sessions/m/s/snapshot", "/api/v1/events", "/api/v1/files", "/api/v1/knowledge",
		"/api/v1/extensions/sample/data", "/api/v1/assistant/directions/tree", "/api/v1/future", "/assets/../secret.js",
		"/assets/%2e%2e%2fsecret.js", "/assets/private.json", probeSelf + "/extra", "/api/v1/%77s", probeSelf} {
		paths[target] = true
	}
	for target := range paths {
		for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
			if (method == "GET" || method == "HEAD") && (target == "/" || target == probeSelf) || method == "GET" && target == "/api/v1/ws" {
				continue
			}
			r := probeRequest(method, target+"?isolated=false&scopes=usage", c.Token, "")
			r.Header.Set("X-Persona-Admin", "true")
			r.Header.Set("X-Persona-Isolated", "false")
			checkProbeRequest(t, f.ingress, r, 403)
		}
	}
	if f.dispatches.Load() != 0 {
		t.Fatal("probe reached application")
	}
	r := probeRequest("GET", probeSelf+"?isolated=true", "synthetic-reader", "")
	r.Header.Set("X-Persona-Isolated", "true")
	checkProbeRequest(t, f.ingress, r, http.StatusTeapot)
	if f.dispatches.Load() != 1 {
		t.Fatal("ordinary request intercepted")
	}
}

func TestProbeRotationAndOrdinaryQuota(t *testing.T) {
	f := newProbeFixture(t)
	for i := range ReadOnlyMaxActive {
		body := `{"label":"web-public-probe","scopes":[]}`
		if i == 0 {
			body = `{"scopes":["health","usage"]}`
		}
		c := f.mint(t, body)
		if c.Isolated || strings.HasPrefix(c.Token, probeTokenPrefix) || i == 0 && !slices.Equal(c.Scopes, []string{"health", "usage"}) {
			t.Fatal("ordinary scopes or profile changed")
		}
	}
	first := f.mint(t, probeBody)
	var results [16]readOnlySessionCreated
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			w := httptest.NewRecorder()
			f.management.ServeHTTP(w, probeRequest("POST", managementPath, "synthetic-master", probeBody))
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &results[i]) != nil || !results[i].Isolated {
				t.Errorf("rotation %d failed with status %d", i, w.Code)
			}
		})
	}
	wg.Wait()
	checkProbeRequest(t, f.ingress, probeRequest("GET", probeSelf, first.Token, ""), 401)
	checkProbeRequest(t, f.management, probeRequest("DELETE", managementPath+"/"+first.ID, "synthetic-master", ""), 404)
	live := 0
	var current readOnlySessionCreated
	for _, c := range results {
		if f.sessions.authenticate(c.Token) != nil {
			live++
			current = c
		}
	}
	if live != 1 {
		t.Fatalf("live probes = %d", live)
	}
	checkProbeRequest(t, f.management, probeRequest("POST", managementPath, "synthetic-master", "{}"), 429)
	checkProbeRequest(t, f.management, probeRequest("DELETE", managementPath+"/"+current.ID, "synthetic-master", ""), 200)
	checkProbeRequest(t, f.ingress, probeRequest("GET", probeSelf, current.Token, ""), 401)
	w := checkProbeRequest(t, f.management, probeRequest("GET", managementPath, "synthetic-master", ""), 200)
	var list ReadOnlySessionListResponse
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || list.Active != 8 || list.Limit != 8 || len(list.Sessions) != 8 {
		t.Fatal("ordinary quota changed")
	}
	for _, s := range list.Sessions {
		if s.Isolated || !s.Active {
			t.Fatal("ordinary credential changed")
		}
	}
}

func TestProbeExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newProbeFixture(t)
		c := f.mint(t, `{"profile":"probe","ttl_seconds":1,"scopes":[]}`)
		s := f.sessions.authenticate(c.Token)
		if s == nil {
			t.Fatal("missing probe")
		}
		<-s.lifetime.Done()
		checkProbeRequest(t, f.ingress, probeRequest("GET", probeSelf, c.Token, ""), 401)
		if time.Now().UnixMilli() != c.ValidUntil {
			t.Fatal("wrong expiry")
		}
	})
}

func TestProbeMissingSessionsRejectsCredential(t *testing.T) {
	var p *ProbeSessions
	if p.authenticate(probeTokenPrefix+"missing") != nil {
		t.Fatal("missing sessions accepted a credential")
	}
	h := ReadOnlyDeps{}.ProbeHandler(nil)
	checkProbeRequest(t, h, probeRequest("GET", probeSelf, probeTokenPrefix+"missing", ""), 401)
}

type probeListFailure struct{ readOnlyStubStore }

func (*probeListFailure) DeviceTokens(context.Context) ([]db.DeviceToken, error) {
	return nil, errors.New("synthetic list failure")
}

func TestProbeSocketOnlyHello(t *testing.T) {
	for _, end := range []string{"revoke", "rotate", "stop", "missing store", "list failure", "revoke failure"} {
		t.Run(end, func(t *testing.T) {
			f := newProbeFixture(t)
			c := f.mint(t, probeBody)
			srv := httptest.NewServer(f.ingress)
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			opts := &websocket.DialOptions{Subprotocols: []string{WSAuthSubprotocol, WSAuthTokenPrefix + base64.RawURLEncoding.EncodeToString([]byte(c.Token))}}
			conn, _, err := websocket.Dial(ctx, srv.URL+"/api/v1/ws?features=sessions_list&since=1&isolated=false", opts)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.CloseNow()
			if conn.Subprotocol() != WSAuthSubprotocol {
				t.Fatal("wrong subprotocol")
			}
			typ, b, err := conn.Read(ctx)
			if err != nil || typ != websocket.MessageText {
				t.Fatalf("missing hello: %v", err)
			}
			assertProbeStatus(t, b, c, true)
			// A transport ping is a barrier after the data frames. Any application
			// reply, including replay, would be the next read instead of the close.
			next := make(chan error, 1)
			go func() { _, _, err := conn.Read(ctx); next <- err }()
			for _, name := range []string{"client_hello", "subscribe", "unsubscribe", "ping", "sessions", "snapshot", "items", "todos", "inbox", "events", "messages", "notifications", "extensions"} {
				if err := wsjson.Write(ctx, conn, map[string]any{"type": name, "machine_id": "sample", "session_id": "sample", "isolated": false, "role": "full"}); err != nil {
					t.Fatal(err)
				}
			}
			if err := conn.Ping(ctx); err != nil {
				t.Fatal(err)
			}
			switch end {
			case "revoke":
				checkProbeRequest(t, f.management, probeRequest("DELETE", managementPath+"/"+c.ID, "synthetic-master", ""), 200)
			case "rotate":
				f.mint(t, probeBody)
			case "stop":
				f.sessions.Stop()
			default:
				var store TokenStore
				want := http.StatusInternalServerError
				switch end {
				case "missing store":
					want = http.StatusServiceUnavailable
				case "list failure":
					store = &probeListFailure{}
				case "revoke failure":
					store = &readOnlyStubStore{
						tokens: []db.DeviceToken{{ID: "sample", Role: readOnlyCredentialRole}},
						failID: "sample", failErr: errors.New("synthetic revocation failure"),
					}
				}
				s := f.sessions.authenticate(c.Token)
				f.store = func() TokenStore {
					if s == nil || s.lifetime.Err() == nil || f.sessions.authenticate(c.Token) != nil {
						t.Fatal("probe still active at first store access")
					}
					return store
				}
				checkProbeRequest(t, f.management, probeRequest("DELETE", managementPath, "synthetic-reader", ""), 403)
				checkProbeRequest(t, f.ingress, probeRequest("GET", probeSelf, c.Token, ""), 200)
				checkProbeRequest(t, f.management, probeRequest("DELETE", managementPath, "synthetic-master", ""), want)
				checkProbeRequest(t, f.ingress, probeRequest("GET", probeSelf, c.Token, ""), 401)
			}
			if err := <-next; websocket.CloseStatus(err) != 4001 {
				t.Fatalf("expected only close after hello, got %v", err)
			}
			if f.dispatches.Load() != 0 {
				t.Fatal("socket reached application")
			}
		})
	}
}

func TestProbeIngressDefaultDenyRapid(t *testing.T) {
	f := newProbeFixture(t)
	c := f.mint(t, probeBody)
	rapid.Check(t, func(rt *rapid.T) {
		stem := rapid.StringMatching(`[a-zA-Z0-9_-]{1,24}`).Draw(rt, "stem")
		escape := rapid.SampledFrom([]string{"/", ".", "%2f", "%5C", "%2e%2e/", "%252f", "%00", "%61"}).Draw(rt, "prefix")
		ext := rapid.SampledFrom([]string{".js", ".css", ".json", "", ".JS"}).Draw(rt, "extension")
		target := rapid.SampledFrom([]string{
			"/assets/" + escape + stem + ext, "/api/v1/" + escape + stem, "/" + stem + escape,
			probeSelf + escape + stem, "/api/v1/%77s", "/%61ssets/" + stem + ".js",
		}).Draw(rt, "path")
		method := rapid.SampledFrom([]string{"GET", "HEAD", "POST", "DELETE", "OPTIONS", "PATCH", "X-" + stem}).Draw(rt, "method")
		r := probeRequest(method, target+"?isolated=true&scopes=health", "", "")
		switch rapid.IntRange(0, 2).Draw(rt, "transport") {
		case 0:
			r.Header.Set("Authorization", "Bearer "+c.Token)
		case 1:
			r.URL.RawQuery += "&token=" + c.Token
		case 2:
			r.Header.Set("Upgrade", "websocket")
			r.Header.Set("Sec-WebSocket-Protocol", WSAuthSubprotocol+", "+WSAuthTokenPrefix+base64.RawURLEncoding.EncodeToString([]byte(c.Token)))
		}
		for _, key := range []string{"X-Persona-Admin", "X-Persona-Isolated", "X-Original-URL", "X-HTTP-Method-Override"} {
			if rapid.Bool().Draw(rt, key) {
				r.Header.Set(key, rapid.SampledFrom([]string{"true", "GET", probeSelf, stem}).Draw(rt, "value"))
			}
		}
		w := httptest.NewRecorder()
		f.ingress.ServeHTTP(w, r)
		if probeAsset(r.URL.EscapedPath()) || w.Code != http.StatusForbidden || f.dispatches.Load() != 0 {
			rt.Fatalf("unexpected access to %s %s (status %d)", method, target, w.Code)
		}
	})
}

func TestProbeRequestBoundariesRapid(t *testing.T) {
	f := newProbeFixture(t)
	rapid.Check(t, func(rt *rapid.T) {
		seconds := rapid.OneOf(rapid.Int(), rapid.IntRange(-1, 14401),
			rapid.SampledFrom([]int{-1, 0, 1, 14399, 14400, 14401, math.MinInt, math.MaxInt})).Draw(rt, "seconds")
		ttl, err := ParseReadOnlyTTL("", &seconds)
		valid := seconds >= 1 && seconds <= 14400
		if (err == nil) != valid || valid && ttl != time.Duration(seconds)*time.Second {
			rt.Fatalf("unexpected TTL for %d seconds", seconds)
		}
		if _, err := ParseReadOnlyTTL("1m", &seconds); err == nil {
			rt.Fatal("accepted conflicting TTLs")
		}
		fields := []string{`"profile":"probe"`, `"scopes":[]`, fmt.Sprintf(`"ttl_seconds":%d`, seconds)}
		body := func() string {
			return "{" + strings.Join(rapid.Permutation(fields).Draw(rt, "order"), ",") + "}"
		}
		check := func(raw string, ambiguous bool, want int) {
			if ambiguousReadOnlyRequest([]byte(raw), "probe") != ambiguous {
				rt.Fatal("incorrect duplicate field detection")
			}
			w := httptest.NewRecorder()
			f.management.ServeHTTP(w, probeRequest("POST", managementPath, "synthetic-master", raw))
			if w.Code != want {
				rt.Fatalf("status %d, want %d for %s", w.Code, want, raw)
			}
		}
		want := http.StatusBadRequest
		if valid {
			want = http.StatusOK
		}
		check(body(), false, want)
		duplicate := rapid.SampledFrom([]string{
			`"PROFILE":""`, `"pRoFiLe":"probe"`, `"Scopes":["usage"]`, `"\u017fCoPeS":[]`,
			`"ttl_seconds":1`, `"TtL_SeCoNdS":14400`,
		}).Draw(rt, "duplicate")
		fields = append(fields, duplicate)
		check(body(), true, http.StatusBadRequest)
	})
}

func TestProbeSessionTransitionsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		f := newProbeFixture(t)
		defer f.sessions.Stop()
		var issued []readOnlySessionCreated
		var current string
		stopped := false
		issue := func() *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			f.management.ServeHTTP(w, probeRequest("POST", managementPath, "synthetic-master", probeBody))
			return w
		}
		checkIssue := func(w *httptest.ResponseRecorder) {
			if stopped || !f.enabled.Load() {
				if w.Code != http.StatusForbidden {
					rt.Fatal("issuance allowed while stopped or disabled")
				}
				return
			}
			var c readOnlySessionCreated
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &c) != nil || c.ID == "" || c.Token == "" {
				rt.Fatal("missing issued probe")
			}
			issued = append(issued, c)
			current = c.ID
		}
		checkIssue(issue())
		checkIssue(issue())
		actions := rapid.SliceOfN(rapid.SampledFrom([]string{"rotate", "authenticate", "revokeID", "revoke", "toggle"}), 1, 24).Draw(rt, "actions")
		stopAt := rapid.IntRange(0, len(actions)).Draw(rt, "stopAt")
		actions = slices.Insert(actions, stopAt, "stop")
		for _, action := range actions {
			c := issued[rapid.IntRange(0, len(issued)-1).Draw(rt, "credential")]
			switch action {
			case "rotate":
				// A stale deletion racing a rotation must never kill the new slot.
				stale := issued[0]
				var deleted bool
				var wg sync.WaitGroup
				wg.Go(func() { deleted = f.sessions.revokeID(stale.ID) })
				checkIssue(issue())
				wg.Wait()
				if deleted {
					rt.Fatal("stale ID revoked a replacement")
				}
			case "authenticate":
				w := httptest.NewRecorder()
				f.ingress.ServeHTTP(w, probeRequest("GET", probeSelf, c.Token, ""))
				if (w.Code == http.StatusOK) != (c.ID == current) {
					rt.Fatal("unexpected identity response")
				}
			case "revokeID":
				if f.sessions.revokeID(c.ID) != (c.ID == current) {
					rt.Fatal("incorrect targeted revocation")
				}
				if c.ID == current {
					current = ""
				}
			case "revoke":
				if f.sessions.Revoke() != (current != "") {
					rt.Fatal("incorrect slot revocation")
				}
				current = ""
			case "toggle":
				f.enabled.Store(!f.enabled.Load())
				if !f.enabled.Load() {
					f.sessions.Revoke()
					current = ""
				}
			case "stop":
				// A concurrent issuance can win the lock, but cannot survive Stop.
				var wg sync.WaitGroup
				wg.Go(f.sessions.Stop)
				w := issue()
				wg.Wait()
				if w.Code != http.StatusForbidden {
					checkIssue(w)
				}
				current = ""
				stopped = true
				f.enabled.Store(true)
				checkIssue(issue())
			}
			for _, old := range issued {
				s := f.sessions.authenticate(old.Token)
				if (s != nil) != (old.ID == current) || s != nil && s.id != old.ID {
					rt.Fatalf("incorrect live slot after %s", action)
				}
			}
		}
	})
}
