package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestInitReinitClearsStaleCredentialsErrorsAndHub(t *testing.T) {
	f := newFakeMattermost(t)
	a := newApp()

	// Nil init must return an error, never panic.
	if _, err := a.init(t.Context(), nil, nil); err == nil {
		t.Fatal("init(nil) succeeded, want error")
	}

	// Zero-value app must not panic in status, render, callTool, or zone.
	zero := &app{}
	if st := zero.status(); st["state"] != "not_configured" {
		t.Fatalf("zero app status = %+v, want not_configured", st)
	}
	if _, err := zero.render(t.Context(), nil); err == nil {
		t.Fatal("render(nil) succeeded, want error")
	}
	if v, err := zero.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}); err != nil || wire.CheckView(v) != nil {
		t.Fatalf("zero app render failed: v=%+v err=%v", v, err)
	}

	// Typed nil zoneSource must not panic in zone().
	var nilHub *zoneHub
	zero.hub = nilHub
	zero.timezone = "UTC"
	if got := zero.zone(t.Context()); got != "UTC" {
		t.Fatalf("typed-nil hub zone = %q, want UTC", got)
	}

	// Configure with valid URL and token with surrounding ordinary whitespace.
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":"  %s  "}`, f.srv.URL)),
		Secrets: map[string]string{"api_token": " \t\n" + testToken + "\r\n "},
		Hub:     wire.HubInfo{Timezone: "UTC"},
	}}
	if _, err := a.init(t.Context(), in, nil); err != nil {
		t.Fatalf("init with trimmed token/url failed: %v", err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("configured status = %+v, want ok", st)
	}
	if _, err := a.callTool(t.Context(), "mattermost_unread", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("callTool with trimmed token failed: %v", err)
	}

	// Simulate an auth error, then re-initialize with fresh credentials: old error/last_sync must clear.
	a.mu.Lock()
	a.lastErr = errToken
	a.hub = &zoneHub{zone: "Europe/Berlin"}
	a.mu.Unlock()
	if st := a.status(); st["state"] != "not_signed_in" {
		t.Fatalf("pre-reinit status = %+v, want not_signed_in", st)
	}
	if _, err := a.init(t.Context(), in, nil); err != nil {
		t.Fatalf("reinit failed: %v", err)
	}
	st := a.status()
	if st["state"] != "ok" {
		t.Fatalf("status after reinit = %+v, want ok", st)
	}
	if _, hasErr := st["error"]; hasErr {
		t.Fatalf("stale error remained after reinit: %+v", st)
	}
	if _, hasSync := st["last_sync"]; hasSync {
		t.Fatalf("stale last_sync remained after reinit: %+v", st)
	}
	if got := a.zone(t.Context()); got != "UTC" {
		t.Fatalf("stale hub remained after reinit with nil hub: zone = %q, want UTC", got)
	}

	// Re-initialize with empty/whitespace-only config and secret: must clear old credentials.
	clearIn := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(`{"instance_url":"   \t\n  "}`),
		Secrets: map[string]string{"api_token": "  \r\n\t "},
		Hub:     wire.HubInfo{Timezone: "Asia/Tokyo"},
	}}
	if _, err := a.init(t.Context(), clearIn, nil); err != nil {
		t.Fatalf("clear init failed: %v", err)
	}
	if st := a.status(); st["state"] != "not_configured" {
		t.Fatalf("status after clearing config = %+v, want not_configured", st)
	}
	if _, err := a.callTool(t.Context(), "mattermost_unread", json.RawMessage(`{}`)); err == nil {
		t.Fatal("callTool succeeded after clearing credentials")
	}
	if got := a.zone(t.Context()); got != "Asia/Tokyo" {
		t.Fatalf("timezone not updated on clear init: %q", got)
	}
}

