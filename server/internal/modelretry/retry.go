// Package modelretry classifies temporary model failures and bounds retry delays.
package modelretry

import (
	"math/rand/v2"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

var permanentStatusCodes = []string{"400", "401", "402", "403", "404", "405", "409", "410", "413", "422", "501", "505"}
var upstream5xxStatusCodes = []string{"500", "502", "503", "504", "520", "521", "522", "523", "524", "529"}
var timeoutStatusCodes = []string{"408"}
var rateLimitStatusCodes = []string{"429"}

func isASCIIWordByte(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '_'
}

func hasStatusCode(text string, codes []string) bool {
	for i := 0; i+3 <= len(text); i++ {
		if text[i] < '4' || text[i] > '5' {
			continue
		}
		if (i > 0 && isASCIIWordByte(text[i-1])) || (i+3 < len(text) && isASCIIWordByte(text[i+3])) {
			continue
		}
		tok := text[i : i+3]
		for _, c := range codes {
			if tok == c {
				return true
			}
		}
	}
	return false
}

// containsFoldASCII matches an ASCII lowercase marker case-insensitively without allocating a lowercased copy.
func containsFoldASCII(text, lowerMarker string) bool {
	for i := 0; i+len(lowerMarker) <= len(text); i++ {
		c := text[i]
		if c == lowerMarker[0] || (c >= 'A' && c <= 'Z' && c+('a'-'A') == lowerMarker[0]) {
			if strings.EqualFold(text[i:i+len(lowerMarker)], lowerMarker) {
				return true
			}
		}
	}
	return false
}

func containsMarker(text string, markers []string) bool {
	for _, marker := range markers {
		if containsFoldASCII(text, marker) {
			return true
		}
	}
	return false
}

// Temporary requires positive evidence of a recoverable failure. Permanent
// evidence wins even when an error also quotes an upstream temporary failure.
func Temporary(text string) bool {
	return !Permanent(text) && (AccountExhausted(text) || RateLimited(text) || upstreamFailure(text) ||
		gatewayFailure(text) || containsMarker(text, transientNetworkWords))
}

var accountExhaustedWords = []string{
	"no other eligible account",
	"no eligible upstream",
	"no other eligible upstream",
	"upstream attempt budget is exhausted",
	"upstream attempt budget exhausted",
}

var rateLimitWords = []string{"rate limit", "rate_limit", "too many requests"}

var upstreamServerWords = []string{
	"internal server error",
	"bad gateway",
	"service unavailable",
	"gateway timeout",
	"overloaded",
	"no capacity",
	"at capacity",
	"temporarily unavailable",
	"upstream connect error",
	"upstream request timeout",
	"upstream request failed",
	"upstream unavailable",
}

var capacityUnavailableWords = []string{
	"no capacity",
	"at capacity",
	"capacity is temporarily unavailable",
	"capacity unavailable",
}

var gatewayFailureWords = []string{
	"timed out", "timeout", "deadline exceeded", "econnrefused", "eai_again",
	"connection refused", "connection error", "network is unreachable", "no route to host",
	"can't reach the api server", "unable to connect to api", "no response from api",
}

var transientNetworkWords = []string{
	"socket hang up", "econnreset", "connection reset", "connection closed", "connection lost", "network error",
	"fetch failed", "stream disconnected", "stream error",
}

var permanentWords = []string{
	"unauthorized", "authentication", "permission denied", "access denied", "forbidden", "invalid api key",
	"api key missing", "missing api key", "not logged in", "sign in", "login required", "token expired",
	"verification required",
	"invalid_request", "invalid request", "model_not_found", "model not found", "model does not exist",
	"context length", "context window", "context_length", "prompt is too long", "too many tokens",
	"usage limit", "usage_limit", "quota_exhausted", "insufficient_quota",
	"interrupted by user", "aborted by user", "user aborted", "request was aborted", "cancelled", "canceled",
	"tool loop", "repeated tool", "user decision required",
}

// AccountExhausted recognizes a provider response saying that its upstream
// account pool has no account available for another attempt. It remains a
// transient classification; the caller's policy decides whether to retry it.
func AccountExhausted(text string) bool {
	return containsMarker(text, accountExhaustedWords)
}

// RateLimited recognizes throttling by HTTP status or provider error text.
func RateLimited(text string) bool {
	return hasStatusCode(text, rateLimitStatusCodes) || containsMarker(text, rateLimitWords)
}

// CapacityUnavailable recognizes transient upstream model-capacity shortages
// (such as HTTP 503 "No capacity available for model ...") distinct from
// permanent failures and 429 rate or quota limits.
func CapacityUnavailable(text string) bool {
	return !Permanent(text) && !RateLimited(text) && containsMarker(text, capacityUnavailableWords)
}

func upstreamFailure(text string) bool {
	return hasStatusCode(text, upstream5xxStatusCodes) || containsMarker(text, upstreamServerWords)
}

func gatewayFailure(text string) bool {
	return hasStatusCode(text, timeoutStatusCodes) || containsMarker(text, gatewayFailureWords)
}

// UpstreamServerError recognizes an upstream 5xx or gateway/capacity outage
// (including explicit account-pool exhaustion), distinct from 4xx client/auth
// failures, 429 rate limits, subscription usage limits, and local socket timeouts.
func UpstreamServerError(text string) bool {
	return AccountExhausted(text) || !Permanent(text) && !RateLimited(text) && upstreamFailure(text)
}

// GatewayOrUpstreamFailure also recognizes timeouts and failed connections to
// the gateway, which need not carry a server response.
func GatewayOrUpstreamFailure(text string) bool {
	return AccountExhausted(text) || !Permanent(text) && !RateLimited(text) && (upstreamFailure(text) || gatewayFailure(text))
}

// Permanent recognizes explicit evidence that continuation cannot fix.
func Permanent(text string) bool {
	return hasStatusCode(text, permanentStatusCodes) || containsMarker(text, assistantwire.AuthErrorWords) || containsMarker(text, permanentWords)
}

const MaxDelay = 30 * time.Minute

// Delay returns exponential equal jitter in [ceiling/2, ceiling]. Saturating
// before multiplication keeps arbitrarily late attempts and large bases safe.
func Delay(base time.Duration, attempt int, limited bool) time.Duration {
	ceiling := Ceiling(base, attempt, limited)
	return ceiling/2 + time.Duration(rand.Int64N(int64(ceiling-ceiling/2)+1))
}

func Ceiling(base time.Duration, attempt int, limited bool) time.Duration {
	if base <= 0 {
		base = 15 * time.Second
	}
	d := min(base, MaxDelay)
	if limited {
		d = min(d, MaxDelay/4) * 4
	}
	for i := 0; i < max(attempt, 0) && d < MaxDelay; i++ {
		d = min(d, MaxDelay/2) * 2
	}
	return min(d, MaxDelay)
}
