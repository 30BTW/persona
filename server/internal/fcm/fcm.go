// Package fcm sends data-only push notifications via Firebase Cloud Messaging HTTP v1
// using a Google service account JSON file. It uses only the Go standard library and
// remains optional so relays without Firebase credentials run cleanly with APNs only.
//
//persona:layer library
package fcm

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apns"
	"github.com/nwverse/persona/server/internal/relayproto"
)

const (
	defaultBaseURL     = "https://fcm.googleapis.com"
	defaultTokenURL    = "https://oauth2.googleapis.com/token"
	messagingScope     = "https://www.googleapis.com/auth/firebase.messaging"
	jwtGrantType       = "urn:ietf:params:oauth:grant-type:jwt-bearer"
	tokenRefreshMargin = 2 * time.Minute
	maxResponseBytes   = 64 << 10
)

// ErrInvalidToken reports a malformed FCM registration token rejected locally before contacting FCM.
var ErrInvalidToken = errors.New("fcm: invalid registration token")

// Config configures the FCM HTTP v1 sender (the optional "fcm" object in relay.json).
// Type alias to an unexported wire shape so this library adds no exported-field record.
type Config = config

type config struct {
	ProjectID          string `json:"project_id,omitempty"`
	ServiceAccountPath string `json:"service_account_path,omitempty"`
}

// Configured reports whether a service account path was supplied.
func (c config) Configured() bool {
	return strings.TrimSpace(c.ServiceAccountPath) != ""
}

// Request is one data-only FCM v1 message.
type Request = request

type request struct {
	Token       string
	Priority    string // "high" or "normal"
	CollapseKey string
	Data        map[string]string
}

// Result is FCM's HTTP response when FCM answered.
type Result = result

type result struct {
	Status    int
	ErrorCode string
	Message   string
}

// Gone reports whether FCM says the registration token is permanently unregistered.
func (r result) Gone() bool {
	return r.Status == http.StatusNotFound || r.ErrorCode == "UNREGISTERED"
}

type serviceAccount struct {
	ProjectID   string `json:"project_id"`
	ClientEmail string `json:"client_email"`
	PrivateKey  string `json:"private_key"`
	TokenURI    string `json:"token_uri"`
}

// Client signs OAuth2 JWT assertions for a Google service account and posts FCM HTTP v1 data messages.
type Client struct {
	projectID   string
	clientEmail string
	tokenURI    string
	baseURL     string
	key         *rsa.PrivateKey
	http        *http.Client
	now         func() time.Time

	mu        sync.Mutex
	token     string
	expiresAt time.Time
}

// New loads a Google service account JSON file and constructs an FCM HTTP v1 client.
func New(cfg Config) (*Client, error) {
	path := strings.TrimSpace(cfg.ServiceAccountPath)
	if path == "" {
		return nil, errors.New("fcm: service_account_path is empty")
	}
	if strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return nil, errors.New("fcm: cannot determine home directory")
		}
		path = home + path[1:]
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("fcm service account: %w", err)
	}
	var sa serviceAccount
	if err := json.Unmarshal(raw, &sa); err != nil {
		return nil, fmt.Errorf("fcm service account json: %w", err)
	}
	projectID := strings.TrimSpace(cfg.ProjectID)
	if projectID == "" {
		projectID = strings.TrimSpace(sa.ProjectID)
	}
	key, err := parseRSAPrivateKey([]byte(sa.PrivateKey))
	if err != nil {
		return nil, fmt.Errorf("fcm private key: %w", err)
	}
	tokenURI := strings.TrimSpace(sa.TokenURI)
	if tokenURI == "" {
		tokenURI = defaultTokenURL
	}
	return NewWithKey(projectID, sa.ClientEmail, key, defaultBaseURL, tokenURI)
}

// NewWithKey builds an FCM client from an in-memory RSA private key (used by New and unit tests).
func NewWithKey(projectID, clientEmail string, key *rsa.PrivateKey, baseURL, tokenURL string) (*Client, error) {
	projectID = strings.TrimSpace(projectID)
	clientEmail = strings.TrimSpace(clientEmail)
	if projectID == "" {
		return nil, errors.New("fcm: project_id is empty")
	}
	if clientEmail == "" {
		return nil, errors.New("fcm: client_email is empty")
	}
	if key == nil {
		return nil, errors.New("fcm: private key is nil")
	}
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	if tokenURL == "" {
		tokenURL = defaultTokenURL
	}
	return &Client{
		projectID:   projectID,
		clientEmail: clientEmail,
		tokenURI:    strings.TrimRight(tokenURL, "/"),
		baseURL:     strings.TrimRight(baseURL, "/"),
		key:         key,
		http:        &http.Client{Timeout: 15 * time.Second, Transport: apns.NewTransport()},
		now:         time.Now,
	}, nil
}

// SetBase overrides the FCM API host (for local end-to-end scripts and tests).
func (c *Client) SetBase(base string) {
	if base != "" {
		c.baseURL = strings.TrimRight(base, "/")
	}
}

// SetTokenURL overrides the OAuth2 token endpoint (for tests).
func (c *Client) SetTokenURL(u string) {
	if u != "" {
		c.tokenURI = strings.TrimRight(u, "/")
	}
}

