package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"pgregory.net/rapid"
)

func writeValidConfigFile(t *testing.T, dir, guacamoleURL string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"viewer_url":      testOrigin + viewerSuffix,
		"guacamole_url":   guacamoleURL,
		"json_secret_key": strings.Repeat("ab", 16),
		"targets": map[string]rdpTarget{
			"desktop-one": {"desktop.example", 3389, "rdp-user", "example-password", "", strings.Repeat("cd", 32)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "config.json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInitClearsStaleRuntimeOnRemovalFailureAndNilGuards(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PERSONA_EXTENSION_DATA", dir)
	cfgPath := writeValidConfigFile(t, dir, "https://guacamole.example/guacamole")

	p := program("")
	if _, err := p.Init(t.Context(), &ext.Init{}, nil); err != nil {
		t.Fatalf("initial valid Init failed: %v", err)
	}

	// Configured runtime serves requests (403 on missing auth rather than 503 unconfigured).
	rec := httptest.NewRecorder()
	p.HTTP.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/launch", strings.NewReader(`{"machine":"desktop-one"}`)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("configured runtime status = %d, want 403", rec.Code)
	}

	// Deleting config.json and re-initializing must clear stale runtime & credentials.
	if err := os.Remove(cfgPath); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Init(t.Context(), &ext.Init{}, nil); err != nil {
		t.Fatalf("re-init after config removal failed: %v", err)
	}
	rec = httptest.NewRecorder()
	p.HTTP.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/launch", strings.NewReader(`{"machine":"desktop-one"}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("runtime stayed active after config removal: status = %d, want 503", rec.Code)
	}

	// Restore valid config, then make it invalid/world-readable and re-init -> must clear stale runtime.
	cfgPath = writeValidConfigFile(t, dir, "https://guacamole.example/guacamole")
	if _, err := p.Init(t.Context(), &ext.Init{}, nil); err != nil {
		t.Fatalf("re-init with restored config failed: %v", err)
	}
	if err := os.Chmod(cfgPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Init(t.Context(), &ext.Init{}, nil); err == nil {
		t.Fatal("expected Init to reject chmod 644 config")
	}
	rec = httptest.NewRecorder()
	p.HTTP.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/launch", strings.NewReader(`{"machine":"desktop-one"}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("stale runtime survived failed re-init: status = %d, want 503", rec.Code)
	}

	// Restore valid config, then clear PERSONA_EXTENSION_DATA with empty init -> must clear stale runtime.
	if err := os.Chmod(cfgPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Init(t.Context(), &ext.Init{}, nil); err != nil {
		t.Fatalf("re-init with valid config failed: %v", err)
	}
	t.Setenv("PERSONA_EXTENSION_DATA", "")
	if _, err := p.Init(t.Context(), nil, nil); err != nil {
		t.Fatalf("re-init with empty data dir and nil init failed: %v", err)
	}
	rec = httptest.NewRecorder()
	p.HTTP.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/launch", strings.NewReader(`{"machine":"desktop-one"}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("stale runtime survived empty-data-dir re-init: status = %d, want 503", rec.Code)
	}

	// Nil hub and nil UI request must fail cleanly without panicking.
	if online, err := machineOnline(t.Context(), nil, "desktop-one"); err == nil || online {
		t.Fatalf("machineOnline(nil hub) = (%v, %v), want (false, err)", online, err)
	}
	if _, err := machineSection(testConfig(t, "https://guacamole.example/guacamole"), "assistant", nil); err == nil {
		t.Fatal("machineSection(nil request) unexpectedly succeeded")
	}
}

