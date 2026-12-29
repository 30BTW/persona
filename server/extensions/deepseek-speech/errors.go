package deepseekspeech

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	failForbidden  = "forbidden"
	failNotFound   = "not_found"
	failBusy       = "busy"
	failNetwork    = "network"
	failInvalidURL = "invalid_url"
	failFailed     = "failed"
)

type failure struct {
	kind    string
	service string // "asr" or "tts"
	status  int
	msg     string
	err     error
}

func (f *failure) Error() string {
	return f.renderWithTokens()
}

func (f *failure) renderWithTokens(tokens ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s", f.service, f.kind)
	if f.status != 0 {
		fmt.Fprintf(&b, ", status %d", f.status)
	}
	if f.msg != "" {
		fmt.Fprintf(&b, ": %s", cutRedactedMessage(f.msg, 200, tokens...))
	}
	if f.err != nil {
		fmt.Fprintf(&b, ": %s", renderErrorWithTokens(f.err, tokens...))
	}
	return redactSecretsWithTokens(b.String(), tokens...)
}

func (f *failure) Unwrap() error { return f.err }

// closeResponseBody closes a non-nil response body returned alongside a
// request error. Go normally closes it itself, but a custom RoundTripper can
// return both a response and an error; closing here prevents a body leak.
func closeResponseBody(resp *http.Response) {
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
}

func kindOf(err error) string {
	var f *failure
	if errors.As(err, &f) {
		return f.kind
	}
	return failFailed
}

func statusOf(err error) int {
	var f *failure
	if errors.As(err, &f) {
		return f.status
	}
	return 0
}

func transcriptionCode(err error) string {
	switch kindOf(err) {
	case failForbidden:
		return wire.TEUpstreamForbidden
	case failBusy:
		return wire.TEUpstreamBusy
	case failNetwork:
		return wire.TEUpstreamUnavailable
	}
	return wire.TEUpstreamFailed
}

func speakStatus(err error) (int, string) {
	switch kindOf(err) {
	case failForbidden:
		return http.StatusBadGateway, "upstream_forbidden"
	case failBusy, failNetwork:
		return http.StatusServiceUnavailable, "upstream_unavailable"
	}
	return http.StatusBadGateway, "upstream_failed"
}

func classifyHTTP(status int, msg string) string {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return failForbidden
	case http.StatusNotFound:
		return failNotFound
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return failBusy
	}
	m := strings.ToLower(msg)
	switch {
	case strings.Contains(m, "invalid api key"), strings.Contains(m, "incorrect api key"),
		strings.Contains(m, "unauthorized"), strings.Contains(m, "authentication"):
		return failForbidden
	case strings.Contains(m, "rate limit"), strings.Contains(m, "quota"), strings.Contains(m, "overloaded"):
		return failBusy
	}
	return failFailed
}

func proxyEnvPasswords() []string {
	var out []string
	for _, envKey := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		raw := strings.TrimSpace(os.Getenv(envKey))
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err == nil && u != nil && u.User != nil {
			if pass, ok := u.User.Password(); ok && pass != "" {
				out = append(out, pass)
			}
		}
	}
	return out
}

func cutRedactedMessage(msg string, limit int, tokens ...string) string {
	if proxyPasses := proxyEnvPasswords(); len(proxyPasses) > 0 {
		all := make([]string, 0, len(tokens)+len(proxyPasses))
		all = append(all, tokens...)
		all = append(all, proxyPasses...)
		return cut(redactSecretsWithTokens(msg, all...), limit)
	}
	return cut(redactSecretsWithTokens(msg, tokens...), limit)
}

func extractErrorMessage(raw []byte, trimmed string) string {
	var payload struct {
		Error  json.RawMessage `json:"error"`
		Detail any             `json:"detail"`
		Msg    string          `json:"message"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return trimmed
	}
	if len(payload.Error) > 0 {
		var nested struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(payload.Error, &nested) == nil && strings.TrimSpace(nested.Message) != "" {
			return strings.TrimSpace(nested.Message)
		}
		var plain string
		if json.Unmarshal(payload.Error, &plain) == nil && strings.TrimSpace(plain) != "" {
			return strings.TrimSpace(plain)
		}
	}
	if payload.Msg != "" {
		return strings.TrimSpace(payload.Msg)
	}
	if payload.Detail != nil {
		return strings.TrimSpace(fmt.Sprint(payload.Detail))
	}
	return trimmed
}

func readRawErrorMessage(body io.Reader) string {
	if body == nil {
		return ""
	}
	raw, _ := io.ReadAll(io.LimitReader(body, 4096))
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return ""
	}
	return extractErrorMessage(raw, trimmed)
}

// classifyAndCutErrorMessage classifies an extracted upstream error message
// before secret redaction can mask auth keywords (for example, "Basic
// authentication failed" or "Bearer unauthorized"), then scrubs and truncates
// the text to 200 runes for storage and display.
func classifyAndCutErrorMessage(status int, rawMsg string, tokens ...string) (kind, msg string) {
	kind = classifyHTTP(status, rawMsg)
	if rawMsg == "" {
		return kind, ""
	}
	return kind, cutRedactedMessage(rawMsg, 200, tokens...)
}

// readClassifiedErrorMessage extracts an upstream error message, classifies it
// from the unredacted text, and returns only the scrubbed, 200-rune-bounded
// message so callers never store or expose unredacted upstream text.
func readClassifiedErrorMessage(status int, body io.Reader, tokens ...string) (kind, msg string) {
	return classifyAndCutErrorMessage(status, readRawErrorMessage(body), tokens...)
}

// readErrorMessage extracts a human-readable error message from OpenAI-style JSON
// (`{"error":{"message":...}}`, `{"error":"..."}`, `{"detail":"..."}`) or plain text.
// Known secrets and generic credential patterns are scrubbed before truncating to
// 200 runes so a credential straddling the cutoff cannot leak a partial slice or
// delimiter-split suffix.
func readErrorMessage(body io.Reader, tokens ...string) string {
	rawMsg := readRawErrorMessage(body)
	if rawMsg == "" {
		return ""
	}
	return cutRedactedMessage(rawMsg, 200, tokens...)
}

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func isTransient(err error) bool {
	switch kindOf(err) {
	case failBusy, failNetwork:
		return true
	case failFailed:
		st := statusOf(err)
		return st >= 500
	}
	return false
}