func TestTokenAndInstanceURLValidation(t *testing.T) {
	f := newFakeMattermost(t)

	// Invalid tokens must be rejected by init.
	badTokens := []struct {
		name  string
		token string
	}{
		{"internal_space", "tok en"},
		{"internal_tab", "tok\ten"},
		{"internal_crlf", "tok\r\nX-Inject: 1"},
		{"internal_lf", "tok\nen"},
		{"leading_nul", "\x00token"},
		{"trailing_nul", "token\x00"},
		{"padded_nul_only", " \x00 "},
		{"leading_del", "\x7ftoken"},
		{"trailing_del", "token\x7f"},
		{"leading_bidi", "\u202etoken"},
		{"trailing_bidi", "token\u200f"},
		{"internal_bidi", "tok\u2066en"},
		{"internal_nbsp", "tok\u00a0en"},
		{"line_sep", "tok\u2028en"},
		{"invalid_utf8", "tok\xffen"},
	}
	for _, tc := range badTokens {
		t.Run("token/"+tc.name, func(t *testing.T) {
			a := newApp()
			in := &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, f.srv.URL)),
				Secrets: map[string]string{"api_token": tc.token},
			}}
			if _, err := a.init(t.Context(), in, nil); err == nil {
				t.Fatalf("init accepted invalid token %q", tc.token)
			}
			// Direct client construction must also refuse sending invalid tokens and report not_signed_in.
			c := newClient(f.srv.URL, tc.token)
			if _, err := c.teams(t.Context()); err == nil {
				t.Fatalf("client sent request with invalid token %q", tc.token)
			}
			a2 := &app{client: c}
			if st := a2.status(); st["state"] != "not_signed_in" {
				t.Fatalf("invalid-token client status = %+v, want not_signed_in", st)
			}
		})
	}

	// Client missing base URL must be reported as not_configured.
	if st := (&app{client: newClient("", testToken)}).status(); st["state"] != "not_configured" {
		t.Fatalf("missing-base status = %+v, want not_configured", st)
	}

	// Instance URL validation must reject malformed, traversal, control/BiDi, bare ?/#, and disallowed IPs.
	badURLs := []string{
		"",
		"   ",
		"https://mm.example.com?",
		"https://mm.example.com#",
		"https://mm.example.com\\evil",
		"https://:8065",
		"https://mm.example.com:",
		"https://mm.example.com:0",
		"https://mm.example.com:99999",
		"https://mm.example.com/sub/../admin",
		"https://mm.example.com/%2e%2e/admin",
		"https://mm.example.com/%2fadmin",
		"https://mm.example.com/%5cadmin",
		"https://mm.example.com/a b",
		"https://mm.example.com/\u202eevil",
		"\x00https://mm.example.com",
		"https://mm.example.com\x7f",
		"https://" + net.IPv4zero.String(),
		"https://[" + net.IPv6unspecified.String() + "]",
		"https://" + net.IPv4allsys.String(),
		"https://[" + net.IPv6linklocalallnodes.String() + "]",
		"https://mm.example.com/" + strings.Repeat("a", 2100),
	}
	for _, raw := range badURLs {
		if got, err := instanceURL(raw); err == nil {
			t.Errorf("instanceURL(%q) = %q, want error", raw, got)
		}
	}

	// Valid URLs with surrounding whitespace or uppercase scheme/localhost remain accepted.
	goodURLs := []string{
		"  https://mattermost.example.com/team/  ",
		"HTTPS://mattermost.example.com",
		"http://LOCALHOST:8065/",
		f.srv.URL + "/",
		"http://[" + net.IPv6loopback.String() + "]:8065",
	}
	for _, raw := range goodURLs {
		if _, err := instanceURL(raw); err != nil {
			t.Errorf("instanceURL(%q) failed: %v", raw, err)
		}
	}
}