// Send posts one data-only notification to FCM HTTP v1. A 401 invalidates the cached OAuth2 access token and retries once.
func (c *Client) Send(ctx context.Context, r Request) (Result, error) {
	if !relayproto.ValidFCMToken(r.Token) {
		return Result{}, ErrInvalidToken
	}
	tok, err := c.accessToken(ctx, "")
	if err != nil {
		return Result{}, fmt.Errorf("fcm oauth: %w", err)
	}
	res, err := c.post(ctx, r, tok)
	if err != nil || res.Status != http.StatusUnauthorized {
		return res, err
	}
	tok, err = c.accessToken(ctx, tok)
	if err != nil {
		return Result{}, fmt.Errorf("fcm oauth refresh: %w", err)
	}
	return c.post(ctx, r, tok)
}

func (c *Client) post(ctx context.Context, r Request, bearer string) (Result, error) {
	priority := "normal"
	if strings.EqualFold(r.Priority, "high") || r.Priority == "10" {
		priority = "high"
	}
	androidCfg := map[string]any{"priority": priority}
	if r.CollapseKey != "" {
		androidCfg["collapse_key"] = r.CollapseKey
	}
	envelope := map[string]any{
		"message": map[string]any{
			"token":   r.Token,
			"data":    r.Data,
			"android": androidCfg,
		},
	}
	body, err := json.Marshal(envelope)
	if err != nil {
		return Result{}, err
	}
	endpoint := fmt.Sprintf("%s/v1/projects/%s/messages:send", c.baseURL, url.PathEscape(c.projectID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		c.http.CloseIdleConnections()
		return Result{}, err
	}
	limited := io.LimitReader(resp.Body, maxResponseBytes)
	defer func() {
		_, _ = io.Copy(io.Discard, limited)
		_ = resp.Body.Close()
	}()
	res := Result{Status: resp.StatusCode}
	if resp.StatusCode == http.StatusOK {
		return res, nil
	}
	var errBody struct {
		Error struct {
			Message string `json:"message"`
			Status  string `json:"status"`
			Details []struct {
				Type      string `json:"@type"`
				ErrorCode string `json:"errorCode"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.NewDecoder(limited).Decode(&errBody) == nil {
		res.Message = errBody.Error.Message
		for _, d := range errBody.Error.Details {
			if d.ErrorCode != "" {
				res.ErrorCode = d.ErrorCode
				break
			}
		}
		if res.ErrorCode == "" {
			res.ErrorCode = errBody.Error.Status
		}
	}
	return res, nil
}

func (c *Client) accessToken(ctx context.Context, stale string) (string, error) {
	c.mu.Lock()
	if stale != "" && c.token == stale {
		c.token = ""
		c.expiresAt = time.Time{}
	}
	now := c.now()
	if c.token != "" && now.Add(tokenRefreshMargin).Before(c.expiresAt) {
		tok := c.token
		c.mu.Unlock()
		return tok, nil
	}
	c.mu.Unlock()

	assertion, err := c.signAssertion(now)
	if err != nil {
		return "", err
	}
	form := url.Values{
		"grant_type": {jwtGrantType},
		"assertion":  {assertion},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	limited := io.LimitReader(resp.Body, maxResponseBytes)
	defer func() {
		_, _ = io.Copy(io.Discard, limited)
		_ = resp.Body.Close()
	}()
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if err := json.NewDecoder(limited).Decode(&out); err != nil {
		return "", fmt.Errorf("token response status %d: %w", resp.StatusCode, err)
	}
	if resp.StatusCode != http.StatusOK || out.AccessToken == "" {
		return "", fmt.Errorf("token exchange %d: %s %s", resp.StatusCode, out.Error, out.Description)
	}
	ttl := time.Duration(out.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = time.Hour
	}
	c.mu.Lock()
	c.token = out.AccessToken
	c.expiresAt = now.Add(ttl)
	c.mu.Unlock()
	return out.AccessToken, nil
}

func (c *Client) signAssertion(now time.Time) (string, error) {
	enc := base64.RawURLEncoding
	header, err := json.Marshal(struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}{Alg: "RS256", Typ: "JWT"})
	if err != nil {
		return "", err
	}
	iat := now.Unix()
	claims, err := json.Marshal(struct {
		Iss   string `json:"iss"`
		Scope string `json:"scope"`
		Aud   string `json:"aud"`
		Iat   int64  `json:"iat"`
		Exp   int64  `json:"exp"`
	}{
		Iss:   c.clientEmail,
		Scope: messagingScope,
		Aud:   c.tokenURI,
		Iat:   iat,
		Exp:   iat + 3600,
	})
	if err != nil {
		return "", err
	}
	signingInput := enc.EncodeToString(header) + "." + enc.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return signingInput + "." + enc.EncodeToString(sig), nil
}

func parseRSAPrivateKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("no PEM block found")
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rk, ok := key.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("key is not an RSA private key")
		}
		return rk, nil
	}
	return x509.ParsePKCS1PrivateKey(block.Bytes)
}
