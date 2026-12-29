package larkext

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
)

// platform is a made-up open platform: a refresh token works once and gives the next pair of its account.
type platform struct {
	*httptest.Server
	mu       sync.Mutex
	pairs    int
	refresh  map[string]string // live refresh token -> open id
	access   map[string]string // access token -> open id
	grants   int               // requests to the token endpoint
	whoFails bool              // user_info answers 502
	answer   string            // the token endpoints' answer instead, when set
	status   int
}

func newPlatform(t *testing.T) *platform {
	p := &platform{refresh: map[string]string{}, access: map[string]string{}}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" { // something on this computer looking at open ports
			http.NotFound(w, r)
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		say := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		if r.Method == http.MethodPost && body["client_secret"]+body["app_secret"]+body["AppSecret"] != "synthetic-app-secret" {
			t.Errorf("%s came without the app secret", r.URL.Path)
		}
		if r.Method == http.MethodPost && p.answer != "" {
			if p.status == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "30")
			}
			w.WriteHeader(p.status)
			_, _ = w.Write([]byte(p.answer))
			return
		}
		switch r.URL.Path {
		case "/open-apis/authen/v2/oauth/token":
			p.grants++
			who, ok := p.refresh[body["refresh_token"]]
			if body["grant_type"] == "authorization_code" {
				who, ok = strings.TrimPrefix(body["code"], "code-"), body["redirect_uri"] == "https://hub.example.com/cb" && body["code_verifier"] == "v"
			}
			if !ok {
				w.WriteHeader(http.StatusBadRequest)
				say(map[string]any{"code": 20064, "error": "invalid_grant"})
				return
			}
			delete(p.refresh, body["refresh_token"])
			p.pairs++
			a, f := fmt.Sprintf("access-%d", p.pairs), fmt.Sprintf("refresh-%d", p.pairs)
			p.access[a], p.refresh[f] = who, who
			say(map[string]any{"code": 0, "access_token": a, "expires_in": 7200, "refresh_token": f, "refresh_token_expires_in": 604800, "scope": "offline_access"})
		case "/open-apis/authen/v1/user_info":
			who := p.access[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
			if p.whoFails {
				w.WriteHeader(http.StatusBadGateway)
			}
			say(map[string]any{"code": 0, "data": map[string]string{"open_id": who, "tenant_key": "t1"}})
		case "/open-apis/auth/v3/tenant_access_token/internal":
			say(map[string]any{"code": 0, "tenant_access_token": "tenant-1", "expire": 7000})
		case "/callback/ws/endpoint":
			say(map[string]any{"code": 0, "data": map[string]any{"URL": "wss://ws.example.com/x", "ClientConfig": map[string]int{"PingInterval": 90, "ReconnectCount": -1}}})
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	t.Cleanup(p.Close)
	return p
}

// vault is the host's managed secrets, kept from one start of the program to the next.
type vault struct {
	mu    sync.Mutex
	value string
	puts  []string
}

func startTokens(t *testing.T, v *vault, src *tokenSource, appID string) *exttest.Host {
	t.Helper()
	h := exttest.StartWith(t, Manifest, exttest.Serve(t, program(src)), func(p *wire.InitializeParams) {
		p.Config = json.RawMessage(`{"app_id":"` + appID + `"}`)
		p.Secrets = map[string]string{appSecretName: "synthetic-app-secret"}
	})
	stamp := "2026-12-27T00:00:00Z"
	h.Answer("secrets.get", func(json.RawMessage) (any, error) {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.value == "" {
			return map[string]any{"exists": false}, nil
		}
		return map[string]any{"exists": true, "value": v.value, "updated_at": stamp}, nil
	})
	h.Answer("secrets.put", func(raw json.RawMessage) (any, error) {
		var p wire.SecretsPutParams
		if err := json.Unmarshal(raw, &p); err != nil || p.Key != userTokensKey {
			return nil, fmt.Errorf("put %q: %v", p.Key, err)
		}
		v.mu.Lock()
		defer v.mu.Unlock()
		v.value = p.Value
		v.puts = append(v.puts, p.Value)
		return map[string]any{"created": true, "updated_at": stamp}, nil
	})
	return h
}

func refreshCall(p *platform, refresh string) wire.LarkUserTokenParams {
	return wire.LarkUserTokenParams{Contribution: tokensContribution, AppID: "cli_a", Domain: p.URL,
		GrantType: wire.LarkUserGrantTypeRefreshToken, RefreshToken: refresh}
}

// The extension trades what the host sends and hands the pair back. It keeps the access token under the account it
// asked the platform about, also over a restart, and neither refreshes nor keeps a refresh token, whatever runs out.
func TestTokensOnlyTheHostRefreshes(t *testing.T) {
	p, v := newPlatform(t), &vault{}
	p.refresh["first-a"], p.refresh["first-b"] = "ou_a", "ou_b"
	clock := time.Now()
	source := func() *tokenSource {
		s := newTokenSource()
		s.now = func() time.Time { return clock }
		return s
	}
	src := source()
	h := startTokens(t, v, src, "cli_a")
	var a, b wire.LarkUserTokenResult
	for refresh, out := range map[string]*wire.LarkUserTokenResult{"first-a": &a, "first-b": &b} {
		if err := h.Call("lark_tokens.user", refreshCall(p, refresh), out); err != nil {
			t.Fatal(err)
		}
		if out.AccessToken == "" || out.RefreshToken == "" || out.ExpiresIn != 7200 || out.RefreshTokenExpiresIn != 604800 || out.Scope != "offline_access" {
			t.Fatalf("%s: %+v", refresh, out)
		}
	}
	const accountA, accountB = "feishu:t1:ou_a", "feishu:t1:ou_b"
	holds := func(s *tokenSource, account, want string) {
		t.Helper()
		got, err := s.UserToken(t.Context(), account)
		if got != want || (want == "") != errors.Is(err, errNoUserToken) {
			t.Fatalf("%s: %q, %v; want %q", account, got, err, want)
		}
	}
	holds(src, accountA, a.AccessToken)
	holds(src, accountB, b.AccessToken)
	holds(src, "feishu:t1:ou_c", "")

	again := source()
	startTokens(t, v, again, "cli_a")
	holds(again, accountA, a.AccessToken)

	clock = clock.Add(3 * time.Hour)
	holds(src, accountA, "")
	holds(again, accountB, "")
	if p.grants != 2 {
		t.Fatalf("%d requests to the token endpoint, the host asked for 2", p.grants)
	}
	if err := h.Call("lark_tokens.user", refreshCall(p, a.RefreshToken), &a); err != nil {
		t.Fatal(err)
	}
	holds(src, accountA, a.AccessToken)
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.puts) == 0 {
		t.Fatal("nothing was kept for a restart")
	}
	for _, kept := range v.puts {
		if strings.Contains(kept, "refresh") || strings.Contains(kept, "first-") || strings.Contains(kept, "synthetic-app-secret") {
			t.Fatalf("kept more than access tokens: %s", kept)
		}
	}
	if strings.Contains(fmt.Sprintf("%+v %+v", src.accounts, src.issued), "refresh-") {
		t.Fatal("a refresh token stayed in memory")
	}
}

