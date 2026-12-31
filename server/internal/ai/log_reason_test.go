package ai

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// A failed HTTP answer is logged as its status and the gateway's error code, never its body or message: an upstream's
// error body can echo the request, and model_usage lines are shared by purposes whose logs promise never to show the
// provider's words (#18514). A stream that reported an error after the 200 carries the upstream message the same way
// (#51035). A code that is not a short identifier is left out, so free text cannot ride in on it.
func TestLogReasonKeepsTheResponseBodyOut(t *testing.T) {
	answer := func(status int, body string) error {
		return newHTTPError(&http.Response{StatusCode: status, Header: http.Header{}}, []byte(body))
	}
	long := strings.Repeat("x", 65)
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"plain body", answer(502, "private-provider-token private-instruction"), "ai: HTTP 502"},
		{"envelope code", answer(429, `{"error":{"type":"rate_limit_error","code":"account_quota_exhausted","message":"private-instruction"}}`), "ai: HTTP 429 account_quota_exhausted"},
		{"type without a code", answer(400, `{"type":"error","error":{"type":"invalid_request_error","message":"private-instruction"}}`), "ai: HTTP 400 invalid_request_error"},
		{"code with spaces, no type", answer(500, `{"error":{"code":"private-instruction echoed back","message":"x"}}`), "ai: HTTP 500"},
		{"code with spaces falls back to the type", answer(500, `{"error":{"type":"api_error","code":"private-instruction echoed back"}}`), "ai: HTTP 500 api_error"},
		{"code too long", answer(500, `{"error":{"code":"`+long+`"}}`), "ai: HTTP 500"},
		{"numeric code", answer(503, `{"error":{"code":503,"message":"private-instruction"}}`), "ai: HTTP 503 503"},
		{"wrapped", fmt.Errorf("naming: %w", answer(502, "private-provider-token")), "ai: HTTP 502"},
		{"redacted", &redactedError{error: answer(502, "private-provider-token"), text: "ai: HTTP 502: private-provider-token"}, "ai: HTTP 502"},
		{"stream failure type", &streamFailure{status: 529, kind: "overloaded_error", msg: "private-instruction"}, "ai: HTTP 529 overloaded_error"},
		{"stream failure code", &streamFailure{status: 500, kind: "api_error", code: "weekly_budget_exhausted", msg: "private-instruction"}, "ai: HTTP 500 weekly_budget_exhausted"},
		{"stream failure without a status", &streamFailure{kind: "api_error", code: "future_code", msg: "private-instruction"}, "ai: stream failure future_code"},
		{"stream failure free-text code falls back to the type", &streamFailure{status: 400, kind: "invalid_request_error", code: "private-instruction echoed back", msg: "private-instruction"}, "ai: HTTP 400 invalid_request_error"},
		{"wrapped stream failure", fmt.Errorf("model: %w", &streamFailure{status: 502, kind: "api_error", msg: "private-instruction"}), "ai: HTTP 502 api_error"},
		{"chat stream error", streamFailureError("stream error", "future_code", "private-instruction"), "ai: stream failure future_code"},
		{"responses stream error without a code", streamFailureError("response.failed", "", "private-instruction"), "ai: stream failure response.failed"},
		{"wrapped chat stream error without a code", fmt.Errorf("model: %w", streamFailureError("stream error", "", "private-instruction")), "ai: stream failure"},
		{"limit stream error", streamFailureError("stream error", "rate_limit_exceeded", "private-instruction"), "ai: stream failure rate_limit_exceeded"},
		{"messages limit stream error", &streamLimit{reason: ReasonBusy, event: "error", code: "overloaded_error", msg: "private-instruction"}, "ai: stream failure overloaded_error"},
		{"responses limit stream error", &streamLimit{reason: ReasonQuota, event: "response.failed", code: "quota_exhausted", msg: "private-instruction"}, "ai: stream failure quota_exhausted"},
		{"wrapped limit stream error without a code", fmt.Errorf("model: %w", &streamLimit{reason: ReasonBusy, event: "error", msg: "private-instruction"}), "ai: stream failure error"},
		{"refusal keeps its words", &RefusalError{}, ErrRefused.Error()},
		{"other error keeps its words", errors.New("ai: read response: unexpected EOF"), "ai: read response: unexpected EOF"},
		{"no error", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := LogReason(tc.err); got != tc.want {
				t.Fatalf("LogReason = %q, want %q", got, tc.want)
			}
		})
	}
}

