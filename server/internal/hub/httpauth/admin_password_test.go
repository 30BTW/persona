package httpauth

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/crypto/argon2"
	"pgregory.net/rapid"
)

func TestIsMasterTokenStrictBearerAndSingleHeader(t *testing.T) {
	const secret = "master-secret-token"

	// Valid loopback request with exact single Bearer header succeeds.
	okReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/reload", nil)
	okReq.Header.Set("Authorization", "Bearer "+secret)
	if !IsMasterToken(okReq, secret, true) {
		t.Fatal("valid loopback Bearer master token was rejected")
	}

	// Non-loopback, nil request, empty secret, missing Bearer prefix, wrong scheme,
	// or duplicate Authorization headers must all fail closed.
	cases := []struct {
		name     string
		req      *http.Request
		token    string
		loopback bool
	}{
		{
			name:     "nil_request",
			req:      nil,
			token:    secret,
			loopback: true,
		},
		{
			name:     "not_loopback",
			req:      okReq,
			token:    secret,
			loopback: false,
		},
		{
			name:     "empty_configured_token",
			req:      okReq,
			token:    "",
			loopback: true,
		},
		{
			name: "missing_bearer_prefix_raw_token",
			req: func() *http.Request {
				r := httptest.NewRequest(http.MethodPost, "/api/v1/admin/reload", nil)
				r.Header.Set("Authorization", secret)
				return r
			}(),
			token:    secret,
			loopback: true,
		},
		{
			name: "duplicate_authorization_headers",
			req: func() *http.Request {
				r := httptest.NewRequest(http.MethodPost, "/api/v1/admin/reload", nil)
				r.Header.Add("Authorization", "Bearer "+secret)
				r.Header.Add("Authorization", "Basic dXNlcjpwYXNz")
				return r
			}(),
			token:    secret,
			loopback: true,
		},
		{
			name: "lowercase_bearer_scheme_rejected",
			req: func() *http.Request {
				r := httptest.NewRequest(http.MethodPost, "/api/v1/admin/reload", nil)
				r.Header.Set("Authorization", "bearer "+secret)
				return r
			}(),
			token:    secret,
			loopback: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if IsMasterToken(tc.req, tc.token, tc.loopback) {
				t.Fatalf("IsMasterToken(%s) = true, want false", tc.name)
			}
		})
	}
}

func TestCheckAdminPasswordStrictPHCFormat(t *testing.T) {
	const password = "correct horse battery"
	salt := []byte("0123456789abcdef")
	key := argon2.IDKey([]byte(password), salt, 1, 64, 1, 32)
	enc := base64.RawStdEncoding
	saltB64 := enc.EncodeToString(salt)
	keyB64 := enc.EncodeToString(key)
	valid := fmt.Sprintf("$argon2id$v=%d$m=64,t=1,p=1$%s$%s", argon2.Version, saltB64, keyB64)
	if !CheckAdminPassword(valid, password) {
		t.Fatalf("canonical PHC hash failed check: %s", valid)
	}

	emptySaltKey := enc.EncodeToString(argon2.IDKey([]byte(password), nil, 1, 64, 1, 32))
	malformed := []struct {
		name string
		hash string
	}{
		{"leading_prefix_before_dollar", "junk" + valid},
		{"trailing_junk_on_version", fmt.Sprintf("$argon2id$v=%djunk$m=64,t=1,p=1$%s$%s", argon2.Version, saltB64, keyB64)},
		{"plus_sign_on_version", fmt.Sprintf("$argon2id$v=+%d$m=64,t=1,p=1$%s$%s", argon2.Version, saltB64, keyB64)},
		{"leading_zero_on_version", fmt.Sprintf("$argon2id$v=0%d$m=64,t=1,p=1$%s$%s", argon2.Version, saltB64, keyB64)},
		{"trailing_junk_on_params", fmt.Sprintf("$argon2id$v=%d$m=64,t=1,p=1,x=9$%s$%s", argon2.Version, saltB64, keyB64)},
		{"plus_sign_on_params", fmt.Sprintf("$argon2id$v=%d$m=+64,t=1,p=1$%s$%s", argon2.Version, saltB64, keyB64)},
		{"leading_zero_on_params", fmt.Sprintf("$argon2id$v=%d$m=064,t=1,p=1$%s$%s", argon2.Version, saltB64, keyB64)},
		{"empty_salt", fmt.Sprintf("$argon2id$v=%d$m=64,t=1,p=1$$%s", argon2.Version, emptySaltKey)},
	}
	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			if CheckAdminPassword(tc.hash, password) {
				t.Fatalf("CheckAdminPassword accepted malformed PHC %s: %q", tc.name, tc.hash)
			}
		})
	}
}

func TestRapidAdminAuthStrictInvariants(t *testing.T) {
	const password = "correct horse battery"
	salt := []byte("0123456789abcdef")
	enc := base64.RawStdEncoding
	saltB64 := enc.EncodeToString(salt)
	keyB64 := enc.EncodeToString(argon2.IDKey([]byte(password), salt, 1, 64, 1, 32))
	validHash := fmt.Sprintf("$argon2id$v=%d$m=64,t=1,p=1$%s$%s", argon2.Version, saltB64, keyB64)

	rapid.Check(t, func(rt *rapid.T) {
		// IsMasterToken requires exact single "Bearer <token>" header over loopback.
		secret := rapid.StringMatching(`[A-Za-z0-9_-]{8,32}`).Draw(rt, "secret")
		rawReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/reload", nil)
		rawReq.Header.Set("Authorization", secret)
		if IsMasterToken(rawReq, secret, true) {
			rt.Fatalf("raw non-Bearer Authorization accepted for secret %q", secret)
		}

		dupReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/reload", nil)
		dupReq.Header.Add("Authorization", "Bearer "+secret)
		extra := rapid.StringMatching(`[A-Za-z0-9 _-]{1,20}`).Draw(rt, "extraAuth")
		dupReq.Header.Add("Authorization", extra)
		if IsMasterToken(dupReq, secret, true) {
			rt.Fatalf("duplicate Authorization headers accepted")
		}

		// Any non-empty prefix before $argon2id$ or trailing suffix on v=/params must be rejected.
		junk := rapid.StringMatching(`[a-zA-Z0-9_,=-]{1,12}`).Filter(func(s string) bool {
			return !strings.Contains(s, "$")
		}).Draw(rt, "junk")
		if CheckAdminPassword(junk+validHash, password) {
			rt.Fatalf("PHC with leading prefix %q accepted", junk)
		}
		if CheckAdminPassword(fmt.Sprintf("$argon2id$v=%d%s$m=64,t=1,p=1$%s$%s", argon2.Version, junk, saltB64, keyB64), password) {
			rt.Fatalf("PHC with trailing version junk %q accepted", junk)
		}
		if CheckAdminPassword(fmt.Sprintf("$argon2id$v=%d$m=64,t=1,p=1%s$%s$%s", argon2.Version, junk, saltB64, keyB64), password) {
			rt.Fatalf("PHC with trailing params junk %q accepted", junk)
		}
	})
}
