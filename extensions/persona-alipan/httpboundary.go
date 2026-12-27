package main

import (
	"bytes"
	"fmt"
	"net/http"
)

// closeResponseOnError closes a non-nil response body when Do returned an
// error. A redirect CheckRedirect failure is the one error that carries a
// response; leaving its body open leaks a connection.
func closeResponseOnError(resp *http.Response, err error) {
	if err != nil && resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
}

// validateJSONBody rejects the empty/null/204 bodies a read endpoint must not
// report as success. A non-empty object such as {} is valid and left to the
// caller's schema decode.
func validateJSONBody(status int, raw []byte) error {
	if status == http.StatusNoContent {
		return fmt.Errorf("server returned 204 No Content for a JSON endpoint")
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return fmt.Errorf("server returned an empty response body")
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return fmt.Errorf("server returned a null response body")
	}
	return nil
}

// redactedSnippet redacts a response body before it is clipped into an error
// message, so echoed tokens or URL userinfo never reach the model or audit log.
func redactedSnippet(raw []byte, n int) string {
	return clip(redactOutput(string(raw)), n)
}
