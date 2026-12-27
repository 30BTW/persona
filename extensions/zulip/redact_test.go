package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestTransportErrorRedactsProxyCredentials(t *testing.T) {
	c := newClient("https://example.com", testEmail, testToken)
	c.http = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, &url.Error{
			Op:  "Get",
			URL: "http://proxyuser:proxypass@proxy.example:8080/api/v1/messages",
			Err: errors.New("proxyconnect tcp"),
		}
	})}

	_, err := c.streams(context.Background())
	if err == nil {
		t.Fatal("expected transport error")
	}
	message := err.Error()
	for _, leaked := range []string{"proxyuser", "proxypass", testToken} {
		if strings.Contains(message, leaked) {
			t.Fatalf("error leaked %q: %s", leaked, message)
		}
	}
	if !strings.Contains(message, "[REDACTED]") {
		t.Fatalf("error did not redact proxy userinfo: %s", message)
	}
}

func TestNetworkErrorRedactsAuthorizationHeader(t *testing.T) {
	message := redactNetworkError("Proxy-Authorization: Basic dXNlcjpwYXNz\nAuthorization: Bearer secret-token", testToken)
	if strings.Contains(message, "dXNlcjpwYXNz") || strings.Contains(message, "secret-token") {
		t.Fatalf("authorization value leaked: %s", message)
	}
	if !strings.Contains(message, "Proxy-Authorization: [REDACTED]") || !strings.Contains(message, "Authorization: [REDACTED]") {
		t.Fatalf("missing redaction marker: %s", message)
	}
}