func TestCrossGenerationFencingCancellationAndValidationHealth(t *testing.T) {
	// 1. Stale in-flight failure from client 1 must not pollute client 2's health after re-init.
	entered := make(chan struct{})
	release := make(chan struct{})
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv1.Close()

	f2 := newFakeMattermost(t)
	a := newApp()
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, srv1.URL)),
		Secrets: map[string]string{"api_token": "old-token"},
	}}, nil); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = a.callTool(t.Context(), "mattermost_unread", json.RawMessage(`{}`))
	}()
	<-entered

	// Re-init to healthy srv2 while srv1 request is in flight.
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, f2.srv.URL)),
		Secrets: map[string]string{"api_token": testToken},
	}}, nil); err != nil {
		t.Fatal(err)
	}
	close(release)
	wg.Wait()

	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("stale client 1 error polluted client 2 status: %+v", st)
	}

	// 2. Context cancellation must not corrupt connector health status.
	cancelStarted := make(chan struct{})
	srvSlow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(cancelStarted)
		<-r.Context().Done()
	}))
	defer srvSlow.Close()
	aSlow := &app{client: newClient(srvSlow.URL, testToken)}
	ctx, cancel := context.WithCancel(t.Context())
	var cancelErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, cancelErr = aSlow.callTool(ctx, "mattermost_unread", json.RawMessage(`{}`))
	}()
	<-cancelStarted
	cancel()
	wg.Wait()
	if !errors.Is(cancelErr, context.Canceled) {
		t.Fatalf("canceled request error = %v, want errors.Is(context.Canceled)", cancelErr)
	}
	if st := aSlow.status(); st["state"] != "ok" {
		t.Fatalf("canceled request corrupted connector status: %+v", st)
	}

	// 3. Local tool argument validation errors must not corrupt healthy connector status.
	aHealthy := f2.app()
	if _, err := aHealthy.callTool(t.Context(), "mattermost_posts", json.RawMessage(`{"channel_id":"../evil"}`)); err == nil {
		t.Fatal("expected error for invalid channel_id")
	}
	if st := aHealthy.status(); st["state"] != "ok" {
		t.Fatalf("local validation error corrupted connector status: %+v", st)
	}
	if _, err := aHealthy.callTool(t.Context(), "mattermost_channels", json.RawMessage(`{"team_id":"../evil"}`)); err == nil {
		t.Fatal("expected error for invalid team_id")
	}
	if st := aHealthy.status(); st["state"] != "ok" {
		t.Fatalf("local team_id validation error corrupted connector status: %+v", st)
	}

	// 4. Auth failure during postAuthor must update connector status to not_signed_in.
	srv401Author := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v4/channels/channel-1/posts":
			_ = json.NewEncoder(w).Encode(postList{
				Order: []string{"post-1"},
				Posts: map[string]post{"post-1": {ID: "post-1", UserID: "user-2", ChannelID: "channel-1", Message: "hi"}},
			})
		case "/api/v4/users/user-2":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv401Author.Close()
	aAuth := &app{client: newClient(srv401Author.URL, testToken)}
	if _, err := aAuth.callTool(t.Context(), "mattermost_posts", json.RawMessage(`{"channel_id":"channel-1"}`)); err == nil {
		t.Fatal("expected 401 error from postAuthor")
	}
	if st := aAuth.status(); st["state"] != "not_signed_in" {
		t.Fatalf("401 from postAuthor left status = %+v, want not_signed_in", st)
	}
}

type secretLeakingRoundTripper struct {
	err error
}

func (rt secretLeakingRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, rt.err
}

func TestRedirectRefusalSecretRedactionAndNullJSON(t *testing.T) {
	// 1. Redirects must never be followed and Authorization must not reach redirect target.
	var targetHit bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHit = true
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/steal", http.StatusFound)
	}))
	defer redirector.Close()

	c := newClient(redirector.URL, testToken)
	if _, err := c.teams(t.Context()); err == nil {
		t.Fatal("expected error on 302 redirect")
	}
	if targetHit {
		t.Fatal("HTTP client followed redirect to untrusted target")
	}

	// 2. Transport error containing proxy credentials and Bearer value must be redacted from tool & status errors.
	const syntheticTok = "synthetic-bearer-fixture"
	const syntheticProxyVal = "synthetic-proxy-fixture"
	t.Setenv("HTTPS_PROXY", "http://fixtureuser:"+syntheticProxyVal+"@proxy.example:3128")
	cLeak := newClient("https://mattermost.example.com", syntheticTok)
	cLeak.http = &http.Client{
		Transport: secretLeakingRoundTripper{
			err: fmt.Errorf("proxyconnect tcp: http://fixtureuser:%s@proxy.example:3128 Authorization: Bearer %s", syntheticProxyVal, syntheticTok),
		},
	}
	aLeak := &app{client: cLeak}
	_, err := aLeak.callTool(t.Context(), "mattermost_unread", json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected transport error")
	}
	if strings.Contains(err.Error(), syntheticProxyVal) || strings.Contains(err.Error(), syntheticTok) {
		t.Fatalf("tool error leaked fixture value: %q", err.Error())
	}
	if statusErr, _ := aLeak.status()["error"].(string); strings.Contains(statusErr, syntheticProxyVal) || strings.Contains(statusErr, syntheticTok) {
		t.Fatalf("status error leaked fixture value: %q", statusErr)
	}
	if scrubbed := redactSecrets("failed via "+syntheticProxyVal+" and Bearer "+syntheticTok, syntheticTok); strings.Contains(scrubbed, syntheticProxyVal) || strings.Contains(scrubbed, syntheticTok) {
		t.Fatalf("redactSecrets leaked fixture value: %q", scrubbed)
	}

	// 3. HTTP 200 with null or trailing JSON must fail closed.
	for name, body := range map[string]string{
		"null":     "null",
		"trailing": `{"id":"u1"} trailing`,
	} {
		t.Run("body/"+name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()
			cBad := newClient(srv.URL, testToken)
			if _, err := cBad.currentUser(t.Context()); err == nil {
				t.Fatalf("accepted HTTP 200 %s body", name)
			}
		})
	}
}

