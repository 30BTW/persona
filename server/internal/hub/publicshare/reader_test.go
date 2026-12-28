package publicshare

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

type fakeReviewerStore struct {
	Store
}

func (fakeReviewerStore) ReviewReviewerByCookieHash(context.Context, string) (*db.ReviewReviewerIdentity, error) {
	return nil, nil
}

func (fakeReviewerStore) CreateReviewReviewer(_ context.Context, id, _ string) (*db.ReviewReviewerIdentity, error) {
	return &db.ReviewReviewerIdentity{ID: id}, nil
}

func TestEnsureReviewerIdentityCookieSecureFlag(t *testing.T) {
	cases := []struct {
		name       string
		tls        bool
		xfp        []string
		forwarded  []string
		wantSecure bool
	}{
		{name: "direct_http", wantSecure: false},
		{name: "direct_tls", tls: true, wantSecure: true},
		{name: "single_xfp_https", xfp: []string{"https"}, wantSecure: true},
		{name: "chained_xfp_rightmost_https", xfp: []string{"http, https"}, wantSecure: true},
		{name: "multi_header_xfp_rightmost_https", xfp: []string{"http", "https"}, wantSecure: true},
		{name: "multi_header_xfp_spoofed_leading_https", xfp: []string{"https", "http"}, wantSecure: false},
		{name: "chained_xfp_rightmost_http", xfp: []string{"https, http"}, wantSecure: false},
		{name: "rfc7239_forwarded_https", forwarded: []string{"for=203.0.113.1;proto=https"}, wantSecure: true},
		{name: "rfc7239_forwarded_quoted_https", forwarded: []string{`for=203.0.113.1;proto="https"`}, wantSecure: true},
		{name: "rfc7239_forwarded_chained_rightmost_https", forwarded: []string{"proto=http, proto=https"}, wantSecure: true},
		{name: "rfc7239_forwarded_chained_rightmost_http", forwarded: []string{"proto=https, proto=http"}, wantSecure: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, Prefix+"tok", nil)
			if tc.tls {
				req.TLS = &tls.ConnectionState{}
			}
			for _, v := range tc.xfp {
				req.Header.Add("X-Forwarded-Proto", v)
			}
			for _, v := range tc.forwarded {
				req.Header.Add("Forwarded", v)
			}
			rec := httptest.NewRecorder()
			if _, err := ensureReviewerIdentity(rec, req, fakeReviewerStore{}); err != nil {
				t.Fatalf("ensureReviewerIdentity: %v", err)
			}
			cookies := rec.Result().Cookies()
			if len(cookies) != 1 || cookies[0].Name != CookieName {
				t.Fatalf("cookies = %+v, want single %s", cookies, CookieName)
			}
			if cookies[0].Secure != tc.wantSecure {
				t.Fatalf("cookie.Secure = %v, want %v (XFP=%v Forwarded=%v)", cookies[0].Secure, tc.wantSecure, tc.xfp, tc.forwarded)
			}
		})
	}
}

func TestRapidEnsureReviewerIdentitySecureFollowsRightmostHop(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		hops := rapid.SliceOfN(rapid.SampledFrom([]string{"http", "https", "HTTP", "HTTPS"}), 1, 4).Draw(rt, "hops")
		wantSecure := strings.EqualFold(hops[len(hops)-1], "https")

		// Check X-Forwarded-Proto across both comma-joined and multi-header representations.
		req1 := httptest.NewRequest(http.MethodGet, Prefix+"tok", nil)
		if rapid.Bool().Draw(rt, "multiHeader") {
			for _, h := range hops {
				req1.Header.Add("X-Forwarded-Proto", h)
			}
		} else {
			req1.Header.Set("X-Forwarded-Proto", strings.Join(hops, ", "))
		}
		rec1 := httptest.NewRecorder()
		if _, err := ensureReviewerIdentity(rec1, req1, fakeReviewerStore{}); err != nil {
			rt.Fatal(err)
		}
		if got := rec1.Result().Cookies()[0].Secure; got != wantSecure {
			rt.Fatalf("X-Forwarded-Proto hops=%v: Secure=%v, want %v", hops, got, wantSecure)
		}

		// Check RFC 7239 Forwarded header with the same hop sequence.
		parts := make([]string, len(hops))
		for i, h := range hops {
			parts[i] = "for=203.0.113.10;proto=" + h
		}
		req2 := httptest.NewRequest(http.MethodGet, Prefix+"tok", nil)
		req2.Header.Set("Forwarded", strings.Join(parts, ", "))
		rec2 := httptest.NewRecorder()
		if _, err := ensureReviewerIdentity(rec2, req2, fakeReviewerStore{}); err != nil {
			rt.Fatal(err)
		}
		if got := rec2.Result().Cookies()[0].Secure; got != wantSecure {
			rt.Fatalf("Forwarded hops=%v: Secure=%v, want %v", hops, got, wantSecure)
		}
	})
}
