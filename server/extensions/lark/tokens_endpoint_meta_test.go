package larkext

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/larkauth"
)

func TestTokenFailurePreservesPlatformCode(t *testing.T) {
	if got := tokenFailure(nil); got != nil {
		t.Fatalf("tokenFailure(nil) = %v, want nil", got)
	}

	var extErr *ext.Error
	if err := tokenFailure(errors.New("network reset")); !errors.As(err, &extErr) || extErr.Code != "unavailable" || len(extErr.Data) != 0 {
		t.Fatalf("non-larkauth error = %#v, want unavailable with empty data", err)
	}

	cases := []struct {
		name     string
		in       error
		wantCode string
		wantData map[string]int
	}{
		{
			name:     "monthly quota refusal preserves platform_code",
			in:       &larkauth.Error{Op: "endpoint", Code: 99991403, Msg: "HTTP 400, code 99991403"},
			wantCode: "refused",
			wantData: map[string]int{"platform_code": 99991403},
		},
		{
			name:     "endpoint auth rejection preserves platform_code",
			in:       &larkauth.Error{Op: "endpoint", Code: 1000040345, Msg: "HTTP 400, code 1000040345"},
			wantCode: "refused",
			wantData: map[string]int{"platform_code": 1000040345},
		},
		{
			name:     "rate_limited preserves both retry_after and platform_code",
			in:       &larkauth.Error{Kind: larkauth.ErrKindRateLimited, Op: "endpoint", Code: 99991400, RetryAfter: 45 * time.Second, Msg: "HTTP 429, code 99991400"},
			wantCode: "rate_limited",
			wantData: map[string]int{"retry_after": 45, "platform_code": 99991400},
		},
		{
			name:     "rate_limited with monthly quota preserves both keys",
			in:       &larkauth.Error{Kind: larkauth.ErrKindRateLimited, Op: "endpoint", Code: 99991403, RetryAfter: 12 * time.Second, Msg: "HTTP 429, code 99991403"},
			wantCode: "rate_limited",
			wantData: map[string]int{"retry_after": 12, "platform_code": 99991403},
		},
		{
			name:     "rate_limited without platform code omits platform_code",
			in:       &larkauth.Error{Kind: larkauth.ErrKindRateLimited, Op: "endpoint", Code: 0, RetryAfter: 30 * time.Second, Msg: "HTTP 429, code 0"},
			wantCode: "rate_limited",
			wantData: map[string]int{"retry_after": 30},
		},
		{
			name:     "refused without platform code omits data",
			in:       &larkauth.Error{Op: "endpoint", Code: 0, Msg: "HTTP 400, code 0"},
			wantCode: "refused",
			wantData: nil,
		},
		{
			name:     "transient with platform code preserves platform_code",
			in:       &larkauth.Error{Kind: larkauth.ErrKindTransient, Op: "endpoint", Code: 50000, Msg: "HTTP 503, code 50000"},
			wantCode: "unavailable",
			wantData: map[string]int{"platform_code": 50000},
		},
		{
			name:     "transient without platform code omits data",
			in:       &larkauth.Error{Kind: larkauth.ErrKindTransient, Op: "endpoint", Code: 0, Msg: "HTTP 503, code 0"},
			wantCode: "unavailable",
			wantData: nil,
		},
		{
			name:     "invalid_grant with platform code preserves platform_code",
			in:       &larkauth.Error{Kind: larkauth.ErrKindInvalidGrant, Op: "refresh", Code: 20064, Msg: "invalid_grant"},
			wantCode: "invalid_grant",
			wantData: map[string]int{"platform_code": 20064},
		},
		{
			name:     "wrapped larkauth error preserves platform_code",
			in:       fmt.Errorf("wrapped: %w", &larkauth.Error{Op: "endpoint", Code: 10014, Msg: "HTTP 400, code 10014"}),
			wantCode: "refused",
			wantData: map[string]int{"platform_code": 10014},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got *ext.Error
			err := tokenFailure(tc.in)
			if !errors.As(err, &got) {
				t.Fatalf("tokenFailure returned %T, want *ext.Error", err)
			}
			if got.Code != tc.wantCode {
				t.Fatalf("Code = %q, want %q", got.Code, tc.wantCode)
			}
			if tc.wantData == nil {
				if len(got.Data) != 0 {
					t.Fatalf("Data = %s, want empty", got.Data)
				}
				return
			}
			var decoded map[string]int
			if err := json.Unmarshal(got.Data, &decoded); err != nil {
				t.Fatalf("unmarshal Data %q: %v", got.Data, err)
			}
			if len(decoded) != len(tc.wantData) {
				t.Fatalf("Data = %v, want %v (raw %s)", decoded, tc.wantData, got.Data)
			}
			for k, wantV := range tc.wantData {
				if decoded[k] != wantV {
					t.Fatalf("Data[%q] = %d, want %d (raw %s)", k, decoded[k], wantV, got.Data)
				}
			}
		})
	}
}

