package volc

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// redirectRecorder records what the source and the redirect target receive.
// Counters are atomic and the header slices are guarded by mu, because a
// settings check runs recognition and synthesis concurrently.
type redirectRecorder struct {
	mu            sync.Mutex
	sourceHits    atomic.Int32
	targetHits    atomic.Int32
	sourceHeaders http.Header
	targetHeaders []http.Header
}

func (r *redirectRecorder) source(w http.ResponseWriter, req *http.Request, code int, targetURL string) {
	r.sourceHits.Add(1)
	r.mu.Lock()
	if r.sourceHeaders == nil {
		r.sourceHeaders = req.Header.Clone()
	}
	r.mu.Unlock()
	http.Redirect(w, req, targetURL+req.URL.Path, code)
}

func (r *redirectRecorder) target(w http.ResponseWriter, req *http.Request) {
	r.targetHits.Add(1)
	r.mu.Lock()
	r.targetHeaders = append(r.targetHeaders, req.Header.Clone())
	r.mu.Unlock()
	// A successful synthesis stream ends with the done line, so a followed
	// redirect would let the call complete.
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"code":20000000}`)
}

func (r *redirectRecorder) headerAtSource(name string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sourceHeaders == nil {
		return ""
	}
	return r.sourceHeaders.Get(name)
}

func (r *redirectRecorder) targetSawSecret(secret string) (bool, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, h := range r.targetHeaders {
		for name, values := range h {
			for _, v := range values {
				if strings.Contains(v, secret) {
					return true, name
				}
			}
		}
	}
	return false, ""
}

func newRedirectPair(t *testing.T, code int) (sourceURL, targetURL string, rec *redirectRecorder) {
	t.Helper()
	rec = &redirectRecorder{}
	target := httptest.NewServer(http.HandlerFunc(rec.target))
	t.Cleanup(target.Close)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.source(w, r, code, target.URL)
	}))
	t.Cleanup(source.Close)
	return source.URL, target.URL, rec
}

// closeCountingBody counts Close calls even when the body is a nop closer.
type closeCountingBody struct {
	io.ReadCloser
	closes *atomic.Int32
}

func (b *closeCountingBody) Close() error {
	b.closes.Add(1)
	return b.ReadCloser.Close()
}

// trackingTransport wraps the real transport and counts response opens and
// closes across the client's calls.
type trackingTransport struct {
	base   http.RoundTripper
	opens  *atomic.Int32
	closes *atomic.Int32
}

func (tr *trackingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := tr.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	tr.opens.Add(1)
	resp.Body = &closeCountingBody{ReadCloser: resp.Body, closes: tr.closes}
	return resp, nil
}

func trackedClient() (*http.Client, *atomic.Int32, *atomic.Int32) {
	var opens, closes atomic.Int32
	client := &http.Client{Transport: &trackingTransport{base: http.DefaultTransport, opens: &opens, closes: &closes}}
	return client, &opens, &closes
}

func assertFailureStatus(t *testing.T, err error, status int) {
	t.Helper()
	var f *failure
	if !errors.As(err, &f) {
		t.Fatalf("error is %T (%v), want *failure with status %d", err, err, status)
	}
	if f.status != status {
		t.Fatalf("failure status = %d, want %d (err=%v)", f.status, status, err)
	}
}

// TestSynthesizeOneDoesNotFollowRedirects points synthesis at a source that
// answers 302 or 307 and a target that must never be contacted. The API key
// stays on the source request only, and the caller's client is not modified.
func TestSynthesizeOneDoesNotFollowRedirects(t *testing.T) {
	const secret = "test-synthesis-secret"
	cred := credentials{key: secret}

	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			sourceURL, _, rec := newRedirectPair(t, code)
			oldURL := ttsURL
			ttsURL = sourceURL + "/api/v3/tts/unidirectional"
			t.Cleanup(func() { ttsURL = oldURL })

			t.Run("bare client is not mutated", func(t *testing.T) {
				caller := &http.Client{}
				err := synthesizeOne(t.Context(), caller, cred, Voices[0], "hello", func([]byte) error { return nil })
				if err == nil {
					t.Fatalf("synthesis succeeded across a %d redirect; want an error", code)
				}
				assertFailureStatus(t, err, code)
				if caller.CheckRedirect != nil {
					t.Fatal("synthesizeOne mutated the caller's client by setting CheckRedirect")
				}
				if got := rec.sourceHits.Load(); got != 1 {
					t.Fatalf("source received %d requests, want 1", got)
				}
				if got := rec.targetHits.Load(); got != 0 {
					t.Fatalf("redirect target was contacted %d time(s); want 0", got)
				}
				if leaked, name := rec.targetSawSecret(secret); leaked {
					t.Fatalf("target received the API key in %s", name)
				}
				if got := rec.headerAtSource("X-Api-Key"); got != secret {
					t.Fatalf("source X-Api-Key = %q, want %q", got, secret)
				}
			})

			t.Run("response body is closed", func(t *testing.T) {
				client, opens, closes := trackedClient()
				err := synthesizeOne(t.Context(), client, cred, Voices[0], "hello", func([]byte) error { return nil })
				if err == nil {
					t.Fatalf("synthesis succeeded across a %d redirect; want an error", code)
				}
				assertFailureStatus(t, err, code)
				if got := rec.targetHits.Load(); got != 0 {
					t.Fatalf("redirect target was contacted %d time(s); want 0", got)
				}
				if got := opens.Load(); got != 1 {
					t.Fatalf("transport opened %d response(s), want 1", got)
				}
				if got := closes.Load(); got != opens.Load() {
					t.Fatalf("response body closed %d time(s) out of %d opened", got, opens.Load())
				}
			})
		})
	}
}

// TestCheckSettingsClientDoesNotFollowRedirects runs settings.check with the
// client the settings handler builds for the check. The client must keep its
// own redirect policy and the redirect target must never receive the key.
func TestCheckSettingsClientDoesNotFollowRedirects(t *testing.T) {
	const secret = "test-check-secret"
	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			sourceURL, _, rec := newRedirectPair(t, code)
			oldTTS, oldASR := ttsURL, asrBase
			ttsURL = sourceURL + "/api/v3/tts/unidirectional"
			asrBase = sourceURL + "/"
			t.Cleanup(func() { ttsURL, asrBase = oldTTS, oldASR })

			client := ext.SettingsCheckClient(wire.SettingsCheckParams{})
			if client.CheckRedirect == nil {
				t.Fatal("SettingsCheckClient returned a client without CheckRedirect")
			}
			beforePolicy := reflect.ValueOf(client.CheckRedirect).Pointer()
			client.Transport = &trackingTransport{base: http.DefaultTransport, opens: new(atomic.Int32), closes: new(atomic.Int32)}
			pl := testPlugin(t, Form{}, secret)
			pl.checkSettings(t.Context(), Form{}, secret, client)

			if client.CheckRedirect == nil || reflect.ValueOf(client.CheckRedirect).Pointer() != beforePolicy {
				t.Fatal("checkSettings mutated the caller's client CheckRedirect policy")
			}
			if got := rec.targetHits.Load(); got != 0 {
				t.Fatalf("redirect target was contacted %d time(s); want 0", got)
			}
			if leaked, name := rec.targetSawSecret(secret); leaked {
				t.Fatalf("target received the API key in %s", name)
			}
		})
	}
}

// TestSettingsHandlerDoesNotFollowRedirects covers the settings.check method
// itself, which builds the check client from the hub parameters.
func TestSettingsHandlerDoesNotFollowRedirects(t *testing.T) {
	const secret = "test-handler-secret"
	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			sourceURL, _, rec := newRedirectPair(t, code)
			oldTTS, oldASR := ttsURL, asrBase
			ttsURL = sourceURL + "/api/v3/tts/unidirectional"
			asrBase = sourceURL + "/"
			t.Cleanup(func() { ttsURL, asrBase = oldTTS, oldASR })

			pl := testPlugin(t, Form{}, secret)
			raw := []byte(`{"config":{},"secrets":{"key":"` + secret + `"}}`)
			if _, err := pl.settings(t.Context(), "check", raw); err != nil {
				t.Fatalf("settings.check returned an error: %v", err)
			}
			if got := rec.targetHits.Load(); got != 0 {
				t.Fatalf("redirect target was contacted %d time(s); want 0", got)
			}
			if leaked, name := rec.targetSawSecret(secret); leaked {
				t.Fatalf("target received the API key in %s", name)
			}
		})
	}
}

// TestASRDialDoesNotFollowRedirects dials the real WebSocket handshake through
// a source answering 302 or 307 and a target that must never be contacted.
func TestASRDialDoesNotFollowRedirects(t *testing.T) {
	const secret = "test-asr-secret"
	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			sourceURL, _, rec := newRedirectPair(t, code)
			_, err := dialASRAt(t.Context(), sourceURL+"/", credentials{key: secret}, ASRModels[0], endpointLive, nil, asrAsk{})
			if err == nil {
				t.Fatalf("ASR dial succeeded across a %d redirect; want an error", code)
			}
			assertFailureStatus(t, err, code)
			if got := rec.sourceHits.Load(); got != 1 {
				t.Fatalf("source received %d request(s), want 1", got)
			}
			if got := rec.targetHits.Load(); got != 0 {
				t.Fatalf("redirect target was contacted %d time(s); want 0", got)
			}
			if leaked, name := rec.targetSawSecret(secret); leaked {
				t.Fatalf("target received the API key in %s", name)
			}
			if got := rec.headerAtSource("X-Api-Key"); got != secret {
				t.Fatalf("source X-Api-Key = %q, want %q", got, secret)
			}
		})
	}
}

// TestDialASRAtClosesResponseBody ensures the handshake response body is
// closed after both a failed and a successful dial. The handshake seam is
// replaced so a response body can carry a close counter.
func TestDialASRAtClosesResponseBody(t *testing.T) {
	cred := credentials{key: "k"}

	t.Run("error path", func(t *testing.T) {
		var closes atomic.Int32
		body := &closeCountingBody{
			ReadCloser: io.NopCloser(strings.NewReader(`{"code":401,"message":"invalid api key"}`)),
			closes:     &closes,
		}
		old := asrDial
		asrDial = func(ctx context.Context, url string, h http.Header) (*websocket.Conn, *http.Response, error) {
			return nil, &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{}, Body: body}, errors.New("handshake refused")
		}
		t.Cleanup(func() { asrDial = old })

		_, err := dialASRAt(t.Context(), "http://example.invalid/", cred, ASRModels[0], endpointLive, nil, asrAsk{})
		if err == nil {
			t.Fatal("want a dial error")
		}
		if got := closes.Load(); got != 1 {
			t.Fatalf("response body closed %d time(s), want 1", got)
		}
	})

	t.Run("success path", func(t *testing.T) {
		var closes atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			_, _, _ = c.Read(r.Context())
			_ = c.Close(websocket.StatusNormalClosure, "")
		}))
		t.Cleanup(server.Close)

		old := asrDial
		asrDial = func(ctx context.Context, url string, h http.Header) (*websocket.Conn, *http.Response, error) {
			c, res, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), &websocket.DialOptions{HTTPHeader: h})
			if err != nil {
				return nil, res, err
			}
			// The library clears the body on a successful handshake; attach a
			// tracked one so dialASRAt's own close is observable.
			res.Body = &closeCountingBody{ReadCloser: io.NopCloser(strings.NewReader("")), closes: &closes}
			return c, res, nil
		}
		t.Cleanup(func() { asrDial = old })

		_, err := dialASRAt(t.Context(), server.URL+"/", cred, ASRModels[0], endpointLive, nil, asrAsk{})
		if err == nil {
			t.Fatal("want a session error after the server closes")
		}
		if got := closes.Load(); got != 1 {
			t.Fatalf("response body closed %d time(s), want 1", got)
		}
	})
}

// TestGuardRedirectsDoesNotMutateCallerClient pins the client boundary: a nil
// client and a client without a policy are copied and guarded, while a client
// that already defines CheckRedirect is left as the caller set it.
func TestGuardRedirectsDoesNotMutateCallerClient(t *testing.T) {
	if got := guardRedirects(nil); got == nil || got.CheckRedirect == nil {
		t.Fatal("guardRedirects(nil) returned a client without CheckRedirect")
	}

	caller := &http.Client{}
	guarded := guardRedirects(caller)
	if guarded == caller {
		t.Fatal("guardRedirects reused the caller's client; it must copy it")
	}
	if caller.CheckRedirect != nil {
		t.Fatal("guardRedirects mutated the caller's client")
	}
	if guarded.CheckRedirect == nil {
		t.Fatal("guardRedirects did not set CheckRedirect on the copy")
	}

	custom := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return nil }}
	if got := guardRedirects(custom); got != custom {
		t.Fatal("guardRedirects replaced a client that already defines CheckRedirect")
	}
}

// TestNewClientDoesNotFollowRedirects ensures the plugin's own client, used by
// startup and the status page, carries the redirect policy.
func TestNewClientDoesNotFollowRedirects(t *testing.T) {
	pl := testPlugin(t, Form{}, "k")
	if pl.client == nil || pl.client.CheckRedirect == nil {
		t.Fatal("newPlugin() client has no CheckRedirect policy")
	}
}
