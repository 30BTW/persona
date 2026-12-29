package volc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// ---- Red evidence for the audit hardening on unmodified main ----

// settings.check must reject duplicate/folded keys and a wrong value type
// before trying the service, even with no key.
func TestSettingsRPCRejectsMalformedConfig(t *testing.T) {
	fv := fake(t)
	pl := testPlugin(t, Form{}, "")
	raw := func(cfg string) json.RawMessage {
		params, _ := json.Marshal(wire.SettingsCheckParams{Config: json.RawMessage(cfg)})
		return params
	}
	for name, cfg := range map[string]string{
		"duplicate exact":  `{"voice":"a","voice":"b"}`,
		"duplicate folded": `{"voice":"a","VOICE":"b"}`,
		"wrong type":       `{"voice":123}`,
	} {
		out, err := pl.settings(context.Background(), "check", raw(cfg))
		if err != nil {
			continue // rejected at the RPC layer: still fail-closed
		}
		if res, ok := out.(wire.SettingsCheckResult); !ok || res.Ok {
			t.Errorf("%s: malformed config accepted: %+v", name, out)
		}
	}
	// Trailing tokens after the config object are invalid even though the
	// envelope around them is otherwise well formed; send the bytes verbatim.
	trailing := []byte(`{"config":{"voice":"a"}{"voice":"b"},"secrets":{"key":""}}`)
	if out, err := pl.settings(context.Background(), "check", trailing); err == nil {
		if res, ok := out.(wire.SettingsCheckResult); !ok || res.Ok {
			t.Errorf("trailing object accepted: %+v", out)
		}
	}
	if fv.Count() != 0 {
		t.Fatalf("a malformed check reached the service %d times", fv.Count())
	}

	// The envelope itself rejects duplicate keys while allowing additive fields.
	env := []byte(`{"config":{},"secrets":{"key":"k"},"config":{},"extra":1}`)
	if _, err := pl.settings(context.Background(), "check", env); err == nil {
		t.Error("duplicate envelope key accepted")
	}
}

func TestSpeakStrictBody(t *testing.T) {
	fv := fake(t)
	pl := testPlugin(t, Form{}, "k")
	cases := map[string]string{
		"duplicate key":   `{"text":"a","text":"b"}`,
		"folded key":      `{"text":"a","TEXT":"b"}`,
		"trailing scalar": `{"text":"a"} "x"`,
		"empty body":      ``,
		"whitespace body": "   \n\t",
		"null body":       `null`,
		"json array":      `[]`,
		"json scalar":     `"text"`,
		"unknown key":     `{"text":"a","extra":1}`,
		"case variant":    `{"TEXT":"a"}`,
		"case voice":      `{"text":"a","Voice":"zh_female_vv_uranus_bigtts"}`,
		"folded lang":     `{"text":"a","LANG":"zh-CN"}`,
		"nested unknown":  `{"text":"a","voice":{"x":1}}`,
	}
	for name, body := range cases {
		res := speak(t, pl, body, "full")
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status=%d, want 400", name, res.StatusCode)
		}
	}
	// A valid exact body (with every accepted key) is not rejected by the
	// strict decoder; it reaches the fake synthesis upstream.
	res := speak(t, pl, `{"text":"a","voice":"zh_female_vv_uranus_bigtts","lang":"zh-CN"}`, "full")
	if res.StatusCode != http.StatusOK {
		t.Errorf("valid exact body: status=%d, want 200", res.StatusCode)
	}
	if len(fv.Syntheses()) == 0 {
		t.Error("valid body never reached synthesis")
	}
	// Invalid UTF-8 must be rejected rather than replaced.
	res = speak(t, pl, `{"text":"a`+string([]byte{0xff})+`b"}`, "full")
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("invalid utf8: status=%d, want 400", res.StatusCode)
	}
}

// A 200 synthesis stream with no audio (empty, whitespace or null-only) is a
// malformed upstream and must fail closed, not look like success.
func TestEmptyTTSStreamFailsClosed(t *testing.T) {
	old := ttsURL
	t.Cleanup(func() { ttsURL = old })
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"empty 200", http.StatusOK, ""},
		{"whitespace 200", http.StatusOK, "   \n"},
		{"null 200", http.StatusOK, "null\n"},
		{"null data only", http.StatusOK, "{\"code\":0,\"data\":null}\n"},
		{"empty 204", http.StatusNoContent, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			ttsURL = srv.URL + "/api/v3/tts/unidirectional"
			pl := testPlugin(t, Form{}, "k")
			err := synthesizeOne(context.Background(), pl.client, credentials{key: "k"}, Voices[0], "x",
				func([]byte) error { return nil })
			if err == nil {
				t.Fatal("an audio-less synthesis response was accepted as success")
			}
			// A complete 200 stream with no PCM is the established no_audio case;
			// a non-200 status (such as 204) stays a generic upstream failure.
			if tc.status == http.StatusOK && !errors.Is(err, errNoAudio) {
				t.Fatalf("audio-less 200 stream classified as %v, want errNoAudio", err)
			}
		})
	}
}