func TestLoadAndParseConfigSecurityBoundaries(t *testing.T) {
	t.Run("loadConfig rejects symlinked config file", func(t *testing.T) {
		outside := writeValidConfigFile(t, t.TempDir(), "https://guacamole.example/guacamole")
		link := filepath.Join(t.TempDir(), "config.json")
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
		if _, err := loadConfig(link); err == nil {
			t.Fatal("loadConfig followed symlinked config file")
		}
	})

	t.Run("parseConfig enforces maxConfigBytes across trailing whitespace", func(t *testing.T) {
		raw, err := json.Marshal(map[string]any{
			"viewer_url":      testOrigin + viewerSuffix,
			"guacamole_url":   "https://guacamole.example/guacamole",
			"json_secret_key": strings.Repeat("ab", 16),
			"targets":         map[string]rdpTarget{},
		})
		if err != nil {
			t.Fatal(err)
		}
		oversized := append(raw, bytes.Repeat([]byte(" "), maxConfigBytes+64)...)
		if _, err := parseConfig(bytes.NewReader(oversized)); err == nil {
			t.Fatal("parseConfig accepted input exceeding maxConfigBytes via trailing whitespace")
		}
	})

	t.Run("parseServiceURL rejects raw fragment, control chars, and invalid ports", func(t *testing.T) {
		for _, bad := range []string{
			"https://hub.example/api/rdp-viewer/#",
			"https://hub.example/api/rdp-viewer/?",
			"https://hub.example:0/api/rdp-viewer/",
			"https://hub.example:99999/api/rdp-viewer/",
			"https://hub.example:0443/api/rdp-viewer/",
			"https://hub.example/api/rdp-viewer/\x1b",
		} {
			if _, err := parseServiceURL(bad); err == nil {
				t.Fatalf("parseServiceURL accepted invalid URL %q", bad)
			}
		}
	})

	t.Run("rdpTarget.validate rejects control chars in hostname and malformed fingerprint colons", func(t *testing.T) {
		validPin := strings.Repeat("cd", 32)
		for _, host := range []string{"desktop\x00.example", "desktop\x1b.example", "desktop\v.example", "desktop\x7f.example"} {
			tgt := rdpTarget{Hostname: host, Port: 3389, Username: "u", Password: "p", CertFingerprint: validPin}
			if err := tgt.validate(); err == nil {
				t.Fatalf("validate accepted control-char hostname %q", host)
			}
		}
		for _, pin := range []string{
			":::" + validPin,
			validPin + ":",
			"a:bc:" + strings.Repeat("cd:", 29) + "cd:d",
			strings.Repeat("cd::", 31) + "cd",
		} {
			tgt := rdpTarget{Hostname: "desktop.example", Port: 3389, Username: "u", Password: "p", CertFingerprint: pin}
			if err := tgt.validate(); err == nil {
				t.Fatalf("validate accepted malformed cert_fingerprint %q", pin)
			}
		}
	})
}

func TestGatewayRFC6455KeyDuplicateHeadersSameOriginAndNilBody(t *testing.T) {
	t.Run("tunnel rejects malformed Sec-WebSocket-Key without consuming grant", func(t *testing.T) {
		var lookups atomic.Int32
		g := newGateway(testConfig(t, "https://guacamole.example/guacamole"), func(context.Context, string) (bool, error) {
			lookups.Add(1)
			return true, nil
		})
		key := issueGrant(t, g, "desktop-one")
		lookups.Store(0)

		for _, badKey := range []string{
			"not-base64!!!",
			base64.StdEncoding.EncodeToString([]byte("short")),
			base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 17)),
			"dGhlIHNhbXBsZSBub25jZQ=",
			// Non-canonical trailing bits in last base64 character (valid decode, wrong re-encode).
			"dGhlIHNhbXBsZSBub25jZR==",
		} {
			r := tunnelRequest(t, "http://gateway.local", key)
			r.Header.Set("Sec-WebSocket-Key", badKey)
			w := httptest.NewRecorder()
			g.ServeHTTP(w, r)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("Sec-WebSocket-Key %q got %d, want 400", badKey, w.Code)
			}
		}
		if lookups.Load() != 0 {
			t.Fatalf("invalid Sec-WebSocket-Key triggered %d lookups, want 0", lookups.Load())
		}
		if machine, ok := g.consume(key, "dev_browser"); !ok || machine != "desktop-one" {
			t.Fatalf("invalid Sec-WebSocket-Key consumed valid grant: machine=%q ok=%v", machine, ok)
		}
	})

	t.Run("ServeHTTP rejects duplicate Origin/auth headers, control-char devices, and nil body", func(t *testing.T) {
		g := newGateway(testConfig(t, "https://guacamole.example/guacamole"), func(context.Context, string) (bool, error) {
			return true, nil
		})

		dupOrigin := launchRequest(`{"machine":"desktop-one"}`, "full", "dev_browser", testOrigin)
		dupOrigin.Header.Add("Origin", "https://evil.example")
		w := httptest.NewRecorder()
		g.ServeHTTP(w, dupOrigin)
		if w.Code != http.StatusForbidden {
			t.Fatalf("duplicate Origin got %d, want 403", w.Code)
		}

		dupRole := launchRequest(`{"machine":"desktop-one"}`, "full", "dev_browser", testOrigin)
		dupRole.Header.Add("X-Persona-Role", "restricted")
		w = httptest.NewRecorder()
		g.ServeHTTP(w, dupRole)
		if w.Code != http.StatusForbidden {
			t.Fatalf("duplicate X-Persona-Role got %d, want 403", w.Code)
		}

		ctrlDevice := launchRequest(`{"machine":"desktop-one"}`, "full", "dev_browser\x1b", testOrigin)
		w = httptest.NewRecorder()
		g.ServeHTTP(w, ctrlDevice)
		if w.Code != http.StatusForbidden {
			t.Fatalf("control-char device got %d, want 403", w.Code)
		}

		nilBodyReq := launchRequest("", "full", "dev_browser", testOrigin)
		nilBodyReq.Body = nil
		w = httptest.NewRecorder()
		g.ServeHTTP(w, nilBodyReq)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("nil body launch got %d, want 400", w.Code)
		}
	})

	t.Run("sameOrigin handles nil viewer and rejects fragment/non-canonical port", func(t *testing.T) {
		if sameOrigin(nil, testOrigin) {
			t.Fatal("sameOrigin(nil, ...) returned true")
		}
		viewer, _ := url.Parse(testOrigin + viewerSuffix)
		for _, bad := range []string{
			testOrigin + "#",
			testOrigin + ":0443",
			testOrigin + ":99999",
			testOrigin + "\x1b",
		} {
			if sameOrigin(viewer, bad) {
				t.Fatalf("sameOrigin accepted %q", bad)
			}
		}
	})
}

