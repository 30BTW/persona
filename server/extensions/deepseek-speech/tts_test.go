package deepseekspeech

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestSpeechInfoAndSpeak(t *testing.T) {
	origTTS := deepSeekTTSURL
	t.Cleanup(func() { deepSeekTTSURL = origTTS })

	var (
		gotAuth string
		gotBody map[string]any
	)
	pcmPayload := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/tools/tts" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "audio/pcm")
		// Split across an odd-byte boundary to verify sample alignment.
		_, _ = w.Write(pcmPayload[:3])
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		_, _ = w.Write(pcmPayload[3:])
	}))
	defer srv.Close()
	deepSeekTTSURL = srv.URL + "/v1/tools/tts"

	pl := newPlugin(settingsForm{Voice: "tide"}, "sk-test-key-0123456789", "en", nil)
	h := pl.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/speech/deepseek/info", nil))
	var info wire.SpeechInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || info.Protocol != 1 || info.Rate != 24000 || info.Setup != "" {
		t.Fatalf("unexpected info: %d %+v", rec.Code, info)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(`{"text":"Hello from Persona","voice":"stella"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("speak status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Type") != "audio/pcm" || rec.Header().Get(speechHeaderAudioRate) != "24000" {
		t.Fatalf("unexpected headers: %+v", rec.Header())
	}
	if !bytes.Equal(rec.Body.Bytes(), pcmPayload) {
		t.Fatalf("pcm=%x, want %x", rec.Body.Bytes(), pcmPayload)
	}
	if gotAuth != "Bearer sk-test-key-0123456789" {
		t.Fatalf("Authorization=%q", gotAuth)
	}
	if len(gotBody) != 3 || gotBody["text"] != "Hello from Persona" || gotBody["voice_id"] != "stella" || gotBody["format"] != "pcm" {
		t.Fatalf("unexpected upstream request: %v", gotBody)
	}

	// No voice override: the configured voice is used.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(`{"text":"Hi"}`)))
	if rec.Code != http.StatusOK || gotBody["voice_id"] != "tide" {
		t.Fatalf("default voice: code=%d body=%v", rec.Code, gotBody)
	}
	// Unknown voice override falls back to the configured voice.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(`{"text":"Hi","voice":"alloy"}`)))
	if rec.Code != http.StatusOK || gotBody["voice_id"] != "tide" {
		t.Fatalf("unknown voice override: code=%d body=%v", rec.Code, gotBody)
	}
}

func TestSpeechSetupAndErrors(t *testing.T) {
	origTTS := deepSeekTTSURL
	t.Cleanup(func() { deepSeekTTSURL = origTTS })

	pl := newPlugin(settingsForm{}, "", "en", nil)
	rec := httptest.NewRecorder()
	pl.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/speech/deepseek/info", nil))
	var info wire.SpeechInfo
	_ = json.Unmarshal(rec.Body.Bytes(), &info)
	if info.Setup != setupKey || info.Rate != 24000 {
		t.Fatalf("no-key info=%+v", info)
	}
	rec = httptest.NewRecorder()
	pl.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(`{"text":"Hi"}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no-key speak status=%d, want 503", rec.Code)
	}

	empty := newPlugin(settingsForm{}, "k", "en", nil)
	rec = httptest.NewRecorder()
	empty.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(`{"text":"   "}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty text status=%d, want 400", rec.Code)
	}

	for _, tc := range []struct {
		upStatus   int
		wantStatus int
		wantCode   string
	}{
		{http.StatusUnauthorized, http.StatusBadGateway, "upstream_forbidden"},
		{http.StatusTooManyRequests, http.StatusServiceUnavailable, "upstream_unavailable"},
		{http.StatusInternalServerError, http.StatusBadGateway, "upstream_failed"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.upStatus)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream problem"}}`))
		}))
		deepSeekTTSURL = srv.URL + "/v1/tools/tts"
		p := newPlugin(settingsForm{}, "bad-key", "en", nil)
		rec := httptest.NewRecorder()
		p.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(`{"text":"Hello"}`)))
		srv.Close()
		var errBody map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &errBody)
		if rec.Code != tc.wantStatus || errBody["code"] != tc.wantCode {
			t.Errorf("upstream %d -> (%d, %q), want (%d, %q)", tc.upStatus, rec.Code, errBody["code"], tc.wantStatus, tc.wantCode)
		}
		if strings.Contains(rec.Body.String(), "bad-key") {
			t.Errorf("error body leaked the key: %s", rec.Body.String())
		}
	}

	// Empty 200 answer -> no_audio.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	deepSeekTTSURL = srv.URL + "/v1/tools/tts"
	p := newPlugin(settingsForm{}, "k", "en", nil)
	rec = httptest.NewRecorder()
	p.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(`{"text":"Hello"}`)))
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("empty audio status=%d, want 504", rec.Code)
	}

	// Over 10000 billing characters is refused before any request.
	tooLong := strings.Repeat("好", 5001) // 10002 billing characters
	if err := synthesize(t.Context(), nil, srv.URL, "k", "stella", tooLong, func(int, []byte) error { return nil }); err == nil || kindOf(err) != failFailed {
		t.Fatalf("long text err=%v, want failed", err)
	}
}