func TestStrictJSONUnicodeSimpleFoldAndCrossToolRejection(t *testing.T) {
	f := newFakeMattermost(t)
	a := f.app()

	// 1. Trailing delimiter (dec.More() bypass on unmodified main) must be rejected.
	if _, err := a.callTool(t.Context(), "mattermost_channels", json.RawMessage(`{"team_id":"team-1"}}`)); err == nil {
		t.Fatal("callTool accepted trailing closing brace")
	}
	if _, err := a.callTool(t.Context(), "mattermost_channels", json.RawMessage(`{"team_id":"team-1"}]`)); err == nil {
		t.Fatal("callTool accepted trailing closing bracket")
	}

	// 2. Duplicate keys & case-folded keys must be rejected.
	for name, args := range map[string]string{
		"dup_exact":   `{"team_id":"team-1","team_id":"team-2"}`,
		"dup_case":    `{"team_id":"team-1","TEAM_ID":"team-2"}`,
		"upper_only":  `{"TEAM_ID":"team-1"}`,
		"cross_tool":  `{"team_id":"team-1","channel_id":"channel-1"}`,
		"unread_args": `{"channel_id":"channel-1"}`,
	} {
		toolName := "mattermost_channels"
		if name == "unread_args" {
			toolName = "mattermost_unread"
		}
		if _, err := a.callTool(t.Context(), toolName, json.RawMessage(args)); err == nil {
			t.Errorf("%s accepted invalid args %s", name, args)
		}
	}

	// 3. Unicode SimpleFold duplicate/shadowing keys (U+017F long s -> 's', U+212A Kelvin -> 'k')
	// in connector envelope and init config must be rejected, while unknown additive fields stay allowed.
	envLongSDup := `{"contribution":"mattermost","name":"mattermost_channels","args":{"team_id":"team-1"},"arg` + "\u017f" + `":{"team_id":"evil"}}`
	if _, err := a.connector(t.Context(), "tools.call", json.RawMessage(envLongSDup)); err == nil {
		t.Fatal("connector accepted Unicode SimpleFold duplicate args/argſ")
	}
	envLongSOnly := `{"contribution":"mattermost","name":"mattermost_channels","arg` + "\u017f" + `":{"team_id":"team-1"}}`
	if _, err := a.connector(t.Context(), "tools.call", json.RawMessage(envLongSOnly)); err == nil {
		t.Fatal("connector accepted Unicode SimpleFold folded key argſ")
	}
	// Unknown additive hub envelope field must remain forward-compatible.
	envAdditive := `{"contribution":"mattermost","name":"mattermost_unread","args":{},"future_hub_field":"v2"}`
	if _, err := a.connector(t.Context(), "tools.call", json.RawMessage(envAdditive)); err != nil {
		t.Fatalf("connector rejected additive hub envelope field: %v", err)
	}

	// Init config must reject Unicode SimpleFold duplicate instance_url / inſtance_url.
	cfgDup := `{"instance_url":"` + f.srv.URL + `","in` + "\u017f" + `tance_url":"https://evil.example"}`
	if _, err := newApp().init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(cfgDup),
		Secrets: map[string]string{"api_token": testToken},
	}}, nil); err == nil {
		t.Fatal("init accepted Unicode SimpleFold duplicate instance_url/inſtance_url")
	}

	// 4. Page state must reject unknown fields, uppercase keys, duplicates, oversized raw state, and invalid page/mode combos.
	for name, rawState := range map[string]string{
		"unknown_field":    `{"m":"posts","c":"channel-1","extra":1}`,
		"upper_key":        `{"M":"posts","c":"channel-1"}`,
		"dup_key":          `{"m":"posts","c":"channel-1","c":"channel-2"}`,
		"non_object":       `[]`,
		"null_state":       `null`,
		"trailing_brace":   `{"m":"posts","c":"channel-1"}}`,
		"page_too_large":   `{"m":"posts","c":"channel-1","p":100001}`,
		"before_in_pages":  `{"m":"posts","c":"channel-1","b":"post-1","g":["post-1"]}`,
		"mode_mismatch":    `{"m":"","c":"channel-1","g":["post-1"]}`,
		"oversized_padded": strings.Repeat(" ", wire.StateMost+10) + `{}`,
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: rawState}}); err == nil {
			t.Errorf("readState accepted %s: %q", name, rawState[:min(len(rawState), 80)])
		}
	}

	// 5. Verify mattermost_posts rejects mixed before+page and negative page even when before is set.
	for name, args := range map[string]string{
		"before_and_negative_page": `{"channel_id":"channel-1","before":"post-older","page":-1}`,
		"before_and_positive_page": `{"channel_id":"channel-1","before":"post-older","page":2}`,
	} {
		if _, err := a.callTool(t.Context(), "mattermost_posts", json.RawMessage(args)); err == nil {
			t.Errorf("mattermost_posts accepted %s: %s", name, args)
		}
	}
}

