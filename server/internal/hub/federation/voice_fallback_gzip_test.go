package federation

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"pgregory.net/rapid"
)

func gzipBytes(t testing.TB, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(raw); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func readPossiblyGzipped(t testing.TB, rec *httptest.ResponseRecorder) []byte {
	t.Helper()
	body := rec.Body.Bytes()
	if strings.EqualFold(strings.TrimSpace(rec.Header().Get("Content-Encoding")), "gzip") {
		gz, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			t.Fatalf("gzip reader failed on response claiming Content-Encoding: gzip: %v", err)
		}
		defer gz.Close()
		out, err := io.ReadAll(gz)
		if err != nil {
			t.Fatalf("gzip read failed: %v", err)
		}
		return out
	}
	return body
}

func TestServeMemberExtensionListSupplementsGzippedPrimaryResponse(t *testing.T) {
	for _, tc := range []struct {
		name       string
		forceGzip  bool
		acceptGzip bool
	}{
		{name: "client_accepts_gzip_primary_compresses", forceGzip: false, acceptGzip: true},
		{name: "primary_unconditionally_gzips", forceGzip: true, acceptGzip: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			padding := strings.Repeat("x", 1500)
			payload := []byte(`{"extensions":[{"id":"notes","kind":"tool","status":"running","description":"` + padding + `"}]}`)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				if tc.forceGzip || strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip") {
					w.Header().Set("Content-Encoding", "gzip")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(gzipBytes(t, payload))
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(payload)
			}))
			defer srv.Close()

			member := voiceMember(t, srv)
			host := member.Host.(*boundaryDRHost)
			host.voiceList = []json.RawMessage{json.RawMessage(`{"id":"voice","kind":"voice","status":"running"}`)}

			req := httptest.NewRequest(http.MethodGet, "/api/v1/extensions", nil)
			req.Header.Set("Authorization", "Bearer tok-1")
			if tc.acceptGzip {
				req.Header.Set("Accept-Encoding", "gzip")
			}
			rec := httptest.NewRecorder()
			member.ServeMemberExtensionList(rec, req, req.Clone(req.Context()), "extensions")

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%q", rec.Code, rec.Body.String())
			}
			body := readPossiblyGzipped(t, rec)
			var parsed struct {
				Extensions []struct {
					ID   string `json:"id"`
					Kind string `json:"kind"`
				} `json:"extensions"`
			}
			if err := json.Unmarshal(body, &parsed); err != nil {
				t.Fatalf("unmarshal response failed: %v (body=%q)", err, string(body))
			}
			foundVoice := false
			for _, ext := range parsed.Extensions {
				if ext.ID == "voice" && ext.Kind == "voice" {
					foundVoice = true
				}
			}
			if !foundVoice {
				t.Fatalf("local voice extension missing from supplemented list: %s", string(body))
			}
		})
	}
}

