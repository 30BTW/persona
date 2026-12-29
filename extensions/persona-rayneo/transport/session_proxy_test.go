package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestProxyRequiredPreservedThroughRoundTrip(t *testing.T) {
	c, err := New(fakeToken)
	if err != nil {
		t.Fatal(err)
	}
	c.rt = &http.Transport{
		Proxy: func(*http.Request) (*url.URL, error) {
			return nil, failure("proxy_required")
		},
	}

	_, err = c.List(context.Background(), 1, nil)
	checkFailure(t, err, "proxy_required")

	// Context cancellation still takes precedence over proxy rejection.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = c.List(ctx, 1, nil)
	checkFailure(t, err, "canceled")

	// Direct wrapped *url.Error preserves proxy_required without leaking details.
	wrapped := &url.Error{Op: "Post", URL: endpoint + "/" + fakeToken, Err: failure("proxy_required")}
	got := safeIOError(context.Background(), wrapped)
	checkFailure(t, got, "proxy_required")
}

func TestSessionDroppedOnAuthDenialForNextExplicitCall(t *testing.T) {
	cases := []struct {
		name string
		resp *http.Response
		want string
	}{
		{"http-401", response(401, fakeToken), "http_401"},
		{"http-403", response(403, fakeToken), "http_403"},
		{"http-404", response(404, privateBody), "http_404"},
		{"tool-unauthorized", success(2, `{"isError":true,"content":[{"type":"text","text":"UNAUTHORIZED `+fakeToken+`"}]}`), "tool_unauthorized"},
		{"tool-forbidden", success(2, `{"isError":true,"content":[{"type":"text","text":"FORBIDDEN `+fakeToken+`"}]}`), "tool_forbidden"},
		{"tool-scope-denied", success(2, `{"isError":true,"content":[{"type":"text","text":"SCOPE_DENIED `+fakeToken+`"}]}`), "tool_scope_denied"},
		{"tool-token-expired", success(2, `{"isError":true,"content":[{"type":"text","text":"TOKEN_EXPIRED `+fakeToken+`"}]}`), "tool_token_expired"},
		{"tool-invalid-token", success(2, `{"isError":true,"content":[{"type":"text","text":"INVALID_TOKEN `+fakeToken+`"}]}`), "tool_invalid_token"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			step := 0
			const freshSession = "SYNTHETIC_SESSION_FRESH"
			c := newFake(t, func(r *http.Request) (*http.Response, error) {
				step++
				switch step {
				case 1:
					if r.Header.Get("Mcp-Session-Id") != "" {
						t.Fatal("initial handshake sent unexpected session header")
					}
					return initialized(1, fakeSession), nil
				case 2:
					if r.Header.Get("Mcp-Session-Id") != fakeSession {
						t.Fatalf("notification missing session header: %q", r.Header.Get("Mcp-Session-Id"))
					}
					return response(202, ""), nil
				case 3:
					if r.Header.Get("Mcp-Session-Id") != fakeSession {
						t.Fatalf("first tool call missing session header: %q", r.Header.Get("Mcp-Session-Id"))
					}
					return tc.resp, nil
				case 4:
					if r.Header.Get("Mcp-Session-Id") != "" {
						t.Fatalf("reused revoked session %q after %s instead of fresh handshake", r.Header.Get("Mcp-Session-Id"), tc.want)
					}
					return initialized(3, freshSession), nil
				case 5:
					if r.Header.Get("Mcp-Session-Id") != freshSession {
						t.Fatalf("fresh notification missing new session header: %q", r.Header.Get("Mcp-Session-Id"))
					}
					return response(202, ""), nil
				case 6:
					if r.Header.Get("Mcp-Session-Id") != freshSession {
						t.Fatalf("fresh tool call missing new session header: %q", r.Header.Get("Mcp-Session-Id"))
					}
					return success(4, `{"structuredContent":{"items":[]}}`), nil
				default:
					t.Fatalf("unexpected exchange %d", step)
					return nil, nil
				}
			})

			_, err := c.List(context.Background(), 1, nil)
			checkFailure(t, err, tc.want)
			if step != 3 {
				t.Fatalf("denial %s triggered automatic retry: exchanges=%d want 3", tc.want, step)
			}

			page, err := c.List(context.Background(), 1, nil)
			if err != nil {
				t.Fatalf("explicit recovery call failed after %s: %v", tc.want, err)
			}
			if step != 6 || page.Items == nil {
				t.Fatalf("recovery did not re-handshake cleanly: exchanges=%d items=%v", step, page.Items)
			}
		})
	}
}