// Network errors (including a URL with userinfo) must not carry credentials to
// the caller or the log.
func TestUpstreamErrorRedactsUserInfo(t *testing.T) {
	old := ttsURL
	t.Cleanup(func() { ttsURL = old })
	ttsURL = "http://user:passw0rd@127.0.0.1:1/api/v3/tts/unidirectional"
	client := &http.Client{
		CheckRedirect: rejectRedirects,
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, &url.Error{Op: "Post", URL: ttsURL, Err: errors.New("connection refused")}
		}),
	}
	err := synthesizeOne(context.Background(), client, credentials{key: "secret-key-123"}, Voices[0], "x",
		func([]byte) error { return nil })
	if err == nil {
		t.Fatal("expected a failure")
	}
	msg := err.Error()
	if strings.Contains(msg, "passw0rd") || strings.Contains(msg, "secret-key-123") {
		t.Fatalf("credential leaked in error: %q", msg)
	}
	var f *failure
	if !errors.As(err, &f) {
		t.Fatalf("error chain lost its *failure: %T", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A new fingerprint generation must not leave the previous one's status
// visible in memory.
func TestBoardLoadClearsStaleGeneration(t *testing.T) {
	dir := t.TempDir()
	b := board{}
	fp1 := fingerprint(credentials{key: "a"}, Form{})
	b.load(dir, fp1)
	b.put(fp1, serviceASR, &serviceState{OK: true, Source: sourceUse})
	fp2 := fingerprint(credentials{key: "b"}, Form{})
	b.load(dir, fp2)
	asr, tts := b.get()
	if asr != nil || tts != nil {
		t.Fatalf("stale cross-generation state after load: asr=%+v tts=%+v", asr, tts)
	}
}

// status.json must never be followed through a symlink on read; the atomic
// replace on write must replace the link itself, not its target.
func TestStatusFileSymlinkNotFollowed(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.json")
	fp := fingerprint(credentials{key: "k"}, Form{})
	raw, _ := json.Marshal(struct {
		Print string        `json:"print"`
		ASR   *serviceState `json:"asr"`
	}{Print: fp, ASR: &serviceState{OK: true, Source: sourceUse}})
	if err := os.WriteFile(target, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, statusFile)); err != nil {
		t.Skip("symlinks unsupported")
	}
	pl := testPlugin(t, Form{}, "k")
	pl.board.load(dir, fp)
	if asr, _ := pl.board.get(); asr != nil {
		t.Fatalf("read through a status.json symlink: %+v", asr)
	}
	pl.board.put(fp, serviceASR, &serviceState{OK: false, Source: sourceTest})
	info, err := os.Lstat(filepath.Join(dir, statusFile))
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		t.Fatalf("write did not replace the symlink with a regular file: %v %v", info, err)
	}
	if kept, err := os.ReadFile(target); err != nil || !strings.Contains(string(kept), `"ok":true`) {
		t.Fatalf("write followed the symlink target: %q", kept)
	}
}

// Clearing the credential on a new initialization must drop the old status.
func TestCredentialClearDropsStatus(t *testing.T) {
	dir := t.TempDir()
	pl := testPlugin(t, Form{}, "k")
	fp := fingerprint(pl.cred, pl.form)
	pl.board.load(dir, fp)
	pl.board.set(serviceASR, nil, 0, sourceUse)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pl.start(ctx, wire.InitializeParams{Config: mustJSON(Form{}), Secrets: map[string]string{}}, dir)
	select {
	case <-pl.selfTested:
	case <-time.After(5 * time.Second):
		t.Fatal("startup test did not finish")
	}
	if asr, tts := pl.board.get(); asr != nil || tts != nil {
		t.Fatalf("old status survived credential clear: asr=%+v tts=%+v", asr, tts)
	}
}

// Board generation property: random loads and writes must never expose a
// different generation's state. 12 bounded seeds with anti-vacuity.
func TestBoardGenerationProperty(t *testing.T) {
	const seeds = 12
	for seed := int64(1); seed <= seeds; seed++ {
		t.Run("seed", func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed))
			dir := t.TempDir()
			b := board{}
			prints := []string{"fp-a", "fp-b", "fp-c"}
			current := prints[rng.Intn(len(prints))]
			b.load(dir, current)
			filePrint := current
			mismatches, writes := 0, 0
			for step := 0; step < 40; step++ {
				if rng.Intn(3) == 0 {
					target := prints[rng.Intn(len(prints))]
					b.load(dir, target)
					if target != filePrint {
						mismatches++
						if asr, tts := b.get(); asr != nil || tts != nil {
							t.Fatalf("seed %d step %d: stale state after load %q (file %q)",
								seed, step, target, filePrint)
						}
						current = target
					} else {
						current = target
					}
				}
				if rng.Intn(2) == 0 {
					b.put(current, serviceASR, &serviceState{OK: true, Source: sourceUse})
					filePrint = current
					writes++
				}
			}
			if mismatches == 0 {
				t.Fatalf("seed %d never switched generation; vacuous", seed)
			}
			if writes == 0 {
				t.Fatalf("seed %d never wrote; vacuous", seed)
			}
		})
	}
}

// Concurrent initialization generations and HTTP reads must be race-free.
func TestInitConcurrentWithStatusReads(t *testing.T) {
	pl := testPlugin(t, Form{}, "")
	srv := httptest.NewServer(pl.Handler())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	configs := []wire.InitializeParams{
		{Config: mustJSON(Form{Voice: Voices[0]}), Secrets: map[string]string{}},
		{Config: mustJSON(Form{Voice: Voices[1]}), Secrets: map[string]string{}},
		{Config: json.RawMessage(`{}`), Secrets: map[string]string{}},
	}
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				pl.start(ctx, configs[(i+g)%len(configs)], t.TempDir())
			}
		}(g)
	}
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				for _, p := range []string{"/transcription/volc/info", "/speech/volc/info"} {
					res, err := http.Get(srv.URL + p)
					if err == nil {
						_ = res.Body.Close()
					}
				}
			}
		}()
	}
	wg.Wait()
}

// TestSessionClockProperty drives the streaming session's clock mapping
// (normal audio sends and holes) with bounded seeded random durations and checks
// the recording-time invariants the ordering and sentence windows rely on.
// 12 seeds; anti-vacuity guarantees holes and real packets were exercised.
func TestSessionClockProperty(t *testing.T) {
	const seeds = 12
	for seed := int64(1); seed <= seeds; seed++ {
		t.Run("seed", func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed*7919 + 1))
			ss := &sess{at: 0}
			pos := 0.0
			sends, holes := 0, 0
			for step := 0; step < 30; step++ {
				if step%5 == 4 {
					// A hole: recording time jumps while the service clock does not.
					skip := 0.5 + rng.Float64()*4.0
					ss.moved(0, pos+skip)
					pos += skip
					holes++
					continue
				}
				sent := 0.05 + rng.Float64()*0.45
				ss.moved(sent, pos+sent)
				pos += sent
				sends++
			}
			if holes < 5 || sends < 20 || ss.svc <= 0 {
				t.Fatalf("seed %d vacuous: sends=%d holes=%d svc=%v", seed, sends, holes, ss.svc)
			}

			// rec must be monotonic across the service timeline and stay within
			// the recording span the session has reached.
			var prev float64
			for ms := 0; ms <= int(ss.svc*1000); ms += 250 {
				got := ss.rec(ms, false)
				if got+1e-9 < prev {
					t.Fatalf("seed %d: rec went backwards at %d ms: %v < %v", seed, ms, got, prev)
				}
				if got < ss.at-0.01 || got > pos+0.01 {
					t.Fatalf("seed %d: rec %v out of [at=%v, pos=%v]", seed, got, ss.at, pos)
				}
				prev = got
			}

			// A sentence's span must not run backwards or grow beyond the
			// service duration (a hole clips its end).
			for i := 0; i < 20; i++ {
				startMS := int(rng.Float64() * ss.svc * 1000)
				endMS := startMS + int(rng.Float64()*2000)
				if endMS > int(ss.svc*1000) {
					endMS = int(ss.svc * 1000)
				}
				start, end := ss.span(startMS, endMS)
				if end+1e-9 < start {
					t.Fatalf("seed %d: span backwards %v..%v", seed, start, end)
				}
				if end-start > float64(endMS-startMS)/1000+0.02 {
					t.Fatalf("seed %d: span %v..%v longer than service %v", seed, start, end,
						float64(endMS-startMS)/1000)
				}
			}
		})
	}
}