func TestServeMemberVoiceRouteGzippedPrimaryInspection(t *testing.T) {
	t.Run("gzipped_info_with_setup_falls_back_to_configured_local", func(t *testing.T) {
		for _, forceGzip := range []bool{false, true} {
			name := "negotiated"
			if forceGzip {
				name = "forced"
			}
			t.Run(name, func(t *testing.T) {
				padding := strings.Repeat("p", 1500)
				payload := []byte(`{"origin":"primary","setup":["Configure API key"],"note":"` + padding + `"}`)
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json; charset=utf-8")
					if forceGzip || strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip") {
						w.Header().Set("Content-Encoding", "gzip")
						w.WriteHeader(http.StatusOK)
						_, _ = w.Write(gzipBytes(t, payload))
						return
					}
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(payload)
				}))
				defer srv.Close()

				member := voiceMember(t, srv)
				host := member.Host.(*boundaryDRHost)
				host.voiceList = []json.RawMessage{json.RawMessage(`{"id":"voice","kind":"voice","status":"running"}`)}

				localCalled := false
				next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					localCalled = true
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{"origin":"local"}`))
				})

				req := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/voice/info", nil)
				req.Header.Set("Authorization", "Bearer tok-1")
				req.Header.Set("Accept-Encoding", "gzip")
				rec := httptest.NewRecorder()
				member.ServeMemberVoiceRoute(rec, req, req.Clone(req.Context()), next, "voice", "info")

				if !localCalled || rec.Code != http.StatusOK || !strings.Contains(string(readPossiblyGzipped(t, rec)), `"local"`) {
					t.Fatalf("gzipped primary /info needing setup did not fall back to local: localCalled=%t status=%d body=%q",
						localCalled, rec.Code, rec.Body.String())
				}
			})
		}
	})

	t.Run("gzipped_503_non_fallback_code_does_not_fallback", func(t *testing.T) {
		for _, code := range []string{codeTokenStoreUnavailable, codeManagerOffline, codeAuthorizeUnsure} {
			t.Run(code, func(t *testing.T) {
				padding := strings.Repeat("e", 1500)
				payload := []byte(`{"code":"` + code + `","error":"` + padding + `"}`)
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json; charset=utf-8")
					w.Header().Set("Content-Encoding", "gzip")
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write(gzipBytes(t, payload))
				}))
				defer srv.Close()

				member := voiceMember(t, srv)
				host := member.Host.(*boundaryDRHost)
				host.voiceList = []json.RawMessage{json.RawMessage(`{"id":"voice","kind":"voice","status":"running"}`)}

				localCalled := false
				next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					localCalled = true
					w.WriteHeader(http.StatusOK)
				})

				req := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/voice/speak", strings.NewReader(`{"text":"hi"}`))
				req.Header.Set("Authorization", "Bearer tok-1")
				req.Header.Set("Accept-Encoding", "gzip")
				rec := httptest.NewRecorder()
				member.ServeMemberVoiceRoute(rec, req, req.Clone(req.Context()), next, "voice", "speak")

				if localCalled || rec.Code != http.StatusServiceUnavailable {
					t.Fatalf("gzipped 503 %s wrongly triggered fallback: localCalled=%t status=%d", code, localCalled, rec.Code)
				}
			})
		}
	})

	t.Run("gzipped_503_generic_error_falls_back", func(t *testing.T) {
		padding := strings.Repeat("e", 1500)
		payload := []byte(`{"code":"no_upstream","error":"` + padding + `"}`)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write(gzipBytes(t, payload))
		}))
		defer srv.Close()

		member := voiceMember(t, srv)
		host := member.Host.(*boundaryDRHost)
		host.voiceList = []json.RawMessage{json.RawMessage(`{"id":"voice","kind":"voice","status":"running"}`)}

		localCalled := false
		next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			localCalled = true
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("local-audio"))
		})

		req := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/voice/speak", strings.NewReader(`{"text":"hi"}`))
		req.Header.Set("Authorization", "Bearer tok-1")
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		member.ServeMemberVoiceRoute(rec, req, req.Clone(req.Context()), next, "voice", "speak")

		if !localCalled || rec.Code != http.StatusOK {
			t.Fatalf("gzipped 503 no_upstream failed to fall back: localCalled=%t status=%d", localCalled, rec.Code)
		}
	})
}

func TestGzipInspectionEquivalenceProperties(t *testing.T) {
	var mu sync.Mutex
	var wireBody []byte
	var contentEnc string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		body := wireBody
		enc := contentEnc
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if enc != "" {
			w.Header().Set("Content-Encoding", enc)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	member := voiceMember(t, srv)
	host := member.Host.(*boundaryDRHost)
	host.voiceList = []json.RawMessage{json.RawMessage(`{"id":"voice","kind":"voice","status":"running"}`)}

	rapid.Check(t, func(rt *rapid.T) {
		code := rapid.SampledFrom([]string{
			"no_upstream",
			codeTokenStoreUnavailable,
			codeManagerOffline,
			codeAuthorizeUnsure,
		}).Draw(rt, "code")
		compressed := rapid.Bool().Draw(rt, "compressed")
		encHeader := rapid.SampledFrom([]string{"gzip", "GZIP"}).Draw(rt, "enc")

		errBody, _ := json.Marshal(map[string]string{
			"code":  code,
			"error": strings.Repeat("d", 1200),
		})
		out := errBody
		enc := ""
		if compressed {
			var buf bytes.Buffer
			gz := gzip.NewWriter(&buf)
			_, _ = gz.Write(errBody)
			_ = gz.Close()
			out = buf.Bytes()
			enc = encHeader
		}

		mu.Lock()
		wireBody = out
		contentEnc = enc
		mu.Unlock()

		localCalled := false
		next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			localCalled = true
			w.WriteHeader(http.StatusOK)
		})

		req := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/voice/speak", strings.NewReader(`{"text":"hi"}`))
		req.Header.Set("Authorization", "Bearer tok-1")
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		member.ServeMemberVoiceRoute(rec, req, req.Clone(req.Context()), next, "voice", "speak")

		wantFallback := ShouldFallbackVoiceStatus(http.StatusServiceUnavailable, false, errBody)
		if localCalled != wantFallback {
			rt.Fatalf("503 fallback mismatch (code=%q compressed=%t): localCalled=%t, want %t",
				code, compressed, localCalled, wantFallback)
		}
	})
}