func TestEndpointPreservesClientConfigAndErrorMetadata(t *testing.T) {
	var (
		status     = http.StatusOK
		retryAfter string
		body       string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path != "/callback/ws/endpoint" {
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	h := startTokens(t, &vault{}, newTokenSource(), "cli_a")
	call := wire.LarkEndpointParams{Contribution: tokensContribution, AppID: "cli_a", Domain: srv.URL}

	t.Run("success preserves full ClientConfig", func(t *testing.T) {
		status, retryAfter = http.StatusOK, ""
		body = `{"code":0,"data":{"URL":"wss://ws.example.com/v2","ClientConfig":{"ReconnectCount":5,"ReconnectInterval":25,"ReconnectNonce":12,"PingInterval":90}}}`
		var out wire.LarkEndpointResult
		if err := h.Call("lark_tokens.endpoint", call, &out); err != nil {
			t.Fatal(err)
		}
		want := wire.LarkEndpointClientConfig{
			ReconnectCount:    5,
			ReconnectInterval: 25,
			ReconnectNonce:    12,
			PingInterval:      90,
		}
		if out.URL != "wss://ws.example.com/v2" || out.ClientConfig == nil || *out.ClientConfig != want {
			t.Fatalf("got %+v (%+v), want %+v", out, out.ClientConfig, want)
		}
	})

	t.Run("quota refusal carries platform_code 99991403", func(t *testing.T) {
		status, retryAfter = http.StatusOK, ""
		body = `{"code":99991403,"msg":"monthly quota exceeded"}`
		var e *ext.Error
		if err := h.Call("lark_tokens.endpoint", call, nil); !errors.As(err, &e) || e.Code != "refused" {
			t.Fatalf("err = %v, want refused", err)
		}
		if string(e.Data) != `{"platform_code":99991403}` {
			t.Fatalf("Data = %s, want {\"platform_code\":99991403}", e.Data)
		}
	})

	t.Run("auth rejection carries platform_code 1000040345", func(t *testing.T) {
		status, retryAfter = http.StatusOK, ""
		body = `{"code":1000040345,"msg":"invalid credentials"}`
		var e *ext.Error
		if err := h.Call("lark_tokens.endpoint", call, nil); !errors.As(err, &e) || e.Code != "refused" {
			t.Fatalf("err = %v, want refused", err)
		}
		if string(e.Data) != `{"platform_code":1000040345}` {
			t.Fatalf("Data = %s, want {\"platform_code\":1000040345}", e.Data)
		}
	})

	t.Run("429 with code carries both retry_after and platform_code", func(t *testing.T) {
		status, retryAfter = http.StatusTooManyRequests, "45"
		body = `{"code":99991400,"msg":"too many requests"}`
		var e *ext.Error
		if err := h.Call("lark_tokens.endpoint", call, nil); !errors.As(err, &e) || e.Code != "rate_limited" {
			t.Fatalf("err = %v, want rate_limited", err)
		}
		if string(e.Data) != `{"platform_code":99991400,"retry_after":45}` {
			t.Fatalf("Data = %s, want {\"platform_code\":99991400,\"retry_after\":45}", e.Data)
		}
	})

	t.Run("429 without platform code omits platform_code", func(t *testing.T) {
		status, retryAfter = http.StatusTooManyRequests, "20"
		body = `{}`
		var e *ext.Error
		if err := h.Call("lark_tokens.endpoint", call, nil); !errors.As(err, &e) || e.Code != "rate_limited" {
			t.Fatalf("err = %v, want rate_limited", err)
		}
		if string(e.Data) != `{"retry_after":20}` {
			t.Fatalf("Data = %s, want {\"retry_after\":20}", e.Data)
		}
	})
}