// The error chain must survive context cancellation through the HTTP call and
// the redaction wrapper.
func TestCanceledContextPreservesChain(t *testing.T) {
	old := ttsURL
	t.Cleanup(func() { ttsURL = old })
	ttsURL = "http://127.0.0.1:1/api/v3/tts/unidirectional"
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := synthesizeOne(ctx, &http.Client{CheckRedirect: rejectRedirects}, credentials{key: "k"},
		Voices[0], "x", func([]byte) error { return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("context.Canceled not preserved: %v", err)
	}
}

func TestCloseResponseOnError(t *testing.T) {
	body := &trackingBody{}
	closeResponseOnError(&http.Response{Body: body}, errors.New("redirect refused"))
	if body.closes != 1 {
		t.Fatalf("closes=%d, want 1", body.closes)
	}
	body.closes = 0
	closeResponseOnError(&http.Response{Body: body}, nil)
	if body.closes != 0 {
		t.Fatalf("closed on success: %d", body.closes)
	}
	closeResponseOnError(nil, errors.New("no response")) // must not panic
}

type trackingBody struct{ closes int }

func (b *trackingBody) Read([]byte) (int, error) { return 0, errors.New("eof") }
func (b *trackingBody) Close() error             { b.closes++; return nil }

func TestRedaction(t *testing.T) {
	cases := []struct {
		name, in, wantGone string
	}{
		{"userinfo", "Post \"http://user:p@ssw0rd@h/x?y=1\"", "p@ssw0rd"},
		{"userinfo at end", "dial wss://u:secret@host/api", "secret"},
		{"paren in password", "https://user:sec)ret@host.example/x", "sec)ret"},
		{"paren password keeps host", "https://user:sec)ret@host.example/x", "sec)ret"},
		{"proxy wrapper paren", "proxy(https://u:secretpw@h):a@b", "secretpw"},
		{"authorization header", "Authorization: Bearer abc123token", "abc123token"},
		{"colonless bearer", "Bearer abc123token", "abc123token"},
		{"colonless basic", "Basic dXNlcjpw", "dXNlcjpw"},
		{"proxy header", "Proxy-Authorization: Basic dXNlcjpw", "dXNlcjpw"},
		{"api access key", "X-Api-Access-Key: 9f8e7d6c", "9f8e7d6c"},
		{"api key colon", "X-Api-Key: 9f8e7d6c", "9f8e7d6c"},
		{"api key equals", "x-api-key=eqkey123", "eqkey123"},
		{"api_key equals", "api_key=apikeyvalue", "apikeyvalue"},
		{"token equals", "token=tokvalue", "tokvalue"},
		{"access_token equals", "access_token=acctokvalue", "acctokvalue"},
		{"query token", "https://h/x?token=tokvalue&z=1", "tokvalue"},
		{"query key", "https://h/x?key=keyvalue", "keyvalue"},
	}
	for _, tc := range cases {
		out := redactSecrets(tc.in, "configured-key")
		if strings.Contains(out, tc.wantGone) {
			t.Errorf("%s: secret still present: %q", tc.name, out)
		}
		if !strings.Contains(out, "[REDACTED]") {
			t.Errorf("%s: no redaction marker: %q", tc.name, out)
		}
	}
	// The host after a parenthesized password must survive so the error stays
	// useful, while the password does not.
	out := redactSecrets("https://user:sec)ret@host.example/x", "")
	if !strings.Contains(out, "host.example") || strings.Contains(out, "sec)ret") {
		t.Fatalf("paren password redaction wrong: %q", out)
	}
	// A credential keyword without a separator is ordinary prose, not a leak.
	if out := redactSecrets("the token count is 5", ""); strings.Contains(out, "[REDACTED]") {
		t.Fatalf("separator-less non-scheme keyword over-redacted: %q", out)
	}
	// The configured key itself is removed even without a URL.
	if out := redactSecrets("failed with configured-key here", "configured-key"); strings.Contains(out, "configured-key") {
		t.Fatalf("configured key leaked: %q", out)
	}
	// failure.Error applies the same scan.
	f := &failure{service: "tts", kind: failNetwork, err: errors.New(`Post "http://u:pw@h/x"`)}
	if strings.Contains(f.Error(), "pw") {
		t.Fatalf("failure.Error leaked userinfo: %q", f.Error())
	}
}

// Exact outputs pin both halves of the redaction contract: the credential is
// hidden while the surrounding ordinary words and punctuation survive.
func TestRedactionExactOutputs(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"letter bearer token", "Bearer mysecretkey failed", "Bearer [REDACTED] failed"},
		{"letter access key", "X-Api-Access-Key: myalphakey rejected", "X-Api-Access-Key: [REDACTED] rejected"},
		{"letter token assignment", "token: mysecret failed", "token: [REDACTED] failed"},
		{"authorization scheme", "Authorization: Bearer mysecretkey failed", "Authorization: Bearer [REDACTED] failed"},
		{"basic prefix is not a scheme", "basically ok", "basically ok"},
		{"basic underscore assignment", "basic_auth=1", "basic_auth=1"},
		{"query inside proxy paren", "proxy(https://api.example/tts?token=secret123)", "proxy(https://api.example/tts?token=[REDACTED])"},
		{"equal api key", "api_key=apikeyvalue", "api_key=[REDACTED]"},
		{"colonless basic", "Basic dXNlcjpw", "Basic [REDACTED]"},
	}
	for _, tc := range cases {
		got := redactSecrets(tc.in, "")
		if got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
}