type staticErrRoundTripper struct{ err error }

func (s staticErrRoundTripper) RoundTrip(*http.Request) (*http.Response, error) { return nil, s.err }

func TestGuacamoleClientSanitizesErrorsAndValidatesStrictJSON(t *testing.T) {
	t.Run("transport error never leaks session token and preserves context errors", func(t *testing.T) {
		const secretTok = "super_secret_guac_token_987654321"
		base, _ := url.Parse("https://guac.example/guacamole")
		addr := base.JoinPath("api/session/data/json/connections")
		addr.RawQuery = url.Values{"token": {secretTok}}.Encode()

		c := guacamoleClient{
			base: base,
			http: &http.Client{Transport: staticErrRoundTripper{err: &url.Error{Op: "Get", URL: addr.String(), Err: errors.New("connection refused")}}},
		}
		err := c.request(t.Context(), http.MethodGet, addr, nil, new(map[string]any))
		if err == nil {
			t.Fatal("expected transport error")
		}
		if strings.Contains(err.Error(), secretTok) {
			t.Fatalf("transport error leaked Guacamole token: %q", err.Error())
		}

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		cCancel := guacamoleClient{
			base: base,
			http: &http.Client{Transport: staticErrRoundTripper{err: &url.Error{Op: "Get", URL: addr.String(), Err: context.Canceled}}},
		}
		err = cCancel.request(ctx, http.MethodGet, addr, nil, new(map[string]any))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled request err=%v, want errors.Is(context.Canceled)", err)
		}
		if strings.Contains(err.Error(), secretTok) {
			t.Fatalf("canceled error leaked Guacamole token: %q", err.Error())
		}
	})

	t.Run("request rejects oversized trailing whitespace, trailing JSON tokens, and null", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body string
		}{
			{"oversized_trailing_spaces", `{"authToken":"` + strings.Repeat("a", 24) + `","dataSource":"json"}` + strings.Repeat(" ", 33<<10)},
			{"trailing_brace", `{"authToken":"` + strings.Repeat("a", 24) + `","dataSource":"json"}}`},
			{"trailing_object", `{"authToken":"` + strings.Repeat("a", 24) + `","dataSource":"json"} {}`},
			{"trailing_vtab", "{\"authToken\":\"" + strings.Repeat("a", 24) + "\",\"dataSource\":\"json\"}\v"},
			{"json_null", `null`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(tc.body))
				}))
				t.Cleanup(srv.Close)
				base, _ := url.Parse(srv.URL)
				c := guacamoleClient{base: base, http: srv.Client()}
				var out struct {
					Token  string `json:"authToken"`
					Source string `json:"dataSource"`
				}
				if err := c.request(t.Context(), http.MethodPost, base.JoinPath("api/tokens"), nil, &out); err == nil {
					t.Fatalf("request accepted %s", tc.name)
				}
			})
		}
	})

	t.Run("open rejects control-char connection ID and retires minted token", func(t *testing.T) {
		const tok = "guac_tok_retire_check_12345"
		var deleted atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "POST /guacamole/api/tokens":
				writeJSON(w, http.StatusOK, map[string]string{"authToken": tok, "dataSource": "json"})
			case "GET /guacamole/api/session/data/json/connections":
				writeJSON(w, http.StatusOK, map[string]map[string]string{
					"conn\x1bid": {"name": connectionName, "protocol": "rdp"},
				})
			case "DELETE /guacamole/api/tokens/" + tok:
				deleted.Store(true)
				w.WriteHeader(http.StatusNoContent)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)
		cfg := testConfig(t, srv.URL+"/guacamole")
		c := guacamoleClient{base: cfg.GuacamoleURL, secret: cfg.Secret, http: srv.Client()}
		if _, err := c.open(t.Context(), "dev_browser", cfg.Targets["desktop-one"]); err == nil {
			t.Fatal("open accepted connection ID containing control character")
		}
		if !deleted.Load() {
			t.Fatal("open failed to retire minted token after rejecting invalid connection ID")
		}
	})

	t.Run("open retires minted token when login response has trailing JSON", func(t *testing.T) {
		const tok = "guac_tok_trailing_json_12345"
		var deleted atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "POST /guacamole/api/tokens":
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"authToken":%q,"dataSource":"json"} {}`, tok)
			case "DELETE /guacamole/api/tokens/" + tok:
				deleted.Store(true)
				w.WriteHeader(http.StatusNoContent)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)
		cfg := testConfig(t, srv.URL+"/guacamole")
		c := guacamoleClient{base: cfg.GuacamoleURL, secret: cfg.Secret, http: srv.Client()}
		if _, err := c.open(t.Context(), "dev_browser", cfg.Targets["desktop-one"]); err == nil {
			t.Fatal("open accepted login response with trailing JSON")
		}
		if !deleted.Load() {
			t.Fatal("open failed to issue DELETE for minted token after trailing JSON error")
		}
	})

	t.Run("tunnel succeeds when Guacamole keys connection by connectionName with spaces", func(t *testing.T) {
		const tok = "guac_tok_spaced_conn_12345"
		closed := make(chan struct{}, 1)
		guac := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "POST /guacamole/api/tokens":
				writeJSON(w, http.StatusOK, map[string]string{"authToken": tok, "dataSource": "json"})
			case "GET /guacamole/api/session/data/json/connections":
				writeJSON(w, http.StatusOK, map[string]map[string]string{
					connectionName: {"name": connectionName, "protocol": "rdp"},
				})
			case "GET /guacamole/websocket-tunnel":
				if r.URL.Query().Get("GUAC_ID") != connectionName {
					t.Errorf("GUAC_ID=%q, want %q", r.URL.Query().Get("GUAC_ID"), connectionName)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				sendTestFrame(t, w, r)
			case "DELETE /guacamole/api/tokens/" + tok:
				w.WriteHeader(http.StatusNoContent)
				closed <- struct{}{}
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(guac.Close)

		g := newGateway(testConfig(t, guac.URL+"/guacamole"), func(context.Context, string) (bool, error) {
			return true, nil
		})
		viewer := httptest.NewServer(g)
		t.Cleanup(viewer.Close)

		key := issueGrant(t, g, "desktop-one")
		resp, err := viewer.Client().Do(tunnelRequest(t, viewer.URL, key))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("tunnel with spaced connectionName got %d, want 101", resp.StatusCode)
		}
		frame := make([]byte, 4)
		if _, err := io.ReadFull(resp.Body, frame); err != nil || !bytes.Equal(frame, []byte{0x81, 0x02, 'o', 'k'}) {
			t.Fatalf("proxied frame=%q err=%v", frame, err)
		}
		_ = resp.Body.Close()
		<-closed
	})
}

func TestConfigOriginAndWebSocketKeyRapidProperties(t *testing.T) {
	t.Run("cert fingerprint strict normalization vs malformed colons", func(t *testing.T) {
		var checked int
		rapid.Check(t, func(rt *rapid.T) {
			raw := rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(rt, "digest")
			hexStr := hex.EncodeToString(raw)
			parts := make([]string, 32)
			for i := range 32 {
				parts[i] = hexStr[i*2 : i*2+2]
			}
			colonStr := strings.Join(parts, ":")
			upperColon := strings.ToUpper(colonStr)

			t1 := rdpTarget{Hostname: "box.example", Port: 3389, Username: "u", Password: "p", CertFingerprint: hexStr}
			t2 := rdpTarget{Hostname: "box.example", Port: 3389, Username: "u", Password: "p", CertFingerprint: upperColon}
			if err := t1.validate(); err != nil {
				rt.Fatalf("valid 64-hex rejected: %v", err)
			}
			if err := t2.validate(); err != nil {
				rt.Fatalf("valid colon-delimited rejected: %v", err)
			}
			if t1.CertFingerprint != colonStr || t2.CertFingerprint != colonStr {
				rt.Fatalf("normalization mismatch: %q vs %q vs %q", t1.CertFingerprint, t2.CertFingerprint, colonStr)
			}

			// Corrupt by inserting an extra colon at a random position -> must be rejected.
			pos := rapid.IntRange(0, len(hexStr)).Draw(rt, "pos")
			bad := hexStr[:pos] + ":" + hexStr[pos:]
			tBad := rdpTarget{Hostname: "box.example", Port: 3389, Username: "u", Password: "p", CertFingerprint: bad}
			if err := tBad.validate(); err == nil {
				rt.Fatalf("malformed single-colon fingerprint accepted: %q", bad)
			}
			checked++
		})
		if checked == 0 {
			t.Fatal("anti-vacuity: no fingerprint property cases ran")
		}
	})

	t.Run("Sec-WebSocket-Key RFC 6455 canonical 16-byte nonce invariant", func(t *testing.T) {
		var checked int
		rapid.Check(t, func(rt *rapid.T) {
			n := rapid.IntRange(0, 32).Draw(rt, "len")
			raw := rapid.SliceOfN(rapid.Byte(), n, n).Draw(rt, "nonce")
			key := base64.StdEncoding.EncodeToString(raw)

			g := newGateway(testConfig(t, "https://guacamole.example/guacamole"), func(context.Context, string) (bool, error) {
				return true, nil
			})
			grant := issueGrant(t, g, "desktop-one")
			r := tunnelRequest(t, "http://gateway.local", grant)
			r.Header.Set("Sec-WebSocket-Key", key)
			// Remove Connection header ONLY when n==16 so valid key passes key check without hitting network?
			// Better: use an invalid grant ONLY for n==16 so valid key reaches grant check (403) while invalid key fails at 400!
			if n == 16 {
				r = tunnelRequest(t, "http://gateway.local", "nonexistent-grant")
				r.Header.Set("Sec-WebSocket-Key", key)
				w := httptest.NewRecorder()
				g.ServeHTTP(w, r)
				if w.Code != http.StatusForbidden {
					rt.Fatalf("valid 16-byte key %q got %d, want 403 (past 400 key check)", key, w.Code)
				}
			} else {
				w := httptest.NewRecorder()
				g.ServeHTTP(w, r)
				if w.Code != http.StatusBadRequest {
					rt.Fatalf("invalid %d-byte key %q got %d, want 400", n, key, w.Code)
				}
			}
			checked++
		})
		if checked == 0 {
			t.Fatal("anti-vacuity: no websocket key property cases ran")
		}
	})

	t.Run("Guacamole request errors never leak arbitrary session tokens", func(t *testing.T) {
		var checked int
		rapid.Check(t, func(rt *rapid.T) {
			tok := "gtok_" + rapid.StringMatching(`[A-Za-z0-9_-]{16,48}`).Draw(rt, "tok")
			base, _ := url.Parse("https://guac.example/guacamole")
			addr := base.JoinPath("api/tokens", tok)
			addr.RawQuery = url.Values{"token": {tok}}.Encode()
			c := guacamoleClient{
				base: base,
				http: &http.Client{Transport: staticErrRoundTripper{
					err: &url.Error{Op: "Delete", URL: addr.String(), Err: fmt.Errorf("dial failed for %s", tok)},
				}},
			}
			err := c.request(t.Context(), http.MethodDelete, addr, nil, nil)
			if err == nil {
				rt.Fatal("expected error")
			}
			if strings.Contains(err.Error(), tok) {
				rt.Fatalf("token %q leaked in %q", tok, err.Error())
			}
			checked++
		})
		if checked == 0 {
			t.Fatal("anti-vacuity: no error sanitization property cases ran")
		}
	})
}
