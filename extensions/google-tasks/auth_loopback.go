package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
)

const maxLoopbackCallbackURLLen = 2048

// validateLoopbackCallbackURL strictly validates an optional callback_url passed to auth.step.
// Empty raw is valid (meaning standard non-loopback fallback). Non-empty raw must be an
// explicit-port loopback HTTP URL (http://127.0.0.1:<port>/..., http://localhost:<port>/...,
// or http://[::1]:<port>/...) with no userInfo, @, \, control characters, whitespace, or fragment.
func validateLoopbackCallbackURL(raw string) error {
	if raw == "" {
		return nil
	}
	if len(raw) > maxLoopbackCallbackURLLen {
		return errors.New("callback_url too long")
	}
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f || r == '\\' || unicode.IsSpace(r) || unicode.IsControl(r) || isUnsafeDisplayRune(r) {
			return errors.New("callback_url contains forbidden characters")
		}
	}
	if strings.ContainsRune(raw, '#') {
		return errors.New("callback_url must not contain a fragment")
	}
	if len(raw) < len("http://") || !strings.EqualFold(raw[:len("http://")], "http://") {
		return errors.New("callback_url must use http scheme")
	}
	rest := raw[len("http://"):]
	authEnd := strings.IndexAny(rest, "/?#")
	if authEnd <= 0 {
		return errors.New("callback_url must include an authority and path")
	}
	authority := rest[:authEnd]
	if strings.ContainsRune(authority, '@') {
		return errors.New("callback_url must not contain userInfo")
	}
	if rest[authEnd] != '/' {
		return errors.New("callback_url must include a path starting with /")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("callback_url is not a valid URL")
	}
	if !strings.EqualFold(u.Scheme, "http") || u.User != nil || u.Opaque != "" || u.Fragment != "" || u.RawFragment != "" {
		return errors.New("callback_url must be a plain loopback http URL")
	}
	if !strings.HasPrefix(u.Path, "/") {
		return errors.New("callback_url must include a path starting with /")
	}
	if !isLoopbackAuthorityWithPort(u.Host) {
		return errors.New("callback_url host must be 127.0.0.1, localhost, or [::1] with an explicit port")
	}
	return nil
}

func isLoopbackAuthorityWithPort(authority string) bool {
	lower := strings.ToLower(authority)
	host, portStr, err := net.SplitHostPort(lower)
	if err != nil {
		return false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != portStr {
		return false
	}
	switch host {
	case "127.0.0.1", "localhost":
		return !strings.HasPrefix(lower, "[")
	case "::1":
		return strings.HasPrefix(lower, "[::1]:")
	default:
		return false
	}
}

func (ts *tokenSource) pendingIsLoopback() bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.pending == nil || ts.now().Sub(ts.pending.CreatedAt) > oauthFlowTTL {
		return false
	}
	return ts.pending.Loopback
}