// BCP 47 hints with script/region subtags are accepted; the shape allows any
// number of subtags and the rune bound still rejects an over-long hint.
func TestSpeakLanguageTagShape(t *testing.T) {
	fake(t)
	pl := testPlugin(t, Form{}, "k")
	for _, lang := range []string{"zh-CN", "zh-Hans", "zh-Hans-CN", "zh-Hant-TW", "sr-Cyrl-RS", "en-001",
		"zh-Hans-CN-zz-qq"} {
		res := speak(t, pl, `{"text":"a","lang":"`+lang+`"}`, "full")
		if res.StatusCode != http.StatusOK {
			t.Errorf("lang %q rejected: status=%d", lang, res.StatusCode)
		}
	}
	long := "zh-aaaaaaaa-bbbbbbbb-cccccccc-dddddddd" // regex-valid but over maxLanguageRunes
	for _, lang := range []string{"english", "zh--CN", long} {
		res := speak(t, pl, `{"text":"a","lang":"`+lang+`"}`, "full")
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("lang %q accepted: status=%d, want 400", lang, res.StatusCode)
		}
	}
}

// A clean 200 stream with no PCM fails closed but keeps the established 504
// no_audio code rather than becoming a generic upstream failure.
func TestSpeakEmptyStreamNoAudioStatus(t *testing.T) {
	fake(t)
	old := ttsURL
	t.Cleanup(func() { ttsURL = old })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	ttsURL = srv.URL + "/api/v3/tts/unidirectional"
	pl := testPlugin(t, Form{}, "k")
	res := speak(t, pl, `{"text":"a"}`, "full")
	if res.StatusCode != http.StatusGatewayTimeout || errCode(t, res) != "no_audio" {
		t.Fatalf("empty stream: status=%d code=%q, want 504 no_audio", res.StatusCode, errCode(t, res))
	}
}

func TestClientMessageCap(t *testing.T) {
	long := strings.Repeat("a", 500)
	if got := limitRunes(long, 200); len([]rune(got)) != 200 {
		t.Fatalf("len=%d, want 200", len([]rune(got)))
	}
}

func TestBiDiAndControlValidation(t *testing.T) {
	// Construct the marks from code points (the Go escapes \\u202e and \\u061c)
	// so this source never carries raw directional bytes.
	for _, mark := range []rune{0x202E, 0x061C, 0x200E, 0x202A} {
		s := "a" + string(mark) + "b"
		if !hasUnsafeToken(s) {
			t.Errorf("BiDi mark %x accepted in token: %q", mark, s)
		}
		if !hasUnsafeText(s) {
			t.Errorf("BiDi mark %x accepted in text: %q", mark, s)
		}
	}
	if hasUnsafeText("line1\nline2\ttab") {
		t.Error("ordinary newline/tab rejected in text")
	}
	if validToken("zh_female_vv_uranus_bigtts", maxVoiceRunes) != true {
		t.Error("normal voice rejected")
	}
}

func TestDecodeFormStrictness(t *testing.T) {
	for _, raw := range []string{"", "null", `{}`, `{"voice":"zh_female_vv_uranus_bigtts"}`,
		`{"advanced":{"app_id":"1234","voice_id":"abc-1.2"}}`,
		`{"future_additive":true}`} {
		if _, err := decodeForm(json.RawMessage(raw)); err != nil {
			t.Errorf("valid form %q rejected: %v", raw, err)
		}
	}
	for _, raw := range []string{`{"VOICE":"x"}`, `{"advanced":{"APP_ID":"1"}}`,
		`{"voice":"bad voice"}`, `{"advanced":{"voice_id":"a b"}}`,
		`{"advanced":{"app_id":"a@b"}}`,
		`{"read_answers":"yes"}`} {
		if _, err := decodeForm(json.RawMessage(raw)); err == nil {
			t.Errorf("invalid form accepted: %q", raw)
		}
	}
}

// load must drop a previously resolved status path when the new generation has
// no usable data directory, so a later save cannot write into the old dir.
func TestBoardLoadClearsPath(t *testing.T) {
	dir := t.TempDir()
	b := board{}
	fp := fingerprint(credentials{key: "a"}, Form{})
	b.load(dir, fp)
	if b.path == "" {
		t.Fatal("path not set after a valid load")
	}
	b.load("", fp)
	if b.path != "" {
		t.Fatalf("path survived an empty directory: %q", b.path)
	}
	file := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.load(file, fp)
	if b.path != "" {
		t.Fatalf("path survived a non-directory: %q", b.path)
	}
}

// reset must clear the path as well as the generation and states.
func TestBoardResetClearsPath(t *testing.T) {
	dir := t.TempDir()
	b := board{}
	b.load(dir, fingerprint(credentials{key: "a"}, Form{}))
	b.reset()
	if b.path != "" || b.print != "" {
		t.Fatalf("reset left path=%q print=%q", b.path, b.print)
	}
}

// writeStatusFile refuses an oversize document before touching the directory.
func TestWriteStatusFileSizeLimit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, statusFile)
	if err := writeStatusFile(path, make([]byte, statusFileMax+1)); err == nil {
		t.Fatal("oversized status document accepted")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oversized write created a file: %v", err)
	}
	if err := writeStatusFile(path, make([]byte, statusFileMax)); err != nil {
		t.Fatalf("boundary-size document rejected: %v", err)
	}
	if err := writeStatusFile(path, []byte(`{"print":"x"}`)); err != nil {
		t.Fatalf("small document rejected: %v", err)
	}
}

func readStatusFor(t *testing.T, dir string) struct {
	Print string        `json:"print"`
	ASR   *serviceState `json:"asr"`
	TTS   *serviceState `json:"tts"`
} {
	t.Helper()
	raw, ok, err := readStatusFile(filepath.Join(dir, statusFile))
	if err != nil || !ok {
		t.Fatalf("status file missing/unreadable: ok=%v err=%v", ok, err)
	}
	var kept struct {
		Print string        `json:"print"`
		ASR   *serviceState `json:"asr"`
		TTS   *serviceState `json:"tts"`
	}
	if err := json.Unmarshal(raw, &kept); err != nil {
		t.Fatalf("status file invalid JSON: %v", err)
	}
	return kept
}