// The host gets the new pair even while the platform cannot say whose it is. The account is read at the next use.
func TestTokensAccountReadLater(t *testing.T) {
	p, src := newPlatform(t), newTokenSource()
	p.refresh["first"], p.whoFails = "ou_a", true
	h := startTokens(t, &vault{}, src, "cli_a")
	var got wire.LarkUserTokenResult
	if err := h.Call("lark_tokens.user", refreshCall(p, "first"), &got); err != nil || got.RefreshToken == "" {
		t.Fatalf("%+v, %v", got, err)
	}
	if tok, err := src.UserToken(t.Context(), "feishu:t1:ou_a"); err == nil {
		t.Fatalf("an account from nowhere: %q", tok)
	}
	p.mu.Lock()
	p.whoFails = false
	p.mu.Unlock()
	if tok, err := src.UserToken(t.Context(), "feishu:t1:ou_a"); err != nil || tok != got.AccessToken {
		t.Fatalf("%q, %v", tok, err)
	}
}

func TestTokensOfTheApp(t *testing.T) {
	p := newPlatform(t)
	h := startTokens(t, &vault{}, newTokenSource(), "cli_a")
	var tenant wire.LarkTenantTokenResult
	if err := h.Call("lark_tokens.tenant", wire.LarkTenantTokenParams{Contribution: tokensContribution, AppID: "cli_a", Domain: p.URL + "/"}, &tenant); err != nil ||
		tenant != (wire.LarkTenantTokenResult{AccessToken: "tenant-1", ExpiresIn: 7000}) {
		t.Fatalf("tenant: %+v, %v", tenant, err)
	}
	var end wire.LarkEndpointResult
	if err := h.Call("lark_tokens.endpoint", wire.LarkEndpointParams{Contribution: tokensContribution, AppID: "cli_a", Domain: p.URL}, &end); err != nil ||
		end.URL != "wss://ws.example.com/x" || *end.ClientConfig != (wire.LarkEndpointClientConfig{PingInterval: 90, ReconnectCount: -1}) {
		t.Fatalf("endpoint: %+v, %v", end, err)
	}
	var user wire.LarkUserTokenResult
	if err := h.Call("lark_tokens.user", wire.LarkUserTokenParams{Contribution: tokensContribution, AppID: "cli_a", Domain: p.URL,
		GrantType: wire.LarkUserGrantTypeAuthorizationCode, Code: "code-ou_a", RedirectUri: "https://hub.example.com/cb", CodeVerifier: "v"}, &user); err != nil || user.AccessToken == "" {
		t.Fatalf("code: %+v, %v", user, err)
	}
}

