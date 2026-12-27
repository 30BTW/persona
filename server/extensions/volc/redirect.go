package volc

import "net/http"

// rejectRedirects stops the client at a 3xx response instead of following it.
// Every service request carries an X-Api-* credential header, and Go copies
// these custom headers onto a redirect target, so a redirect must not be
// followed.
func rejectRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// newAPIClient builds the default client for authenticated service calls.
func newAPIClient() *http.Client {
	return &http.Client{CheckRedirect: rejectRedirects}
}

// guardRedirects makes a caller-supplied client safe for credential-bearing
// calls. A nil client gets the guarded default; a client without its own
// redirect policy is copied rather than mutated.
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
