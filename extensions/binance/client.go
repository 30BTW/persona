package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// objectOrArray decodes the object and array forms of a COIN-M response.
type objectOrArray[T any] struct {
	object *T
	array  []*T
}

func (r *objectOrArray[T]) UnmarshalJSON(data []byte) error {
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("[")) {
		if err := json.Unmarshal(data, &r.array); err != nil {
			return err
		}
		if len(r.array) == 0 {
			return errors.New("empty response array")
		}
		for _, item := range r.array {
			if item == nil {
				return errors.New("null item in response array")
			}
		}
		return nil
	}
	if err := json.Unmarshal(data, &r.object); err != nil {
		return err
	}
	if r.object == nil {
		return errors.New("null response object")
	}
	return nil
}

// apiError is Binance's error answer ({"code": -2015, "msg": "…"}) or an HTTP status without one.
type apiError struct {
	Status int
	Code   int
	Msg    string
}

func (e *apiError) Error() string {
	if e.Code != 0 {
		return fmt.Sprintf("Binance %d: %s", e.Code, e.Msg)
	}
	return fmt.Sprintf("Binance HTTP %d: %s", e.Status, e.Msg)
}

var (
	errNoKey     = errors.New("no API key is set: fill in API Key and Ed25519 private key in Settings › Extensions › 币安")
	errNotListed = errors.New("refused: this endpoint is not in the extension's list")
	errBanned    = errors.New("Binance rate limit: waiting before the next request")
)

// signer holds the key; the private key never leaves it.
type signer struct {
	apiKey string
	priv   ed25519.PrivateKey
}

// validateAPIKey checks the shape of a Binance API key before saving or signing.
func validateAPIKey(apiKey string) error {
	return validateAPIKeyShape(apiKey)
}

// parseEd25519PrivateKey reads a PKCS#8 Ed25519 private key in PEM (standard multi-line, single-line with spaces or
// literal "\n" escapes as produced by single-line secret inputs, or bare base64 PKCS#8 DER).
func parseEd25519PrivateKey(privPEM string) (ed25519.PrivateKey, error) {
	privPEM = strings.TrimSpace(privPEM)
	if privPEM == "" {
		return nil, nil
	}
	normalized := strings.ReplaceAll(privPEM, `\n`, "\n")
	var der []byte
	if block, _ := pem.Decode([]byte(normalized)); block != nil {
		der = block.Bytes
	} else {
		const (
			beginMarker = "-----BEGIN PRIVATE KEY-----"
			endMarker   = "-----END PRIVATE KEY-----"
		)
		body := normalized
		if i := strings.Index(body, beginMarker); i >= 0 {
			j := strings.Index(body[i+len(beginMarker):], endMarker)
			if j < 0 {
				return nil, errors.New("Ed25519 private key is not PEM (-----BEGIN PRIVATE KEY-----)")
			}
			body = body[i+len(beginMarker) : i+len(beginMarker)+j]
		} else if strings.Contains(body, "-----BEGIN ") {
			return nil, errors.New("Ed25519 private key is not PEM (-----BEGIN PRIVATE KEY-----)")
		}
		compact := strings.Map(func(r rune) rune {
			switch r {
			case ' ', '\t', '\r', '\n':
				return -1
			}
			return r
		}, body)
		decoded, err := base64.StdEncoding.DecodeString(compact)
		if err != nil || len(decoded) == 0 {
			return nil, errors.New("Ed25519 private key is not PEM (-----BEGIN PRIVATE KEY-----)")
		}
		der = decoded
	}
	k, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, errors.New("Ed25519 private key cannot be read (PKCS#8 expected)")
	}
	priv, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("the private key is not an Ed25519 key")
	}
	return priv, nil
}

// newSigner reads the API key and a PKCS#8 Ed25519 private key in PEM.
func newSigner(apiKey, privPEM string) (*signer, error) {
	apiKey = strings.TrimSpace(apiKey)
	privPEM = strings.TrimSpace(privPEM)
	if apiKey == "" && privPEM == "" {
		return nil, nil
	}
	if apiKey == "" || privPEM == "" {
		return nil, errors.New("both API Key and Ed25519 private key are needed")
	}
	if err := validateAPIKey(apiKey); err != nil {
		return nil, err
	}
	priv, err := parseEd25519PrivateKey(privPEM)
	if err != nil {
		return nil, err
	}
	return &signer{apiKey: apiKey, priv: priv}, nil
}