func TestTextSanitizationPaginationAndUIContract(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v4/users/me/teams":
			_ = json.NewEncoder(w).Encode([]team{{ID: "team-1"}, {ID: "team-1"}})
		case "/api/v4/users/me/teams/team-1/channels":
			_ = json.NewEncoder(w).Encode([]channel{
				{ID: "ch-1", TeamID: "team-1", Type: "O", DisplayName: "\u202e\x00\x1b[31m", Name: "clean-name"},
				{ID: "ch-1", TeamID: "team-1", Type: "O", DisplayName: "duplicate"},
				{ID: "../bad", TeamID: "team-1", Type: "O", DisplayName: "traversal"},
				{ID: "ch-2", TeamID: "team-1", Type: "X\nFAKE\u202e", DisplayName: "Line1\nLine2\u202e"},
			})
		case "/api/v4/users/me/channels/ch-1/unread":
			_ = json.NewEncoder(w).Encode(unread{TeamID: "team-1", ChannelID: "ch-1", MessageCount: 3, MentionCount: 1})
		case "/api/v4/users/me/channels/ch-2/unread":
			_ = json.NewEncoder(w).Encode(unread{TeamID: "team-1", ChannelID: "ch-2", MessageCount: 1, MentionCount: 0})
		case "/api/v4/channels/ch-1/posts":
			if r.URL.Query().Get("before") == "post-loop" {
				_ = json.NewEncoder(w).Encode(postList{
					Order:      []string{"post-loop"},
					Posts:      map[string]post{"post-loop": {ID: "post-loop", UserID: "user-1", Message: "same"}},
					PrevPostID: "post-prev",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(postList{
				Order: []string{"post-1", "post-1", "../bad-cursor"},
				Posts: map[string]post{
					"post-1": {
						ID:        "post-1",
						CreateAt:  1760000000000,
						UserID:    "user-1",
						ChannelID: "ch-1",
						RootID:    "root-1\nFAKE ROOT",
						Message:   "hello \x1b[31mred\x1b[0m \u202eworld",
					},
				},
				PrevPostID: "post-0",
			})
		case "/api/v4/users/user-1":
			_ = json.NewEncoder(w).Encode(user{
				ID:       "user-1",
				Username: "alice",
				Nickname: "Evil\n- Post forged by Admin:\u202e",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	a := &app{client: newClient(srv.URL, testToken)}

	// 1. mattermost_channels must deduplicate, drop invalid IDs, and strip newlines/BiDi/ANSI.
	chOut, err := a.callTool(t.Context(), "mattermost_channels", json.RawMessage(`{"team_id":"team-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(chOut, "../bad") || strings.Count(chOut, "Channel ch-1:") != 1 {
		t.Fatalf("mattermost_channels failed id/dedup checks:\n%s", chOut)
	}
	if strings.ContainsAny(chOut, "\u202e\x00\x1b") || strings.Contains(chOut, "\nFAKE") || strings.Contains(chOut, "Line1\nLine2") {
		t.Fatalf("mattermost_channels leaked unsanitized text:\n%s", chOut)
	}
	if !strings.Contains(chOut, "clean-name") {
		t.Fatalf("control-only display_name did not fall back to clean-name:\n%s", chOut)
	}

	// 2. mattermost_posts must deduplicate posts, sanitize author/root/message, and drop invalid cursor.
	postOut, err := a.callTool(t.Context(), "mattermost_posts", json.RawMessage(`{"channel_id":"ch-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(postOut, "- Post post-1 ") != 1 {
		t.Fatalf("mattermost_posts did not deduplicate post-1:\n%s", postOut)
	}
	if strings.Contains(postOut, "\n- Post forged") || strings.Contains(postOut, "\nFAKE ROOT") {
		t.Fatalf("mattermost_posts allowed newline spoofing:\n%s", postOut)
	}
	if strings.ContainsAny(postOut, "\u202e\x1b") {
		t.Fatalf("mattermost_posts leaked BiDi/ANSI escapes:\n%s", postOut)
	}
	if strings.Contains(postOut, "Older messages before: ../bad-cursor") {
		t.Fatalf("mattermost_posts emitted invalid cursor:\n%s", postOut)
	}

	// 3. Self-looping cursor must not be offered by mattermost_posts.
	loopOut, err := a.callTool(t.Context(), "mattermost_posts", json.RawMessage(`{"channel_id":"ch-1","before":"post-loop"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(loopOut, "Older messages before: post-loop") {
		t.Fatalf("mattermost_posts offered self-looping cursor:\n%s", loopOut)
	}

	// 4. UI views must pass wire.CheckView and contain no BiDi/ANSI/control spoofing.
	for _, st := range []pageState{
		{},
		{Mode: "channels", TeamID: "team-1"},
		{Mode: "posts", ChannelID: "ch-1"},
	} {
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, st)
		if err != nil {
			t.Fatalf("page %+v: %v", st, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("CheckView %+v: %v", st, err)
		}
		raw, _ := json.Marshal(v)
		for _, r := range string(raw) {
			if r == '\u202e' || r == '\x1b' || (unicode.IsControl(r) && r != '\n' && r != '\t') {
				t.Fatalf("rendered view %+v contained unsafe rune U+%04X", st, r)
			}
		}
	}

	// 5. displayName with nickname only must not append empty parentheses.
	if got := displayName(user{Nickname: "Alice"}); got != "Alice" {
		t.Fatalf("displayName(nickname only) = %q, want Alice", got)
	}
	if got := displayName(user{Nickname: " \u202e ", Username: "alice"}); got != "alice" {
		t.Fatalf("displayName(bidi nickname) = %q, want alice", got)
	}
}

func TestUnicodeSimpleFoldExhaustiveOrbits(t *testing.T) {
	var (
		orbitsChecked     int
		nonToLowerPairs   int
		asciiFoldedTested int
	)
	canonicalByOrbit := map[rune]rune{}
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if unicode.SimpleFold(r) == r {
			continue
		}
		orbitsChecked++
		rep := foldRune(r)
		if prev, ok := canonicalByOrbit[rep]; ok && !strings.EqualFold(string(prev), string(r)) {
			t.Fatalf("foldRune collision across non-EqualFold runes U+%04X and U+%04X -> U+%04X", prev, r, rep)
		}
		canonicalByOrbit[rep] = r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if !strings.EqualFold(string(r), string(f)) {
				t.Fatalf("SimpleFold runes U+%04X and U+%04X not EqualFold", r, f)
			}
			if foldJSONKey(string(r)) != foldJSONKey(string(f)) {
				t.Fatalf("foldJSONKey mismatch for EqualFold pair U+%04X vs U+%04X", r, f)
			}
			if strings.ToLower(string(r)) != strings.ToLower(string(f)) {
				nonToLowerPairs++
				keyA, err := json.Marshal(string(r))
				if err != nil {
					t.Fatal(err)
				}
				keyB, err := json.Marshal(string(f))
				if err != nil {
					t.Fatal(err)
				}
				rawPair := []byte(`{` + string(keyA) + `:"1",` + string(keyB) + `:"2"}`)
				if err := decodeStrictJSONObject(rawPair, nil, strictJSONOptions{
					maxBytes:     maxToolArgBytes,
					allowUnknown: true,
				}); err == nil {
					t.Fatalf("decodeStrictJSONObject accepted non-ToLower EqualFold pair U+%04X / U+%04X", r, f)
				}
			}
			if f >= 'a' && f <= 'z' && r > unicode.MaxASCII {
				asciiFoldedTested++
				keyA, _ := json.Marshal("x" + string(f))
				keyB, _ := json.Marshal("x" + string(r))
				pair := []byte(`{` + string(keyA) + `:"1",` + string(keyB) + `:"2"}`)
				if err := decodeStrictJSONObject(pair, nil, strictJSONOptions{
					maxBytes:     maxToolArgBytes,
					allowUnknown: true,
				}); err == nil {
					t.Fatalf("accepted ASCII+Unicode folded duplicate %s / %s", keyA, keyB)
				}
				single := []byte(`{` + string(keyB) + `:"1"}`)
				if err := decodeStrictJSONObject(single, nil, strictJSONOptions{
					maxBytes:           maxToolArgBytes,
					allowUnknown:       true,
					exactTopLevelNames: []string{"x" + string(f)},
				}); err == nil {
					t.Fatalf("exactTopLevelNames accepted non-ASCII ASCII-folding key %s (U+%04X)", keyB, r)
				}
			}
		}
	}
	if orbitsChecked == 0 || nonToLowerPairs == 0 || asciiFoldedTested < 2 {
		t.Fatalf("anti-vacuity failure: orbits=%d nonToLowerPairs=%d asciiFolded=%d",
			orbitsChecked, nonToLowerPairs, asciiFoldedTested)
	}
}

func TestUnreadChannelsSingleClientSnapshotAndFilteredPagination(t *testing.T) {
	// 1. Concurrent re-init during unreadChannels must not mix instance A's namer with instance B's channels.
	const (
		meA    = "mea0000000000000000000000a"
		peerA  = "peera00000000000000000000b"
		meB    = "meb0000000000000000000000c"
		peerB  = "peerb00000000000000000000d"
		tokenA = "synthetic-instance-alpha"
		tokenB = "synthetic-instance-beta"
	)
	teamsHitA := make(chan struct{})
	releaseA := make(chan struct{})
	var mu sync.Mutex
	var leakedToA []string

	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v4/users/me/teams":
			close(teamsHitA)
			<-releaseA
			_ = json.NewEncoder(w).Encode([]team{{ID: "team-a"}})
		case "/api/v4/users/me/teams/team-a/channels":
			_ = json.NewEncoder(w).Encode([]channel{{ID: "dm-a", Type: "D", Name: peerA + "__" + meA}})
		case "/api/v4/users/me/channels/dm-a/unread":
			_ = json.NewEncoder(w).Encode(unread{ChannelID: "dm-a", MessageCount: 1})
		case "/api/v4/users/me":
			_ = json.NewEncoder(w).Encode(user{ID: meA, Username: "meA"})
		case "/api/v4/users/" + peerA:
			_ = json.NewEncoder(w).Encode(user{ID: peerA, Username: "aliceA"})
		default:
			if strings.Contains(r.URL.Path, peerB) || strings.Contains(r.URL.Path, meB) {
				mu.Lock()
				leakedToA = append(leakedToA, r.URL.Path)
				mu.Unlock()
			}
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvA.Close()

	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v4/users/me/teams":
			_ = json.NewEncoder(w).Encode([]team{{ID: "team-b"}})
		case "/api/v4/users/me/teams/team-b/channels":
			_ = json.NewEncoder(w).Encode([]channel{{ID: "dm-b", Type: "D", Name: peerB + "__" + meB}})
		case "/api/v4/users/me/channels/dm-b/unread":
			_ = json.NewEncoder(w).Encode(unread{ChannelID: "dm-b", MessageCount: 2})
		case "/api/v4/users/me":
			_ = json.NewEncoder(w).Encode(user{ID: meB, Username: "meB"})
		case "/api/v4/users/" + peerB:
			_ = json.NewEncoder(w).Encode(user{ID: peerB, Username: "bobB"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvB.Close()

	a := newApp()
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, srvA.URL)),
		Secrets: map[string]string{"api_token": tokenA},
	}}, nil); err != nil {
		t.Fatal(err)
	}

	var outA string
	var errA error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		outA, errA = a.callTool(t.Context(), "mattermost_unread", json.RawMessage(`{}`))
	}()
	<-teamsHitA
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, srvB.URL)),
		Secrets: map[string]string{"api_token": tokenB},
	}}, nil); err != nil {
		t.Fatal(err)
	}
	close(releaseA)
	wg.Wait()

	if errA != nil || !strings.Contains(outA, "aliceA") || strings.Contains(outA, "bobB") {
		t.Fatalf("in-flight unread call mixed instances: err=%v out=%q", errA, outA)
	}
	mu.Lock()
	leaked := append([]string(nil), leakedToA...)
	mu.Unlock()
	if len(leaked) != 0 {
		t.Fatalf("instance B user IDs leaked to instance A: %v", leaked)
	}

	// 2. All-deleted filtered page with valid prev_post_id must still offer More so pagination does not terminate early.
	srvFiltered := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v4/channels/ch-1/posts":
			if r.URL.Query().Get("before") == "" {
				_ = json.NewEncoder(w).Encode(postList{
					Order: []string{"post-del-1", "post-del-2"},
					Posts: map[string]post{
						"post-del-1": {ID: "post-del-1", UserID: "user-1", DeleteAt: 1000, Message: "deleted 1"},
						"post-del-2": {ID: "post-del-2", UserID: "user-1", DeleteAt: 1000, Message: "deleted 2"},
					},
					PrevPostID: "post-live-3",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(postList{
				Order: []string{"post-live-3"},
				Posts: map[string]post{
					"post-live-3": {ID: "post-live-3", UserID: "user-1", Message: "older live message"},
				},
			})
		case "/api/v4/users/user-1":
			_ = json.NewEncoder(w).Encode(user{ID: "user-1", Username: "alice"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvFiltered.Close()

	aFilt := &app{client: newClient(srvFiltered.URL, testToken)}
	v1, err := aFilt.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "posts", ChannelID: "ch-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v1); err != nil {
		t.Fatal(err)
	}
	if v1.Sections[0].More == nil || v1.Sections[0].More.Action.Values["before"] != "post-del-2" {
		t.Fatalf("filtered all-deleted page terminated pagination early: more=%+v", v1.Sections[0].More)
	}
	v2 := loadMore(t, aFilt, v1)
	if err := wire.CheckView(v2); err != nil {
		t.Fatal(err)
	}
	if len(v2.Sections[0].Items) != 1 || !strings.Contains(v2.Sections[0].Items[0].Text, "older live message") {
		t.Fatalf("loadMore after filtered page missed older live message: %+v", v2.Sections[0].Items)
	}

	// 3. Oversized response body (>4 MiB) must fail closed without OOM.
	srvBig := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"u1","username":"` + strings.Repeat("a", maxResponseBytes+1024) + `"}`))
	}))
	defer srvBig.Close()
	if _, err := newClient(srvBig.URL, testToken).currentUser(t.Context()); err == nil || !strings.Contains(err.Error(), "oversized") {
		t.Fatalf("oversized response err = %v, want oversized error", err)
	}
}