// Every failure carries the code the host acts on, and no token.
func TestTokensFailures(t *testing.T) {
	p := newPlatform(t)
	h := startTokens(t, &vault{}, newTokenSource(), "cli_a")
	for _, c := range []struct {
		name, appID, answer string
		status              int
		code                string
	}{
		{"used refresh token", "cli_a", "", 0, "invalid_grant"},
		{"too many requests", "cli_a", `{"code":99991400}`, 429, "rate_limited"},
		{"platform down", "cli_a", `{"code":1}`, 503, "unavailable"},
		{"wrong secret", "cli_a", `{"code":20002,"error":"invalid_client"}`, 400, "refused"},
		{"another app", "cli_b", "", 0, "refused"},
	} {
		p.mu.Lock()
		p.answer, p.status = c.answer, c.status
		p.mu.Unlock()
		call := refreshCall(p, "used-token")
		call.AppID = wire.LarkAppID(c.appID)
		var e *ext.Error
		if err := h.Call("lark_tokens.user", call, nil); !errors.As(err, &e) || e.Code != c.code || strings.Contains(e.Message, "used-token") {
			t.Errorf("%s: %v, want %s", c.name, err, c.code)
		} else if c.code == "rate_limited" && string(e.Data) != `{"platform_code":99991400,"retry_after":30}` {
			t.Errorf("%s: data %s", c.name, e.Data)
		}
	}
	bare := exttest.StartWith(t, Manifest, exttest.Serve(t, Program()), nil)
	var e *ext.Error
	if err := bare.Call("lark_tokens.user", refreshCall(p, "x"), nil); !errors.As(err, &e) || e.Code != "unavailable" {
		t.Errorf("without a secret: %v", err)
	}
}

// A token the platform refuses is not handed out again, unless the host has brought another meanwhile.
func TestTokensRefusedByThePlatform(t *testing.T) {
	s := newTokenSource()
	s.loaded = true
	const account = "feishu:t1:ou_a"
	give := func(token string) {
		s.accounts[account] = accessToken{Token: token, Expires: time.Now().Add(time.Hour)}
	}
	give("one")
	var e *syncread.Error
	if err := s.Refused(account, "one"); !errors.As(err, &e) || e.Kind != syncread.ErrKindTransient {
		t.Fatalf("refused: %v, want something that passes", err)
	}
	if tok, err := s.UserToken(t.Context(), account); !errors.Is(err, errNoUserToken) {
		t.Fatalf("still handed out: %q, %v", tok, err)
	}
	give("two")
	if err := s.Refused(account, "one"); err != nil {
		t.Fatalf("the host has brought another: %v", err)
	}
	if tok, err := s.UserToken(t.Context(), account); tok != "two" || err != nil {
		t.Fatalf("%q, %v", tok, err)
	}
}