// startupTest must probe the snapshot/print handed to it at init, not a
// re-read current generation, and a late result for an old generation must be
// dropped when the new generation is current and already persisted.
func TestStartupTestUsesPassedSnapshot(t *testing.T) {
	fast(t)
	fv := fake(t)
	dir := t.TempDir()

	// Generation C is current and already has an ASR outcome on disk; its TTS
	// slot stays empty so the startup "already tested" guard still runs.
	formC := Form{Voice: Voices[1]}
	credC := formC.cred("c-key")
	printC := fingerprint(credC, formC)
	seed := board{}
	seed.load(dir, printC)
	seed.put(printC, serviceASR, &serviceState{OK: true, Source: sourceUse})

	pl := testPlugin(t, Form{}, "b-key")
	pl.cfgMu.Lock()
	pl.form, pl.cred = formC, credC
	pl.cfgMu.Unlock()
	pl.board.load(dir, printC)

	// Generation A captured at the original initialization.
	cfgA := pluginConfig{form: Form{Voice: Voices[0]}, cred: credentials{key: "a-key"}, client: pl.client}
	printA := fingerprint(cfgA.cred, cfgA.form)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pl.startupTest(ctx, cfgA, printA)

	syn := fv.Syntheses()
	if len(syn) == 0 {
		t.Fatal("passed snapshot did not drive synthesis")
	}
	if got := syn[0].Header.Get("X-Api-Key"); got != "a-key" {
		t.Fatalf("startupTest probed re-read generation key %q, want passed a-key", got)
	}
	asr, tts := pl.board.get()
	if asr == nil || !asr.OK || asr.Source != sourceUse || tts != nil {
		t.Fatalf("current generation C memory changed by stale A result: asr=%+v tts=%+v", asr, tts)
	}
	kept := readStatusFor(t, dir)
	if kept.Print != printC || kept.ASR == nil || !kept.ASR.OK || kept.ASR.Source != sourceUse || kept.TTS != nil {
		t.Fatalf("stale A result overwrote generation C status file: %+v", kept)
	}
}

// statusAction must not overwrite a newer generation's status.json when settings
// change while its probe is in flight.
func TestStatusActionAttributesToStartGeneration(t *testing.T) {
	fast(t)
	fake(t)
	dir := t.TempDir()

	// The new generation C (empty key) is already persisted before A's probe ends.
	printC := fingerprint(credentials{}, Form{})
	seed := board{}
	seed.load(dir, printC)
	seed.put(printC, serviceASR, &serviceState{OK: true, Source: sourceUse})
	seed.put(printC, serviceTTS, &serviceState{OK: true, Source: sourceUse})

	pl := testPlugin(t, Form{Voice: Voices[0]}, "a-key")
	printA := fingerprint(pl.cred, pl.form)
	pl.board.load(dir, printA)

	// Block the TTS upstream until the test swaps the generation.
	oldTTS := ttsURL
	t.Cleanup(func() { ttsURL = oldTTS })
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, "{\"code\":0,\"data\":%q}\n", base64.StdEncoding.EncodeToString(make([]byte, 480)))
		_, _ = io.WriteString(w, "{\"code\":20000000,\"message\":\"ok\",\"data\":null}\n")
	}))
	defer srv.Close()
	ttsURL = srv.URL + "/api/v3/tts/unidirectional"

	uiReq := &ext.UIRequest{UIParams: wire.UIParams{Contribution: StatusPage, Action: "test", Locale: "en"}}
	done := make(chan error, 1)
	go func() {
		_, err := pl.statusAction(context.Background(), uiReq)
		done <- err
	}()

	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("TTS probe never reached the upstream")
	}

	// Re-initialize with an empty key while the probe is in flight: generation C.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := pl.start(ctx, wire.InitializeParams{Config: mustJSON(Form{}), Secrets: map[string]string{}}, dir); err != nil {
		t.Fatalf("re-init during probe failed: %v", err)
	}

	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("statusAction error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("statusAction did not finish after release")
	}

	// The stale A result is dropped entirely: C memory and its file stay as they
	// were, and the file is not rewritten with generation A.
	asr, tts := pl.board.get()
	if asr == nil || !asr.OK || asr.Source != sourceUse || tts == nil || !tts.OK || tts.Source != sourceUse {
		t.Fatalf("new generation C memory changed by late A result: asr=%+v tts=%+v", asr, tts)
	}
	kept := readStatusFor(t, dir)
	if kept.Print != printC || kept.ASR == nil || kept.ASR.Source != sourceUse ||
		kept.TTS == nil || kept.TTS.Source != sourceUse {
		t.Fatalf("late A probe overwrote generation C status file: %+v", kept)
	}
}