// sign is Binance's Ed25519 signature: base64 of the signature over the percent-encoded query string.
func (s *signer) sign(payload string) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(s.priv, []byte(payload)))
}

// client calls Binance REST, only the endpoints in the table.
type client struct {
	http   *http.Client
	signer *signer
	now    func() time.Time

	mu       sync.Mutex
	offset   time.Duration // server time - local time
	offsetAt time.Time
	banUntil time.Time
	weight   map[string]string // last X-MBX-USED-WEIGHT-1M by host

	// hostURL maps a host of the table to the URL requests go to (tests point it at a fake server).
	hostURL func(string) string
}

func newClient(hc *http.Client, s *signer) *client {
	return &client{http: hc, signer: s, now: time.Now, weight: map[string]string{}}
}

// public calls an endpoint that needs no key.
func (c *client) public(ctx context.Context, host, path string, q url.Values, out any) error {
	return c.do(ctx, host, "GET", path, q, out, false)
}

// signed calls a signed endpoint of the table with q (timestamp, recvWindow and signature added).
func (c *client) signed(ctx context.Context, host, method, path string, q url.Values, out any) error {
	return c.do(ctx, host, method, path, q, out, true)
}

const maxResponseBody = 8 << 20

var errEmptyAnswer = errors.New("Binance returned an empty answer")

// apiKey returns the configured key for error scrubbing; it never appears in
// the error text itself.
func (c *client) apiKey() string {
	if c != nil && c.signer != nil {
		return c.signer.apiKey
	}
	return ""
}

// scrub removes credential spans from an error while preserving its type and
// unwrap chain so callers' errors.As/errors.Is classification still works.
func (c *client) scrub(err error) error {
	if err == nil {
		return nil
	}
	key := c.apiKey()
	var ne *netError
	if errors.As(err, &ne) {
		ne.msg = redactSecrets(ne.msg, key, "")
		return err
	}
	var ae *apiError
	if errors.As(err, &ae) {
		ae.Msg = redactSecrets(ae.Msg, key, "")
		return err
	}
	msg := redactSecrets(err.Error(), key, "")
	if msg == err.Error() {
		return err
	}
	return &scrubbedError{msg: msg, err: err}
}

type scrubbedError struct {
	msg string
	err error
}

func (e *scrubbedError) Error() string { return e.msg }
func (e *scrubbedError) Unwrap() error { return e.err }

// CloseIdleConnections releases keep-alive sockets when credentials or the
// client generation are replaced.
func (c *client) CloseIdleConnections() {
	if c != nil && c.http != nil {
		c.http.CloseIdleConnections()
	}
}

func (c *client) do(ctx context.Context, host, method, path string, q url.Values, out any, sign bool) error {
	ep, ok := endpointFor(host, method, path)
	if !ok || (ep.Access == accessPublic) == sign {
		return errNotListed
	}
	if ep.Access == accessTransfer && !validUSDTTransferParams(q) {
		return errNotListed
	}
	c.mu.Lock()
	banned := c.now().Before(c.banUntil)
	c.mu.Unlock()
	if banned {
		return errBanned
	}
	params := make(url.Values, len(q)+2)
	for k, vals := range q {
		params[k] = append([]string(nil), vals...)
	}
	if sign {
		if c.signer == nil {
			return errNoKey
		}
		if err := c.syncTime(ctx); err != nil {
			return err
		}
		params.Set("timestamp", strconv.FormatInt(c.serverNow().UnixMilli(), 10))
		params.Set("recvWindow", "10000")
	}
	query := params.Encode()
	if sign {
		query += "&signature=" + url.QueryEscape(c.signer.sign(query))
	}
	u := host + path
	if c.hostURL != nil {
		u = c.hostURL(host) + path
	}
	if query != "" {
		u += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return c.scrub(networkError(err, c.apiKey()))
	}
	if sign {
		req.Header.Set("X-MBX-APIKEY", c.signer.apiKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// A non-nil response can accompany a transport error (for example a
		// rejected redirect): release its body before reporting the error.
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if errors.Is(err, context.Canceled) || ctx.Err() == context.Canceled {
			return context.Canceled
		}
		return c.scrub(networkError(err, c.apiKey()))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody+1))
	if err != nil {
		if errors.Is(err, context.Canceled) || ctx.Err() == context.Canceled {
			return context.Canceled
		}
		return c.scrub(networkError(err, c.apiKey()))
	}
	if len(body) > maxResponseBody {
		return c.scrub(&netError{msg: "cannot read Binance answer: response too large"})
	}
	c.note(host, resp)
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
		}
		_ = json.Unmarshal(body, &e)
		ae := &apiError{Status: resp.StatusCode, Code: e.Code, Msg: clip(redactSecrets(e.Msg, c.apiKey(), ""), 200)}
		if ae.Msg == "" {
			ae.Msg = clip(redactSecrets(strings.TrimSpace(string(body)), c.apiKey(), ""), 200)
		}
		if e.Code == -1021 { // timestamp outside recvWindow: resync next time
			c.mu.Lock()
			c.offsetAt = time.Time{}
			c.mu.Unlock()
		}
		return ae
	}
	if out == nil {
		return nil
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return c.scrub(errEmptyAnswer)
	}
	// Types with their own envelope decoder (for example the COIN-M
	// object-or-array shape) reject null themselves with a precise error.
	if bytes.Equal(trimmed, []byte("null")) {
		if _, custom := out.(json.Unmarshaler); !custom {
			return c.scrub(errEmptyAnswer)
		}
	}
	if err := json.Unmarshal(body, out); err != nil {
		return c.scrub(fmt.Errorf("Binance answer cannot be read: %v", err))
	}
	return nil
}