func TestClientSessionStateMachineProperty(t *testing.T) {
	var (
		initCount      int
		reuseCount     int
		dropHTTP401    int
		dropHTTP403    int
		dropHTTP404    int
		dropToolAuth   int
		keepTransient  int
		proxyRejectCnt int
	)

	rapid.Check(t, func(rt *rapid.T) {
		steps := rapid.IntRange(4, 14).Draw(rt, "steps")

		var (
			expectHasSession bool
			expectSID        string
			sessionSeq       int
			nextAction       string
			callPhase        int
		)

		c := newFake(t, func(r *http.Request) (*http.Response, error) {
			if nextAction == "proxy_required" {
				return nil, &url.Error{Op: "Post", URL: endpoint + "/" + fakeToken, Err: failure("proxy_required")}
			}
			rawBody, err := io.ReadAll(r.Body)
			if err != nil {
				rt.Fatalf("read request body: %v", err)
			}
			var rpcReq struct {
				ID int `json:"id"`
			}
			if err := json.Unmarshal(rawBody, &rpcReq); err != nil {
				rt.Fatalf("unmarshal request body: %v", err)
			}
			if !expectHasSession {
				callPhase++
				switch callPhase {
				case 1:
					if got := r.Header.Get("Mcp-Session-Id"); got != "" {
						rt.Fatalf("initialize unexpectedly sent session header %q", got)
					}
					sessionSeq++
					expectSID = fmt.Sprintf("SYNTH_SID_%d", sessionSeq)
					return initialized(rpcReq.ID, expectSID), nil
				case 2:
					if got := r.Header.Get("Mcp-Session-Id"); got != expectSID {
						rt.Fatalf("initialized notification sent %q, want %q", got, expectSID)
					}
					return response(202, ""), nil
				}
			} else {
				if got := r.Header.Get("Mcp-Session-Id"); got != expectSID {
					rt.Fatalf("reused call sent %q, want %q", got, expectSID)
				}
			}

			switch nextAction {
			case "ok":
				return success(rpcReq.ID, `{"structuredContent":{"items":[]}}`), nil
			case "http_401":
				return response(401, fakeToken), nil
			case "http_403":
				return response(403, fakeToken), nil
			case "http_404":
				return response(404, privateBody), nil
			case "tool_auth":
				return success(rpcReq.ID, `{"isError":true,"content":[{"type":"text","text":"TOKEN_EXPIRED `+fakeToken+`"}]}`), nil
			case "http_500":
				return response(500, privateBody), nil
			default:
				rt.Fatalf("unknown action %q", nextAction)
				return nil, nil
			}
		})

		actions := []string{"ok", "http_401", "http_403", "http_404", "tool_auth", "http_500", "proxy_required"}
		for i := 0; i < steps; i++ {
			nextAction = rapid.SampledFrom(actions).Draw(rt, fmt.Sprintf("action-%d", i))
			hadSession := expectHasSession
			callPhase = 0

			_, err := c.List(context.Background(), 1, nil)
			if nextAction == "proxy_required" {
				proxyRejectCnt++
				if Code(err) != "proxy_required" || errors.Unwrap(err) != nil {
					rt.Fatalf("step %d proxy_required got err=%v code=%q", i, err, Code(err))
				}
				if !hadSession {
					expectHasSession = false
					expectSID = ""
				}
				continue
			}

			if !hadSession {
				initCount++
				expectHasSession = true
			} else {
				reuseCount++
			}

			switch nextAction {
			case "ok":
				if err != nil {
					rt.Fatalf("step %d ok failed: %v", i, err)
				}
			case "http_401":
				dropHTTP401++
				if Code(err) != "http_401" {
					rt.Fatalf("step %d want http_401 got %q", i, Code(err))
				}
				expectHasSession = false
				expectSID = ""
			case "http_403":
				dropHTTP403++
				if Code(err) != "http_403" {
					rt.Fatalf("step %d want http_403 got %q", i, Code(err))
				}
				expectHasSession = false
				expectSID = ""
			case "http_404":
				dropHTTP404++
				if Code(err) != "http_404" {
					rt.Fatalf("step %d want http_404 got %q", i, Code(err))
				}
				expectHasSession = false
				expectSID = ""
			case "tool_auth":
				dropToolAuth++
				if Code(err) != "tool_token_expired" {
					rt.Fatalf("step %d want tool_token_expired got %q", i, Code(err))
				}
				expectHasSession = false
				expectSID = ""
			case "http_500":
				keepTransient++
				if Code(err) != "http_500" {
					rt.Fatalf("step %d want http_500 got %q", i, Code(err))
				}
			}

			if err != nil && strings.Contains(fmt.Sprintf("%v %#v", err, err), fakeToken) {
				rt.Fatalf("step %d leaked secret in error", i)
			}
		}
	})

	if initCount == 0 || reuseCount == 0 || dropHTTP401 == 0 || dropHTTP403 == 0 || dropHTTP404 == 0 || dropToolAuth == 0 || keepTransient == 0 || proxyRejectCnt == 0 {
		t.Fatalf("anti-vacuity failed: init=%d reuse=%d 401=%d 403=%d 404=%d toolAuth=%d transient=%d proxy=%d",
			initCount, reuseCount, dropHTTP401, dropHTTP403, dropHTTP404, dropToolAuth, keepTransient, proxyRejectCnt)
	}
}