// In-flight speak and transcription requests from an older generation must not
// stamp their failure onto a newer valid key's board or status.json (which
// would mark the new key key_rejected).
func TestSpeakAndTranscribeFenceStatusBoardByGeneration(t *testing.T) {
	seedHealthyB := func(t *testing.T, dir string) (Form, string) {
		t.Helper()
		formB := Form{Voice: Voices[1]}
		printB := fingerprint(formB.cred("key-b"), formB)
		seed := board{}
		seed.load(dir, printB)
		seed.put(printB, serviceASR, &serviceState{OK: true, Source: sourceUse})
		seed.put(printB, serviceTTS, &serviceState{OK: true, Source: sourceUse})
		return formB, printB
	}
	reinitToB := func(t *testing.T, pl *Plugin, dir string, formB Form) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		if err := pl.start(ctx, wire.InitializeParams{
			Config:  mustJSON(formB),
			Secrets: map[string]string{SecretKey: "key-b"},
		}, dir); err != nil {
			t.Fatalf("re-init to generation B failed: %v", err)
		}
		select {
		case <-pl.selfTested:
		case <-time.After(5 * time.Second):
			t.Fatal("startupTest for seeded generation B did not finish")
		}
	}
	assertHealthyB := func(t *testing.T, pl *Plugin, dir, printB string) {
		t.Helper()
		if pl.keyRejected(printB, serviceASR) || pl.keyRejected(printB, serviceTTS) {
			t.Fatalf("valid generation B marked key_rejected: asr=%v tts=%v", pl.keyRejected(printB, serviceASR), pl.keyRejected(printB, serviceTTS))
		}
		asr, tts := pl.board.get()
		if asr == nil || !asr.OK || asr.Source != sourceUse || tts == nil || !tts.OK || tts.Source != sourceUse {
			t.Fatalf("generation B memory corrupted by stale A request: asr=%+v tts=%+v", asr, tts)
		}
		kept := readStatusFor(t, dir)
		if kept.Print != printB || kept.ASR == nil || !kept.ASR.OK || kept.ASR.Source != sourceUse ||
			kept.TTS == nil || !kept.TTS.OK || kept.TTS.Source != sourceUse {
			t.Fatalf("generation B status.json corrupted by stale A request: %+v", kept)
		}
	}

	t.Run("serveSpeak", func(t *testing.T) {
		fast(t)
		dir := t.TempDir()
		formB, printB := seedHealthyB(t, dir)

		oldTTS := ttsURL
		t.Cleanup(func() { ttsURL = oldTTS })
		entered := make(chan struct{})
		var once, releaseOnce sync.Once
		release := make(chan struct{})
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			once.Do(func() { close(entered) })
			<-release
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":45000010,"message":"invalid api key"}`)
		}))
		defer srv.Close()
		defer unblock()
		ttsURL = srv.URL + "/api/v3/tts/unidirectional"

		pl := testPlugin(t, Form{Voice: Voices[0]}, "key-a")
		pl.board.load(dir, fingerprint(pl.cred, pl.form))

		done := make(chan struct{})
		go func() {
			defer close(done)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/speech/volc/speak", strings.NewReader(`{"text":"hi"}`))
			pl.Handler().ServeHTTP(rec, req)
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("speak never reached upstream")
		}
		reinitToB(t, pl, dir, formB)
		unblock()
		<-done
		assertHealthyB(t, pl, dir, printB)
	})

	t.Run("transcription", func(t *testing.T) {
		fast(t)
		dir := t.TempDir()
		formB, printB := seedHealthyB(t, dir)

		oldASR := asrBase
		t.Cleanup(func() { asrBase = oldASR })
		entered := make(chan struct{})
		var once, releaseOnce sync.Once
		release := make(chan struct{})
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			once.Do(func() { close(entered) })
			<-release
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":45000010,"message":"invalid api key"}`)
		}))
		defer srv.Close()
		defer unblock()
		asrBase = "ws" + strings.TrimPrefix(srv.URL, "http") + "/"

		pl := testPlugin(t, Form{Voice: Voices[0]}, "key-a")
		pl.board.load(dir, fingerprint(pl.cred, pl.form))

		m := dialJob(t, pl)
		m.send(wire.TranscriptionFrame{Type: wire.TFStart, Mode: wire.TranscriptionLive})
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("ASR dial never reached upstream")
		}
		reinitToB(t, pl, dir, formB)
		unblock()
		if _, errFrame := m.until(wire.TFError); !errFrame.Fatal || errFrame.Code != wire.TEUpstreamForbidden {
			t.Fatalf("expected fatal upstream_forbidden from stale dial, got %+v", errFrame)
		}
		assertHealthyB(t, pl, dir, printB)
	})
}

// An outcome kept for one settings generation must never be shown as the
// current generation's status: a refused key from the previous generation
// cannot mark the new key key_rejected on the info routes or the status page.
func TestInfoAndStatusIgnoreOtherGenerationBoard(t *testing.T) {
	fake(t)
	dir := t.TempDir()
	formA := Form{Voice: Voices[0]}
	printA := fingerprint(formA.cred("key-a"), formA)
	seed := board{}
	seed.load(dir, printA)
	seed.put(printA, serviceASR, &serviceState{OK: false, Kind: failForbidden, Source: sourceTest})
	seed.put(printA, serviceTTS, &serviceState{OK: false, Kind: failForbidden, Source: sourceTest})

	formB := Form{Voice: Voices[1]}
	pl := testPlugin(t, formB, "key-b")
	// The board still holds generation A while the settings are generation B:
	// the state a re-initialization passes through before its board is loaded.
	pl.board.load(dir, printA)

	srv := httptest.NewServer(pl.Handler())
	defer srv.Close()
	for _, path := range []string{"/speech/volc/info", "/transcription/volc/info"} {
		res, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		err = json.NewDecoder(res.Body).Decode(&v)
		res.Body.Close()
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d %v %v", path, res.StatusCode, v, err)
		}
		if setup, ok := v["setup"]; ok {
			t.Fatalf("%s reported generation A's refusal under generation B: setup=%v", path, setup)
		}
	}

	v, err := pl.renderStatus(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: StatusPage, Locale: "en"}})
	if err != nil {
		t.Fatal(err)
	}
	rows := v.Sections[0].Items
	for _, row := range rows[:2] {
		if row.Badge != nil || row.Value != message("en", "untested") {
			t.Fatalf("status row %s exposed generation A's outcome under generation B: %+v", row.Key, row)
		}
	}
}

// settings.check must not trust another generation's healthy status to skip
// probing the settings in effect.
func TestSettingsCheckDoesNotReuseOtherGenerationBoard(t *testing.T) {
	fast(t)
	fv := fake(t)
	dir := t.TempDir()
	form := Form{Voice: Voices[0]}
	printA := fingerprint(form.cred("key-a"), form)
	pl := testPlugin(t, form, "key-b")
	pl.board.load(dir, printA)
	pl.board.put(printA, serviceASR, &serviceState{OK: true, Source: sourceTest})
	pl.board.put(printA, serviceTTS, &serviceState{OK: true, Source: sourceTest})

	before := fv.Count() + len(fv.Syntheses())
	res := pl.checkSettings(context.Background(), form, "key-b", pl.client)
	if !res.Ok {
		t.Fatalf("checkSettings: %+v", res)
	}
	if fv.Count()+len(fv.Syntheses()) == before {
		t.Fatal("checkSettings trusted generation A's healthy status instead of probing generation B")
	}
}

