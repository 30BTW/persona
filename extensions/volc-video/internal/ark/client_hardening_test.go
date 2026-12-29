package ark

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestNewOverridesCallerCheckRedirectToBlockKeyForwarding(t *testing.T) {
	clearProxyEnv(t)

	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"items":[],"total":0}`)
	}))
	t.Cleanup(target.Close)

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(origin.Close)

	// Caller passes an http.Client with a permissive custom CheckRedirect (e.g., logging).
	callerClient := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return nil
		},
	}

	c, err := New(origin.URL, "ark-secret-key-12345", callerClient)
	if err != nil {
		t.Fatal(err)
	}
	err = c.CheckKey(t.Context())
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target received %d request(s) despite caller CheckRedirect; want 0", targetHits.Load())
	}
	if err == nil {
		t.Fatal("expected CheckKey to fail on 302 redirect")
	}
	// Caller's original client must remain untouched.
	if callerClient.CheckRedirect == nil {
		t.Fatal("New mutated caller http.Client")
	}
}

func TestValidateBaseURLAndNewRejectEmptyHostAndControlKey(t *testing.T) {
	for _, raw := range []string{
		"https://:443",
		"https://:443/api/v3",
		"http://:8080",
	} {
		if got, err := ValidateBaseURL(raw); err == nil {
			t.Errorf("ValidateBaseURL(%q) = %q, want error for empty hostname", raw, got)
		}
	}
	if httpsURL("https://:443/video.mp4") {
		t.Error("httpsURL accepted empty hostname https://:443/video.mp4")
	}
	for _, badKey := range []string{
		"ark-key\r\nX-Injected: 1",
		"ark-key with space",
		"ark-key\x00null",
	} {
		if _, err := New("", badKey, nil); err == nil {
			t.Errorf("New accepted invalid API key %q", badKey)
		}
	}
}

func TestDoClassifiesBodyReadTimeoutAsKindTimeout(t *testing.T) {
	clearProxyEnv(t)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})

	c, err := New(srv.URL, "ark-secret-key-12345", &http.Client{Timeout: 80 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	err = c.CheckKey(t.Context())
	apiErr, ok := AsError(err)
	if !ok {
		t.Fatalf("CheckKey error = %v (%T), want *Error", err, err)
	}
	if apiErr.Kind != KindTimeout {
		t.Fatalf("body read timeout Kind = %q, want %q (err=%v)", apiErr.Kind, KindTimeout, err)
	}
}

func TestRedactScrubsNonHTTPProxiesAuthHeadersAndEncodedKeys(t *testing.T) {
	key := "ark+key/secret=42"
	cases := []struct {
		name      string
		in        string
		forbidden []string
	}{
		{
			name:      "socks5 proxy userinfo",
			in:        "dial socks5://alice:proxy-pass@proxy.example:1080 failed",
			forbidden: []string{"alice:", "proxy-pass"},
		},
		{
			name:      "socks5h proxy with at-sign password",
			in:        "dial socks5h://bob:p@ssword123@proxy.example:1080 failed",
			forbidden: []string{"bob:", "p@ssword123", "ssword123"},
		},
		{
			name:      "proxy authorization basic header",
			in:        "Proxy-Authorization: Basic YWxpY2U6c2VjcmV0 rejected",
			forbidden: []string{"YWxpY2U6c2VjcmV0"},
		},
		{
			name:      "authorization header",
			in:        "Authorization: Token tok_super_secret_999 failed",
			forbidden: []string{"tok_super_secret_999"},
		},
		{
			name:      "query-escaped API key",
			in:        "upstream rejected key=ark%2Bkey%2Fsecret%3D42",
			forbidden: []string{"ark%2Bkey%2Fsecret%3D42"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Redact(tc.in, key)
			for _, bad := range tc.forbidden {
				if strings.Contains(got, bad) {
					t.Errorf("Redact(%q) = %q, leaked %q", tc.in, got, bad)
				}
			}
		})
	}
}

func TestRedactNeverLeaksSecretsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		secret := rapid.StringMatching(`[A-Za-z0-9]{8,16}`).Draw(rt, "secret")
		key := "k-" + rapid.StringMatching(`[A-Za-z0-9+/=]{8,16}`).Draw(rt, "key")
		scheme := rapid.SampledFrom([]string{"http", "https", "socks5", "socks5h", "ws", "wss"}).Draw(rt, "scheme")
		atPass := rapid.Bool().Draw(rt, "atPass")
		pw := secret
		if atPass {
			pw = "pre@" + secret
		}
		prefix := rapid.SampledFrom([]string{"", "Ⱥ ", "err: "}).Draw(rt, "prefix")
		msg := prefix +
			scheme + "://user:" + pw + "@proxy.example:8080/path?sig=" + secret +
			" Proxy-Authorization: Basic " + secret +
			" Authorization: Bearer " + secret +
			" raw=" + key

		out := Redact(msg, key)
		if strings.Contains(out, secret) {
			rt.Fatalf("Redact leaked secret %q in %q", secret, out)
		}
		if strings.Contains(out, key) {
			rt.Fatalf("Redact leaked key %q in %q", key, out)
		}
		if err := context.Background().Err(); err != nil {
			rt.Fatal(err)
		}
	})
}