// A stream error keeps its text for callers that show it, while LogReason names only its code or event: the upstream
// message can echo the request like an HTTP body (#51035).
func TestStreamFailureErrorKeepsItsText(t *testing.T) {
	err := streamFailureError("stream error", "future_code", "private-instruction")
	if got := err.Error(); got != "ai: stream error: private-instruction" {
		t.Fatalf("Error() = %q", got)
	}
	if got := LogReason(err); strings.Contains(got, "private-instruction") {
		t.Fatalf("LogReason leaked the message: %q", got)
	}
}

// A stream error's structured message stays available to matching and notices through GatewayErrorMessage while
// LogReason keeps it out of the log (#51035).
func TestGatewayErrorMessageReadsStreamFailureMessage(t *testing.T) {
	const missing = "The model example-model does not exist"
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"chat stream error", streamFailureError("stream error", "future_code", missing), missing},
		{"responses stream error", streamFailureError("response.failed", "", missing), missing},
		{"wrapped stream error", fmt.Errorf("model: %w", streamFailureError("stream error", "", missing)), missing},
		{"messages stream failure", &streamFailure{status: 400, kind: "invalid_request_error", msg: missing}, missing},
		{"sanitized", streamFailureError("stream error", "", missing+" sk-secret123456"), missing + " ***"},
		{"clipped", streamFailureError("stream error", "", strings.Repeat("x", 200)), strings.Repeat("x", 119) + "…"},
		{"limit keeps no message", streamFailureError("stream error", "rate_limit_exceeded", "private-instruction"), ""},
		{"messages limit keeps no message", &streamLimit{reason: ReasonBusy, event: "error", code: "overloaded_error", msg: "private-instruction"}, ""},
		{"other error", errors.New("ai: read response: unexpected EOF"), ""},
		{"no error", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := GatewayErrorMessage(tc.err); got != tc.want {
				t.Fatalf("GatewayErrorMessage = %q, want %q", got, tc.want)
			}
			if tc.want != "" && strings.Contains(LogReason(tc.err), missing) {
				t.Fatalf("LogReason leaked the message: %q", LogReason(tc.err))
			}
		})
	}
}

// Callers that emit their reason in hub logs read only the failed HTTP answer's envelope through
// GatewayHTTPErrorMessage: an in-stream error message after the 200 stays out (#51042).
func TestGatewayHTTPErrorMessageExcludesStreamMessages(t *testing.T) {
	const missing = "The model example-model does not exist"
	answer := func(status int, body string) error {
		return newHTTPError(&http.Response{StatusCode: status, Header: http.Header{}}, []byte(body))
	}
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"http envelope", answer(404, `{"error":{"code":"model_not_found","message":"`+missing+`"}}`), missing},
		{"plain http body", answer(502, "private-instruction"), ""},
		{"chat stream error", streamFailureError("stream error", "future_code", missing), ""},
		{"responses stream error", streamFailureError("response.failed", "", missing), ""},
		{"messages stream failure", &streamFailure{status: 400, kind: "invalid_request_error", msg: missing}, ""},
		{"wrapped stream error", fmt.Errorf("model: %w", streamFailureError("stream error", "", missing)), ""},
		{"limit stream error", streamFailureError("stream error", "rate_limit_exceeded", missing), ""},
		{"other error", errors.New("ai: read response: unexpected EOF"), ""},
		{"no error", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := GatewayHTTPErrorMessage(tc.err); got != tc.want {
				t.Fatalf("GatewayHTTPErrorMessage = %q, want %q", got, tc.want)
			}
		})
	}
}