func TestSpeakAndProbeRejectNonPCMTTSContentTypes(t *testing.T) {
	origTTS := deepSeekTTSURL
	t.Cleanup(func() { deepSeekTTSURL = origTTS })

	rejectCases := []struct {
		name        string
		contentType string
		body        string
		wantStatus  int
		wantCode    string
	}{
		{
			name:        "http 200 json auth error",
			contentType: "application/json; charset=utf-8",
			body:        `{"error":{"message":"Invalid API key"}}`,
			wantStatus:  http.StatusBadGateway,
			wantCode:    "upstream_forbidden",
		},
		{
			name:        "http 200 html proxy page",
			contentType: "text/html; charset=utf-8",
			body:        `<!doctype html><html><body>Sign in required</body></html>`,
			wantStatus:  http.StatusBadGateway,
			wantCode:    "upstream_failed",
		},
		{
			name:        "http 200 compressed mp3 audio",
			contentType: "audio/mpeg",
			body:        "ID3\x04\x00\x00\x00\x00\x00\x00fake-mp3-frames",
			wantStatus:  http.StatusBadGateway,
			wantCode:    "upstream_failed",
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			deepSeekTTSURL = srv.URL + "/v1/tools/tts"

			pl := newPlugin(settingsForm{}, "sk-test-key", "en", nil)
			rec := httptest.NewRecorder()
			pl.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(`{"text":"Hello"}`)))
			var errBody map[string]string
			_ = json.Unmarshal(rec.Body.Bytes(), &errBody)
			if rec.Code != tc.wantStatus || errBody["code"] != tc.wantCode {
				t.Fatalf("speak got (%d, %q) body=%q, want (%d, %q)", rec.Code, errBody["code"], rec.Body.String(), tc.wantStatus, tc.wantCode)
			}

			res := pl.checkSettings(t.Context(), settingsForm{}, "sk-test-key", srv.Client())
			if res.Ok {
				t.Fatalf("checkSettings reported Ok=true for %s response", tc.contentType)
			}
		})
	}

	t.Run("octet-stream raw pcm remains accepted", func(t *testing.T) {
		pcm := []byte{1, 2, 3, 4, 5, 6}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(pcm)
		}))
		defer srv.Close()
		deepSeekTTSURL = srv.URL + "/v1/tools/tts"

		pl := newPlugin(settingsForm{}, "sk-test-key", "en", nil)
		rec := httptest.NewRecorder()
		pl.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(`{"text":"Hello"}`)))
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), pcm) {
			t.Fatalf("octet-stream speak got (%d, %x), want (200, %x)", rec.Code, rec.Body.Bytes(), pcm)
		}
		if res := pl.checkSettings(t.Context(), settingsForm{}, "sk-test-key", srv.Client()); !res.Ok {
			t.Fatalf("checkSettings failed on octet-stream PCM: %+v", res)
		}
	})
}

func TestSpeakStopsAtAudioByteLimit(t *testing.T) {
	origURL := deepSeekTTSURL
	origLimit := ttsAudioByteLimit
	t.Cleanup(func() { deepSeekTTSURL = origURL; ttsAudioByteLimit = origLimit })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write(bytes.Repeat([]byte{1}, 100))
	}))
	defer srv.Close()
	deepSeekTTSURL = srv.URL + "/v1/tools/tts"
	ttsAudioByteLimit = 4

	pl := newPlugin(settingsForm{}, "sk-test-key", "en", nil)
	rec := httptest.NewRecorder()
	pl.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak",
		bytes.NewBufferString(`{"text":"hello"}`)))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status=%d body=%s, want 502 before audio commits", rec.Code, rec.Body.String())
	}
	if bytes.Count(rec.Body.Bytes(), []byte{1}) != 0 {
		t.Fatalf("audio beyond the byte limit was forwarded: %d bytes", rec.Body.Len())
	}
}