// startOAuthWithRedirect generates a single-use PKCE S256 + random state authorization flow.
// When redirectURI is empty, ts.cfg.RedirectURI is used (standard Personal Mode fallback).
func (ts *tokenSource) startOAuthWithRedirect(redirectURI string, loopback bool) (pendingOAuth, error) {
	if loopback {
		if err := validateLoopbackCallbackURL(redirectURI); err != nil || redirectURI == "" {
			return pendingOAuth{}, errors.New("invalid loopback callback_url")
		}
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.cfg.ClientID == "" || ts.cfg.ClientSecret == "" {
		return pendingOAuth{}, errNotConfigured
	}
	state, err := randomBase64URL(32)
	if err != nil {
		return pendingOAuth{}, err
	}
	verifier, err := randomBase64URL(32)
	if err != nil {
		return pendingOAuth{}, err
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	effectiveRedirect := strings.TrimSpace(redirectURI)
	if effectiveRedirect == "" {
		effectiveRedirect = ts.cfg.RedirectURI
	}

	q := url.Values{
		"client_id":              {ts.cfg.ClientID},
		"redirect_uri":           {effectiveRedirect},
		"response_type":          {"code"},
		"scope":                  {tasksScope},
		"access_type":            {"offline"},
		"prompt":                 {"consent"},
		"include_granted_scopes": {"true"},
		"state":                  {state},
		"code_challenge":         {challenge},
		"code_challenge_method":  {"S256"},
	}
	authURL := ts.cfg.AuthURL + "?" + q.Encode()
	flow := pendingOAuth{
		State:       state,
		Verifier:    verifier,
		RedirectURI: effectiveRedirect,
		AuthURL:     authURL,
		CreatedAt:   ts.now(),
		Loopback:    loopback,
	}
	cp := flow
	ts.pending = &cp
	return flow, nil
}

// exchangeLoopbackCode validates both code and required CSRF state for a loopback OAuth callback,
// consumes the single-use pending flow, and exchanges the code using the loopback redirect_uri + PKCE.
func (ts *tokenSource) exchangeLoopbackCode(ctx context.Context, code, gotState string) error {
	code = strings.TrimSpace(code)
	gotState = strings.TrimSpace(gotState)
	if code == "" || len(code) > 4096 || !validOAuthTokenValue(code) {
		return errors.New("回调缺少有效的授权码（code）")
	}
	if gotState == "" || !validOAuthTokenValue(gotState) {
		return errInvalidState
	}

	ts.mu.Lock()
	if ts.cfg.ClientID == "" || ts.cfg.ClientSecret == "" {
		ts.mu.Unlock()
		return errNotConfigured
	}
	pending := ts.pending
	if pending == nil || ts.now().Sub(pending.CreatedAt) > oauthFlowTTL {
		ts.pending = nil
		ts.mu.Unlock()
		return errInvalidState
	}
	if subtle.ConstantTimeCompare([]byte(gotState), []byte(pending.State)) != 1 {
		ts.mu.Unlock()
		return errInvalidState
	}
	// Consume single-use pending session immediately to prevent replay.
	ts.pending = nil
	gen := ts.gen
	clientID := ts.cfg.ClientID
	clientSecret := ts.cfg.ClientSecret
	tokenURL := ts.cfg.TokenURL
	verifier := pending.Verifier
	redirectURI := pending.RedirectURI
	ts.mu.Unlock()

	return ts.exchangeAuthorizationCode(ctx, gen, code, clientID, clientSecret, tokenURL, verifier, redirectURI)
}

func (ts *tokenSource) exchangeAuthorizationCode(ctx context.Context, gen uint64, code, clientID, clientSecret, tokenURL, verifier, redirectURI string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {clientID},
		"client_secret": {clientSecret},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return errUnavailable
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	httpClient := ext.CloneNoRedirectClient(ts.http)
	res, err := httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errUnavailable
	}
	defer res.Body.Close()
	body, err := ext.ReadBounded(res.Body, maxOAuthResponseBody)
	if errors.Is(err, ext.ErrResponseTooLarge) {
		return errUnavailable
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errUnavailable
	}
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return errRedirect
	}
	secrets := []string{clientSecret}
	addProxySecretsForURL(&secrets, req.URL)
	switch res.StatusCode {
	case http.StatusOK:
		var parsed struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			ExpiresIn    int    `json:"expires_in"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return errors.New("Google OAuth returned an invalid token response")
		}
		at := strings.TrimSpace(parsed.AccessToken)
		if !validOAuthTokenValue(at) {
			return errors.New("Google OAuth returned an invalid token response")
		}
		rt := strings.TrimSpace(parsed.RefreshToken)
		if rt == "" {
			return errors.New("Google OAuth did not return a refresh_token; revoke prior access in your Google account or retry authorization")
		}
		if !validOAuthTokenValue(rt) {
			return errors.New("Google OAuth returned an invalid token response")
		}
		ttl := clampOAuthExpiresIn(parsed.ExpiresIn)
		ts.mu.Lock()
		if ts.gen != gen || ts.cfg.ClientID != clientID || ts.cfg.ClientSecret != clientSecret {
			ts.mu.Unlock()
			return errors.New("OAuth session was superseded or disconnected; please retry authorization")
		}
		if err := ts.vault.save(rt); err != nil {
			ts.mu.Unlock()
			return errors.New("failed to save encrypted OAuth token")
		}
		if ts.refreshing != nil {
			ts.refreshing.cancel()
			ts.refreshing = nil
		}
		ts.cfg.RefreshToken = rt
		ts.accessToken = at
		ts.expiresAt = ts.now().Add(ttl)
		ts.mu.Unlock()
		return nil
	default:
		return parseGoogleOAuthError(res.StatusCode, body, secrets...)
	}
}
