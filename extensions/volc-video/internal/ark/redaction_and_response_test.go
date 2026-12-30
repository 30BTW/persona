package ark

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestSafeCodeRedactsKeyBeforeTruncation(t *testing.T) {
	key := "demo-key-alpha-99"
	cases := []struct {
		name string
		code string
	}{
		{
			name: "direct key in error code",
			code: "Err_" + key,
		},
		{
			name: "key straddling 64-byte truncation boundary",
			code: strings.Repeat("a", 55) + "_" + key,
		},
		{
			name: "key equal to code",
			code: key,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":{"code":"`+tc.code+`","message":"bad request"}}`)
			})
			c.key = key
			err := c.CheckKey(context.Background())
			apiErr, ok := AsError(err)
			if !ok {
				t.Fatalf("expected *Error, got %v", err)
			}
			// Neither the full key nor a truncated prefix of it may survive in Code or Error().
			if strings.Contains(apiErr.Code, "demo-key") || strings.Contains(apiErr.Error(), "demo-key") {
				t.Fatalf("error code leaked key fragment: code=%q err=%q", apiErr.Code, apiErr.Error())
			}
		})
	}
}

func TestRedactClosesEncodedSeparatorsNonStandardSpaceAndSigV4Bypasses(t *testing.T) {
	key := "ark+demo/key=42"
	cases := []struct {
		name      string
		in        string
		forbidden []string
	}{
		{
			name:      "percent-encoded question mark in URL path",
			in:        "failed for https://tos.example/out.mp4%3FX-Tos-Signature%3Ddemo_sig_123",
			forbidden: []string{"demo_sig_123", "X-Tos-Signature"},
		},
		{
			name:      "percent-encoded hash fragment in URL path",
			in:        "failed for https://tos.example/out.mp4%23demo_frag_456",
			forbidden: []string{"demo_frag_456"},
		},
		{
			name:      "double-encoded query separator in URL path",
			in:        "failed for https://tos.example/out.mp4%253Ftoken%253Ddemo_dbl_789",
			forbidden: []string{"demo_dbl_789"},
		},
		{
			name:      "lowercase percent-encoded API key",
			in:        "upstream rejected key=ark%2bdemo%2fkey%3d42 in request",
			forbidden: []string{"ark%2bdemo%2fkey%3d42", "ark+demo"},
		},
		{
			name:      "bearer with NBSP whitespace",
			in:        "header Bearer\u00a0demo_nbsp_tok failed",
			forbidden: []string{"demo_nbsp_tok"},
		},
		{
			name:      "bearer with vertical tab whitespace",
			in:        "header Bearer\vdemo_vtab_tok failed",
			forbidden: []string{"demo_vtab_tok"},
		},
		{
			name:      "bearer token containing colon and percent",
			in:        "Authorization: Bearer tok:demo_colon%21part rejected",
			forbidden: []string{"demo_colon", "tok:demo_colon%21part"},
		},
		{
			name:      "basic credential with colon",
			in:        "Proxy-Authorization: Basic alice:demo_basic_pw rejected",
			forbidden: []string{"demo_basic_pw"},
		},
		{
			name:      "authorization header with equals and plus separator",
			in:        "Authorization=Bearer+demo_eq_tok failed",
			forbidden: []string{"demo_eq_tok"},
		},
		{
			name:      "Volcengine SigV4 comma-separated authorization parameters",
			in:        "Authorization: HMAC-SHA256 Credential=AKDEMO123/20261230/cn-beijing/ark/request, SignedHeaders=host, Signature=demo_sigv4_hex",
			forbidden: []string{"AKDEMO123", "demo_sigv4_hex"},
		},
		{
			name:      "x-api-key header without URL",
			in:        "X-Api-Key: demo_header_key_77 rejected",
			forbidden: []string{"demo_header_key_77"},
		},
		{
			name:      "standalone tos signature parameter",
			in:        "bad param X-Tos-Signature=demo_bare_sig&X-Tos-Security-Token=demo_bare_sts",
			forbidden: []string{"demo_bare_sig", "demo_bare_sts"},
		},
		{
			name:      "socks4 proxy userinfo",
			in:        "dial socks4://alice:demo_s4_pw@192.0.2.10:1080 failed",
			forbidden: []string{"alice:", "demo_s4_pw"},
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

func lowerPercentEscapes(s string) string {
	b := []byte(s)
	for i := 0; i+2 < len(b); i++ {
		if b[i] == '%' {
			if b[i+1] >= 'A' && b[i+1] <= 'F' {
				b[i+1] += 'a' - 'A'
			}
			if b[i+2] >= 'A' && b[i+2] <= 'F' {
				b[i+2] += 'a' - 'A'
			}
			i += 2
		}
	}
	return string(b)
}

func TestRedactHardeningRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		secret := "sec" + rapid.StringMatching(`[A-Za-z0-9]{6,12}`).Draw(rt, "secret")
		key := "k+" + rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "key1") + "/" + rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "key2")
		ws := rapid.SampledFrom([]string{" ", "\t", "\v", "\u00a0", "\u3000"}).Draw(rt, "ws")
		encSep := rapid.SampledFrom([]string{"?", "#", "%3F", "%3f", "%23", "%253f"}).Draw(rt, "encSep")
		lowerEscKey := lowerPercentEscapes(url.QueryEscape(key))

		msg := "https://tos.example/v.mp4" + encSep + "X-Tos-Signature=" + secret +
			" Bearer" + ws + "p:" + secret +
			" Authorization:" + ws + "HMAC-SHA256 Credential=" + secret + "/scope, Signature=" + secret +
			" X-Api-Key:" + ws + secret +
			" raw=" + lowerEscKey

		out := Redact(msg, key)
		if strings.Contains(out, secret) {
			rt.Fatalf("Redact leaked secret %q in %q", secret, out)
		}
		if strings.Contains(out, key) || strings.Contains(out, lowerEscKey) {
			rt.Fatalf("Redact leaked key %q in %q", key, out)
		}
	})
}