// note keeps the used weight and backs off on 429 / 418 for Retry-After (at least a minute).
func (c *client) note(host string, resp *http.Response) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if w := resp.Header.Get("X-Mbx-Used-Weight-1m"); w != "" {
		c.weight[host] = w
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusTeapot {
		const maxRetryAfterSec = int64(24 * time.Hour / time.Second)
		wait := time.Minute
		if s, err := strconv.ParseInt(strings.TrimSpace(resp.Header.Get("Retry-After")), 10, 64); err == nil && s > 0 {
			if s > maxRetryAfterSec {
				s = maxRetryAfterSec
			}
			if d := time.Duration(s) * time.Second; d > wait {
				wait = d
			}
		}
		if until := c.now().Add(wait); until.After(c.banUntil) {
			c.banUntil = until
		}
	}
}

// syncTime reads the server's clock at most every 30 minutes.
func (c *client) syncTime(ctx context.Context) error {
	c.mu.Lock()
	fresh := !c.offsetAt.IsZero() && c.now().Sub(c.offsetAt) < 30*time.Minute
	c.mu.Unlock()
	if fresh {
		return nil
	}
	before := c.now()
	var (
		traceMu sync.Mutex
		wroteAt time.Time
	)
	traceCtx := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(httptrace.WroteRequestInfo) {
			ts := c.now()
			traceMu.Lock()
			wroteAt = ts
			traceMu.Unlock()
		},
	})
	var t struct {
		ServerTime int64 `json:"serverTime"`
	}
	if err := c.public(traceCtx, hostSpot, "/api/v3/time", nil, &t); err != nil {
		return err
	}
	after := c.now()
	traceMu.Lock()
	wt := wroteAt
	traceMu.Unlock()
	if !wt.IsZero() && !wt.After(after) {
		before = wt
	}
	mid := before.Add(after.Sub(before) / 2)
	c.mu.Lock()
	c.offset = time.UnixMilli(t.ServerTime).Sub(mid)
	c.offsetAt = after
	c.mu.Unlock()
	return nil
}

func (c *client) serverNow() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now().Add(c.offset)
}

func (c *client) usedWeight() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]string{}
	for k, v := range c.weight {
		out[k] = v
	}
	return out
}

// netError is a request that may not have reached Binance (or whose answer was lost).
type netError struct{ msg string }

func (e *netError) Error() string { return e.msg }

func networkError(err error, apiKey string) error {
	msg := err.Error()
	if errors.Is(err, context.DeadlineExceeded) || strings.Contains(msg, "Timeout") || strings.Contains(msg, "timeout") {
		return &netError{msg: redactSecrets("cannot reach Binance (timeout)", apiKey, "")}
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		// Use the inner error so the request URL (which carries the signature
		// query parameter) is not copied into the message.
		msg = ue.Err.Error()
	}
	return &netError{msg: redactSecrets("cannot reach Binance: "+clip(msg, 160), apiKey, "")}
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