func TestSpeakAcceptsLangField(t *testing.T) {
	origURL := deepSeekTTSURL
	t.Cleanup(func() { deepSeekTTSURL = origURL })

	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write([]byte{1, 2, 3, 4})
	}))
	defer srv.Close()
	deepSeekTTSURL = srv.URL + "/v1/tools/tts"

	pl := newPlugin(settingsForm{}, "sk-test-key", "en", nil)
	h := pl.Handler()

	for _, body := range []string{
		`{"text":"hello","lang":"zh-Hans"}`,
		`{"text":"hello","voice":"tide","lang":"en"}`,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak",
			bytes.NewBufferString(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("body %s: status=%d body=%s, want 200", body, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Content-Type") != "audio/pcm" || rec.Body.Len() != 4 {
			t.Fatalf("body %s: unexpected audio response %d bytes", body, rec.Body.Len())
		}
	}

	before := hits
	for _, body := range []string{
		`{"text":"hello","Lang":"zh"}`,
		`{"text":"hello","lang":123}`,
		`{"text":"hello","extra":1}`,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak",
			bytes.NewBufferString(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s: status=%d body=%s, want 400", body, rec.Code, rec.Body.String())
		}
	}
	if hits != before {
		t.Fatalf("upstream called %d time(s) for rejected bodies", hits-before)
	}
}

func TestSpeakRejectsControlAndBidiCharsWhilePreservingSafeText(t *testing.T) {
	origURL := deepSeekTTSURL
	t.Cleanup(func() { deepSeekTTSURL = origURL })

	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write([]byte{1, 2, 3, 4})
	}))
	defer srv.Close()
	deepSeekTTSURL = srv.URL + "/v1/tools/tts"

	pl := newPlugin(settingsForm{}, "sk-test-key", "en", nil)
	h := pl.Handler()

	// Safe whitespace (\n, \t) and ZWJ emoji remain accepted.
	for _, body := range []string{
		`{"text":"line 1\nline 2\tok"}`,
		"{\"text\":\"family \U0001f469\u200d\U0001f467\"}",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("safe body %q rejected with %d: %s", body, rec.Code, rec.Body.String())
		}
	}

	before := hits
	for _, body := range []string{
		`{"text":"hello\u0000world"}`,
		`{"text":"hello\u001b[31m"}`,
		`{"text":"hello\u202eworld"}`,
		`{"text":"hello","lang":"en\u202e"}`,
		`{"text":"hello","lang":"en\nX: 1"}`,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("unsafe body %q got %d, want 400", body, rec.Code)
		}
	}
	if hits != before {
		t.Fatalf("upstream called %d times for unsafe speak bodies", hits-before)
	}
}

func TestRapidControlAndBidiGates(t *testing.T) {
	unsafeRunes := []rune{
		0x0000, 0x0007, 0x0008, 0x000B, 0x000C, 0x001B, 0x001F, 0x007F,
		0x0080, 0x0085, 0x009B, 0x009F,
		0x061C, 0x200E, 0x200F,
		0x202A, 0x202B, 0x202C, 0x202D, 0x202E,
		0x2066, 0x2067, 0x2068, 0x2069,
	}
	safeTextRunes := []rune{'\t', '\n', '\r', '\u200d'}

	var checked int
	rapid.Check(t, func(rt *rapid.T) {
		prefix := rapid.StringMatching(`[a-zA-Z0-9_-]{1,8}`).Draw(rt, "prefix")
		suffix := rapid.StringMatching(`[a-zA-Z0-9_-]{1,8}`).Draw(rt, "suffix")

		clean := prefix + suffix
		if hasUnsafeText(clean) || hasUnsafeToken(clean) || !validSecret(clean) {
			rt.Fatalf("clean string %q rejected by gates", clean)
		}

		safeRune := rapid.SampledFrom(safeTextRunes).Draw(rt, "safe_rune")
		withSafe := prefix + string(safeRune) + suffix
		if hasUnsafeText(withSafe) {
			rt.Fatalf("safe text rune %U rejected in %q", safeRune, withSafe)
		}
		if !hasUnsafeToken(withSafe) || validSecret(withSafe) {
			rt.Fatalf("token/secret gate accepted whitespace/format rune %U in %q", safeRune, withSafe)
		}

		badRune := rapid.SampledFrom(unsafeRunes).Draw(rt, "bad_rune")
		withBad := prefix + string(badRune) + suffix
		if !hasUnsafeText(withBad) {
			rt.Fatalf("hasUnsafeText accepted unsafe rune %U in %q", badRune, withBad)
		}
		if !hasUnsafeToken(withBad) || validSecret(withBad) {
			rt.Fatalf("token/secret gate accepted unsafe rune %U in %q", badRune, withBad)
		}
		checked++
	})
	minChecks := 50
	if testing.Short() {
		minChecks = 10
	}
	if checked < minChecks {
		t.Fatalf("anti-vacuity: checked=%d", checked)
	}
}
