package main

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestParseRateLimitWaitNoInt64Overflow verifies that large Retry-After seconds and
// far-future or millisecond X-RateLimit-Reset headers saturate at maxRetryAfterCap
// instead of overflowing time.Duration to a negative value.
func TestParseRateLimitWaitNoInt64Overflow(t *testing.T) {
	cases := []struct {
		name   string
		header string
		value  string
		want   time.Duration
	}{
		{
			name:   "retry_after_overflow_10e9",
			header: "Retry-After",
			value:  "10000000000",
			want:   maxRetryAfterCap,
		},
		{
			name:   "retry_after_overflow_boundary",
			header: "Retry-After",
			value:  "9223372037",
			want:   maxRetryAfterCap,
		},
		{
			name:   "retry_after_max_int64",
			header: "Retry-After",
			value:  "9223372036854775807",
			want:   maxRetryAfterCap,
		},
		{
			name:   "x_ratelimit_reset_milliseconds",
			header: "X-RateLimit-Reset",
			value:  "1798449000000",
			want:   maxRetryAfterCap,
		},
		{
			name:   "x_ratelimit_reset_far_future_seconds",
			header: "X-RateLimit-Reset",
			value:  "20000000000",
			want:   maxRetryAfterCap,
		},
		{
			name:   "x_ratelimit_reset_max_int64",
			header: "X-RateLimit-Reset",
			value:  "9223372036854775807",
			want:   maxRetryAfterCap,
		},
		{
			name:   "x_ratelimit_reset_min_int64",
			header: "X-RateLimit-Reset",
			value:  "-9223372036854775808",
			want:   5 * time.Second,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hdr := http.Header{}
			hdr.Set(tc.header, tc.value)
			res := &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     hdr,
			}
			got := parseRateLimitWait(res)
			if got != tc.want {
				t.Fatalf("parseRateLimitWait(%s=%q) = %v, want %v", tc.header, tc.value, got, tc.want)
			}
		})
	}
}

// TestParseRateLimitWaitRapidBounds checks that parseRateLimitWait always returns
// a positive duration within [1s, maxRetryAfterCap] for all integer Retry-After and
// X-RateLimit-Reset headers without overflowing.
func TestParseRateLimitWaitRapidBounds(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		useRetryAfter := rapid.Bool().Draw(rt, "useRetryAfter")
		val := rapid.Int64().Draw(rt, "val")
		hdr := http.Header{}
		if useRetryAfter {
			hdr.Set("Retry-After", strconv.FormatInt(val, 10))
		} else {
			hdr.Set("X-RateLimit-Reset", strconv.FormatInt(val, 10))
		}
		got := parseRateLimitWait(&http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     hdr,
		})
		if got < time.Second || got > maxRetryAfterCap {
			rt.Fatalf("parseRateLimitWait(useRetryAfter=%t val=%d) = %v, outside [1s, %v]", useRetryAfter, val, got, maxRetryAfterCap)
		}
		if useRetryAfter && val >= int64(maxRetryAfterCap/time.Second) && got != maxRetryAfterCap {
			rt.Fatalf("large Retry-After=%d returned %v, want %v", val, got, maxRetryAfterCap)
		}
		if !useRetryAfter && val > time.Now().Unix()+int64(maxRetryAfterCap/time.Second)+60 && got != maxRetryAfterCap {
			rt.Fatalf("far-future X-RateLimit-Reset=%d returned %v, want %v", val, got, maxRetryAfterCap)
		}
	})
}