func TestDoRejectsNullAndMissingTaskID(t *testing.T) {
	t.Run("CheckKey rejects bare null", func(t *testing.T) {
		c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `null`)
		})
		err := c.CheckKey(context.Background())
		apiErr, ok := AsError(err)
		if !ok || apiErr.Kind != KindMalformed {
			t.Fatalf("CheckKey(null) = %v, want KindMalformed", err)
		}
	})

	t.Run("GetTask rejects bare null", func(t *testing.T) {
		c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `null`)
		})
		_, err := c.GetTask(context.Background(), "cgt-1")
		apiErr, ok := AsError(err)
		if !ok || apiErr.Kind != KindMalformed {
			t.Fatalf("GetTask(null) = %v, want KindMalformed", err)
		}
	})

	t.Run("GetTask rejects empty object without id", func(t *testing.T) {
		c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{}`)
		})
		_, err := c.GetTask(context.Background(), "cgt-1")
		apiErr, ok := AsError(err)
		if !ok || apiErr.Kind != KindMalformed {
			t.Fatalf("GetTask({}) = %v, want KindMalformed", err)
		}
	})

	t.Run("ListTasks rejects bare null and item without id", func(t *testing.T) {
		for _, body := range []string{`null`, `{"items":[{"status":"queued"}],"total":1}`} {
			c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, body)
			})
			_, err := c.ListTasks(context.Background(), ListParams{})
			apiErr, ok := AsError(err)
			if !ok || apiErr.Kind != KindMalformed {
				t.Fatalf("ListTasks(%s) = %v, want KindMalformed", body, err)
			}
		}
	})
}

type deadlineRoundTripper struct{}

func (deadlineRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, context.DeadlineExceeded
}

func TestDoClassifiesBareDeadlineExceededAsKindTimeout(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, testKey, &http.Client{Transport: deadlineRoundTripper{}})
	if err != nil {
		t.Fatal(err)
	}
	err = c.CheckKey(context.Background())
	apiErr, ok := AsError(err)
	if !ok || apiErr.Kind != KindTimeout {
		t.Fatalf("CheckKey error = %v, want KindTimeout", err)
	}
}

func TestValidateRejectsInvalidUTF8Prompt(t *testing.T) {
	p := validParams()
	p.Prompt = "hello \xff\xfe world"
	if err := p.Validate(); err == nil {
		t.Fatal("Params.Validate accepted invalid UTF-8 prompt")
	}
}
