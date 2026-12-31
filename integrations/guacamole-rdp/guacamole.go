package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	connectionName        = "Persona Remote Desktop"
	maxGuacamoleRespBytes = 32 << 10
)

var guacamoleToken = regexp.MustCompile(`^[a-zA-Z0-9_-]{16,256}$`)

type guacamoleClient struct {
	base   *url.URL
	secret [16]byte
	http   *http.Client
}

type guacamoleSession struct {
	token      string
	connection string
}

func (c guacamoleClient) open(ctx context.Context, identity string, target rdpTarget) (guacamoleSession, error) {
	payload, err := encryptedClaim(c.secret, identity, target, time.Now().Add(30*time.Second))
	if err != nil {
		return guacamoleSession{}, err
	}
	var login struct {
		Token  string `json:"authToken"`
		Source string `json:"dataSource"`
	}
	form := url.Values{"data": {payload}}
	if err := c.request(ctx, http.MethodPost, c.base.JoinPath("api/tokens"), form, &login); err != nil {
		if guacamoleToken.MatchString(login.Token) {
			c.close(login.Token)
		}
		return guacamoleSession{}, err
	}
	if !guacamoleToken.MatchString(login.Token) {
		return guacamoleSession{}, errors.New("invalid Guacamole token")
	}
	var connections map[string]struct {
		Name     string `json:"name"`
		Protocol string `json:"protocol"`
	}
	address := c.base.JoinPath("api/session/data/json/connections")
	address.RawQuery = url.Values{"token": {login.Token}}.Encode()
	defer func() {
		if err != nil {
			c.close(login.Token)
		}
	}()
	if login.Source != "json" {
		err = errors.New("unexpected Guacamole authentication source")
		return guacamoleSession{}, err
	}
	if err = c.request(ctx, http.MethodGet, address, nil, &connections); err != nil {
		return guacamoleSession{}, err
	}
	for id, conn := range connections {
		if len(connections) == 1 && validConnectionID(id) && conn.Name == connectionName && conn.Protocol == "rdp" {
			return guacamoleSession{token: login.Token, connection: id}, nil
		}
	}
	err = errors.New("unexpected Guacamole connection")
	return guacamoleSession{}, err
}

func validConnectionID(id string) bool {
	if len(id) == 0 || len(id) > 128 || !utf8.ValidString(id) || strings.TrimSpace(id) == "" {
		return false
	}
	for _, r := range id {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func sanitizeGuacamoleError(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return fmt.Errorf("Guacamole request failed: %w", context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return fmt.Errorf("Guacamole request failed: %w", context.DeadlineExceeded)
	}
	return errors.New("Guacamole request failed")
}

func (c guacamoleClient) close(token string) {
	// The browser request may have ended. Retire this Guacamole session independently.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = c.request(ctx, http.MethodDelete, c.base.JoinPath("api/tokens", token), nil, nil)
}

func (c guacamoleClient) request(ctx context.Context, method string, address *url.URL, form url.Values, out any) error {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, address.String(), body)
	if err != nil {
		return sanitizeGuacamoleError(ctx, err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := c.http.Do(req)
	if err != nil {
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		return sanitizeGuacamoleError(ctx, err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4<<10))
		return errors.New("Guacamole rejected the request")
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4<<10))
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxGuacamoleRespBytes+1))
	if err != nil {
		return sanitizeGuacamoleError(ctx, err)
	}
	if len(data) > maxGuacamoleRespBytes {
		return errors.New("Guacamole returned an oversized response")
	}
	trimmed := trimJSONSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("Guacamole returned invalid JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(out); err != nil {
		return errors.New("Guacamole returned invalid JSON")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("Guacamole returned invalid JSON")
	}
	return nil
}

func encryptedClaim(secret [16]byte, identity string, target rdpTarget, expires time.Time) (string, error) {
	type connection struct {
		Protocol   string            `json:"protocol"`
		Parameters map[string]string `json:"parameters"`
	}
	parameters := map[string]string{
		"hostname":          target.Hostname,
		"port":              strconv.Itoa(target.Port),
		"username":          target.Username,
		"password":          target.Password,
		"security":          "nla",
		"cert-fingerprints": "sha256:" + target.CertFingerprint,
		"resize-method":     "display-update",
		"enable-drive":      "false",
		"enable-printing":   "false",
		"disable-copy":      "true",
		"disable-paste":     "true",
	}
	if target.Domain != "" {
		parameters["domain"] = target.Domain
	}
	plain, err := json.Marshal(struct {
		Username    string                `json:"username"`
		Expires     int64                 `json:"expires"`
		Connections map[string]connection `json:"connections"`
	}{
		Username: identity, Expires: expires.UnixMilli(),
		Connections: map[string]connection{connectionName: {Protocol: "rdp", Parameters: parameters}},
	})
	if err != nil {
		return "", err
	}

	// Guacamole's encrypted JSON wire format signs the JSON, prepends the MAC,
	// pads to the block size and encrypts with AES-CBC with an all-zero IV.
	// https://guacamole.apache.org/doc/gug/json-auth.html#generating-encrypted-json
	mac := hmac.New(sha256.New, secret[:])
	mac.Write(plain)
	signed := append(mac.Sum(nil), plain...)
	pad := aes.BlockSize - len(signed)%aes.BlockSize
	for range pad {
		signed = append(signed, byte(pad))
	}
	block, err := aes.NewCipher(secret[:])
	if err != nil {
		return "", err
	}
	cipher.NewCBCEncrypter(block, make([]byte, aes.BlockSize)).CryptBlocks(signed, signed)
	return base64.StdEncoding.EncodeToString(signed), nil
}
