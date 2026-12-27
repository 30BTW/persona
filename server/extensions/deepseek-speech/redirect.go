package deepseekspeech

import "net/http"

// rejectRedirects is the CheckRedirect policy for speech upstream calls: the
// 3xx response is returned to the caller instead of being followed. Every
// speech request carries the API key as a Bearer token when one is configured,
// and Go's default redirect handling would replay that Authorization header
// onto the redirect target.
func rejectRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// newAPIClient builds the default client for speech upstream calls.
func newAPIClient() *http.Client {
	return &http.Client{CheckRedirect: rejectRedirects}
}

// guardRedirects makes a caller-supplied client safe for key-bearing calls.
// A nil client gets the guarded default. A client without its own redirect
// policy is copied (the caller's client is never mutated) and guarded. A
// client that already defines CheckRedirect is left as the caller set it.
func guardRedirects(client *http.Client) *http.Client {
	if client == nil {
		return newAPIClient()
	}
	if client.CheckRedirect == nil {
		guarded := *client
		guarded.CheckRedirect = rejectRedirects
		return &guarded
	}
	return client
}