// Generation-fenced reads: the status page and keyRejected expose only the
// settings generation the board currently holds, never another generation's
// outcomes. Verified with rapid property testing and anti-vacuity counters.
func TestRapidBoardGenerationFencedReads(t *testing.T) {
	form := Form{Voice: Voices[0]}
	curPrint := fingerprint(form.cred("key-b"), form)
	otherPrint := fingerprint(form.cred("key-a"), form)
	prints := []string{curPrint, otherPrint}
	services := []string{serviceASR, serviceTTS}

	var totalSwitches, totalResets, totalMatchedViews, totalMismatchedViews, totalLiveWrites, totalFencedWrites int
	rapid.Check(t, func(rt *rapid.T) {
		pl := testPlugin(t, form, "key-b")
		boardPrint := curPrint
		var asrState, ttsState *serviceState
		checkView := func() {
			v := pl.statusView("en")
			rows := v.Sections[0].Items
			if len(rows) < 2 {
				rt.Fatalf("status view has %d rows", len(rows))
			}
			match := boardPrint == curPrint
			if match {
				totalMatchedViews++
			} else {
				totalMismatchedViews++
			}
			exp := [2]*serviceState{asrState, ttsState}
			if !match {
				exp = [2]*serviceState{nil, nil}
			}
			for i, svc := range services {
				st := exp[i]
				wantRejected := st != nil && !st.OK && st.Kind == failForbidden
				if got := pl.keyRejected(curPrint, svc); got != wantRejected {
					rt.Fatalf("keyRejected(curPrint, %s) = %v, want %v (board %s, current %s)",
						svc, got, wantRejected, boardPrint, curPrint)
				}
				row := rows[i]
				switch {
				case st == nil:
					if row.Badge != nil || row.Value != message("en", "untested") {
						rt.Fatalf("row %s = (value %q, badge %+v, subtitle %q), want untested (board %s, current %s)",
							row.Key, row.Value, row.Badge, row.Subtitle, boardPrint, curPrint)
					}
				case st.OK:
					if row.Badge == nil || row.Badge.Tone != "positive" {
						rt.Fatalf("row %s = (value %q, badge %+v, subtitle %q), want positive badge",
							row.Key, row.Value, row.Badge, row.Subtitle)
					}
				default:
					if row.Badge == nil || row.Badge.Tone != "danger" {
						rt.Fatalf("row %s = (value %q, badge %+v, subtitle %q), want danger badge",
							row.Key, row.Value, row.Badge, row.Subtitle)
					}
				}
			}
		}
		write := func(target, service string, err error, st *serviceState) {
			pl.board.recordIfCurrent(target, service, err, 0, sourceUse)
			if target != boardPrint {
				totalFencedWrites++
				return
			}
			totalLiveWrites++
			if service == serviceASR {
				asrState = st
			} else {
				ttsState = st
			}
		}
		steps := rapid.IntRange(10, 40).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			switch rapid.IntRange(0, 4).Draw(rt, "op") {
			case 0:
				next := prints[rapid.IntRange(0, len(prints)-1).Draw(rt, "gen")]
				if next != boardPrint {
					totalSwitches++
				}
				boardPrint = next
				pl.board.load("", boardPrint)
				asrState, ttsState = nil, nil
			case 1:
				totalResets++
				boardPrint = ""
				pl.board.reset()
				asrState, ttsState = nil, nil
			case 2:
				target := prints[rapid.IntRange(0, len(prints)-1).Draw(rt, "target")]
				service := services[rapid.IntRange(0, 1).Draw(rt, "svc")]
				if rapid.Bool().Draw(rt, "ok") {
					write(target, service, nil, &serviceState{OK: true, Source: sourceUse})
				} else {
					write(target, service, errors.New("failed"), &serviceState{OK: false, Kind: failFailed, Source: sourceUse})
				}
			case 3:
				target := prints[rapid.IntRange(0, len(prints)-1).Draw(rt, "target_forbid")]
				service := services[rapid.IntRange(0, 1).Draw(rt, "svc_forbid")]
				write(target, service, &failure{kind: failForbidden}, &serviceState{OK: false, Kind: failForbidden, Source: sourceUse})
			case 4:
				checkView()
			}
		}
		checkView()
	})
	if totalSwitches == 0 || totalResets == 0 || totalMatchedViews == 0 || totalMismatchedViews == 0 || totalLiveWrites == 0 || totalFencedWrites == 0 {
		t.Fatalf("property test vacuous: switches=%d resets=%d matched=%d mismatched=%d liveWrites=%d fencedWrites=%d",
			totalSwitches, totalResets, totalMatchedViews, totalMismatchedViews, totalLiveWrites, totalFencedWrites)
	}
}

// A transcription job outlives its HTTP request (the socket is hijacked) but
// not the program: when initialize's context ends, the job closes the manager's
// socket and its upstream sessions.
func TestTranscriptionJobStopsWhenProgramContextEnds(t *testing.T) {
	fast(t)
	fake(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pl := testPlugin(t, Form{}, "key")
	if err := pl.start(ctx, wire.InitializeParams{
		Config:  mustJSON(Form{}),
		Secrets: map[string]string{SecretKey: "key"},
	}, t.TempDir()); err != nil {
		t.Fatalf("start: %v", err)
	}
	select {
	case <-pl.selfTested:
	case <-time.After(5 * time.Second):
		t.Fatal("startup test did not finish")
	}

	m := dialJob(t, pl)
	m.send(wire.TranscriptionFrame{Type: wire.TFStart, Mode: wire.TranscriptionLive})
	m.until(wire.TFReady)
	cancel()

	deadline := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-m.frames:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("transcription job did not stop when the program context ended")
		}
	}
}

// A read-aloud stops when the program stops: the handler returns promptly with
// a service-unavailable status instead of holding the HTTP drain, and the
// saved settings' healthy status is not overwritten with a failure.
func TestSpeakStopsWhenProgramContextEnds(t *testing.T) {
	fast(t)
	fake(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pl := testPlugin(t, Form{}, "key")
	if err := pl.start(ctx, wire.InitializeParams{
		Config:  mustJSON(Form{}),
		Secrets: map[string]string{SecretKey: "key"},
	}, t.TempDir()); err != nil {
		t.Fatalf("start: %v", err)
	}
	select {
	case <-pl.selfTested:
	case <-time.After(5 * time.Second):
		t.Fatal("startup test did not finish")
	}
	if asr, tts := pl.board.get(); asr == nil || !asr.OK || tts == nil || !tts.OK {
		t.Fatalf("startup test did not seed healthy status: asr=%+v tts=%+v", asr, tts)
	}

	oldTTS := ttsURL
	t.Cleanup(func() { ttsURL = oldTTS })
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered) })
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) }) // runs before srv.Close (LIFO)
	ttsURL = srv.URL + "/api/v3/tts/unidirectional"

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/speech/volc/speak", strings.NewReader(`{"text":"hi"}`))
		pl.Handler().ServeHTTP(rec, req)
		done <- rec
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("speak never reached the upstream")
	}
	cancel()
	select {
	case rec := <-done:
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("stopped speak status = %d, want 503 (%s)", rec.Code, rec.Body.String())
		}
		var v struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || v.Code != "upstream_unavailable" {
			t.Fatalf("stopped speak body %q: %v", rec.Body.String(), err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("speak did not stop when the program context ended")
	}
	if asr, tts := pl.board.get(); asr == nil || !asr.OK || tts == nil || !tts.OK {
		t.Fatalf("stopping the program overwrote the healthy status: asr=%+v tts=%+v", asr, tts)
	}
}

// The ready deadline counts from the manager's start frame, not from when the
// websocket happened to be opened.
func TestReadyDeadlineCountsFromStart(t *testing.T) {
	old := readyWait
	readyWait = time.Minute
	t.Cleanup(func() { readyWait = old })

	oldDial := asrDial
	t.Cleanup(func() { asrDial = oldDial })
	asrDial = func(ctx context.Context, _ string, _ http.Header) (*websocket.Conn, *http.Response, error) {
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}

	pl := testPlugin(t, Form{}, "k")
	ctx, cancel := context.WithCancel(context.Background())
	j := &job{pl: pl, ctx: ctx, cancel: cancel, began: time.Now().Add(-2 * readyWait),
		in: make(chan inMsg, 1), evs: make(chan sessEv, 1), ups: make(chan dialed, 1)}
	t.Cleanup(func() {
		cancel()
		j.dialWG.Wait()
	})
	j.onStart(wire.TranscriptionFrame{Type: wire.TFStart, Mode: wire.TranscriptionLive})
	j.onTick()
	if j.fatal != nil {
		t.Fatalf("job failed although the ready deadline had not passed since start: %+v", j.fatal)
	}
	// Once the deadline since start passes, the job still fails as upstream_unavailable.
	j.began = time.Now().Add(-2 * readyWait)
	j.onTick()
	if j.fatal == nil || j.fatal.Code != wire.TEUpstreamUnavailable {
		t.Fatalf("ready deadline since start not enforced: %+v", j.fatal)
	}
}

// A secret with invalid UTF-8 must be refused instead of reaching a header.
func TestValidSecretRejectsInvalidUTF8(t *testing.T) {
	if err := validSecret("bad\xffkey"); err == nil {
		t.Fatal("invalid UTF-8 secret accepted")
	}
	if err := validSecret("good-key_123"); err != nil {
		t.Fatalf("valid secret rejected: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pl := testPlugin(t, Form{}, "old-key")
	err := pl.start(ctx, wire.InitializeParams{
		Config:  mustJSON(Form{}),
		Secrets: map[string]string{SecretKey: "bad\xffkey"},
	}, t.TempDir())
	var e *ext.Error
	if !errors.As(err, &e) || e.Code != "invalid_params" {
		t.Fatalf("start error = %v, want invalid_params", err)
	}
	if pl.snapshot().cred.set() {
		t.Fatal("invalid secret left the previous credential active")
	}
}

// A plugin built without a logger discards diagnostics rather than panicking or
// writing them to stderr.
func TestNewPluginDefaultLoggerDiscardsDiagnostics(t *testing.T) {
	pl := newPlugin(Form{}, "k", "en", nil)
	if got := pl.logger.Writer(); got != io.Discard {
		t.Fatalf("newPlugin with a nil logger writes diagnostics to %T, want io.Discard", got)
	}
	pl.logf("diagnostic message should be discarded")
}

// The bundled program discards diagnostics, so a service error cannot echo
// credentials or meeting details into the hub's logs.
func TestRunDiscardsDiagnostics(t *testing.T) {
	if os.Getenv("VOLC_RUN_CHILD") == "1" {
		if err := Run(context.Background(), ""); err != nil {
			fmt.Fprintln(os.Stderr, "run:", err)
			os.Exit(2)
		}
		return
	}
	if runtime.GOOS == "windows" {
		t.Skip("unix socket helper")
	}
	sock := filepath.Join(os.TempDir(), fmt.Sprintf("volc-run-%d-%d.sock", os.Getpid(), time.Now().UnixNano()))
	t.Cleanup(func() { _ = os.Remove(sock) })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRunDiscardsDiagnostics$")
	env := make([]string, 0, len(os.Environ())+2)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "VOLC_RUN_CHILD=") || strings.HasPrefix(kv, "PERSONA_EXTENSION_SOCKET=") {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = append(env, "VOLC_RUN_CHILD=1", "PERSONA_EXTENSION_SOCKET="+sock)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	init := wire.InitializeParams{Protocol: 1, Extension: &wire.ExtensionInfo{ID: ExtensionID, Version: "1.0.0", DataDir: t.TempDir()}}
	line, err := json.Marshal(map[string]any{"id": "1", "method": wire.MethodInitialize, "params": init})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stdin.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	out := bufio.NewScanner(stdout)
	answered := false
	for out.Scan() {
		var f struct {
			ID    string `json:"id"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(out.Bytes(), &f) == nil && f.ID == "1" {
			if f.Error != nil {
				t.Fatalf("initialize failed: %s", f.Error.Message)
			}
			answered = true
			break
		}
	}
	if !answered {
		t.Fatalf("no initialize answer (stderr: %q)", stderr.String())
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("child failed: %v (stderr: %q)", err, stderr.String())
	}
	if got := stderr.String(); got != "" {
		t.Fatalf("bundled program wrote diagnostics to stderr: %q", got)
	}
}
