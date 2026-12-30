package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"testing"
)

type stubNetError struct{ timeout bool }

func (e stubNetError) Error() string   { return "stub network failure" }
func (e stubNetError) Timeout() bool   { return e.timeout }
func (e stubNetError) Temporary() bool { return true }

func TestIsTransientDownloadError(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "moved release", err: &MovedError{Checked: "v1", Now: &Published{Manifest: &Manifest{Version: "v2"}}, err: errMismatch}, want: true},
		{name: "truncated short download", err: shortError{errors.New("got 10 of 100 bytes")}, want: true},
		{name: "checksum mismatch", err: fmt.Errorf("%w: personad.gz", errMismatch), want: false},
		{name: "http 404 not found", err: errNotFound, want: false},
		{name: "http 408 timeout", err: httpStatusError{url: "https://example.com/a.gz", code: http.StatusRequestTimeout}, want: true},
		{name: "http 429 rate limit", err: httpStatusError{url: "https://example.com/a.gz", code: http.StatusTooManyRequests}, want: true},
		{name: "http 500", err: httpStatusError{url: "https://example.com/a.gz", code: http.StatusInternalServerError}, want: true},
		{name: "http 502", err: httpStatusError{url: "https://example.com/a.gz", code: http.StatusBadGateway}, want: true},
		{name: "http 503", err: httpStatusError{url: "https://example.com/a.gz", code: http.StatusServiceUnavailable}, want: true},
		{name: "http 504", err: httpStatusError{url: "https://example.com/a.gz", code: http.StatusGatewayTimeout}, want: true},
		{name: "http 400", err: httpStatusError{url: "https://example.com/a.gz", code: http.StatusBadRequest}, want: false},
		{name: "http 401", err: httpStatusError{url: "https://example.com/a.gz", code: http.StatusUnauthorized}, want: false},
		{name: "http 403", err: httpStatusError{url: "https://example.com/a.gz", code: http.StatusForbidden}, want: false},
		{name: "context deadline", err: context.DeadlineExceeded, want: true},
		{name: "context canceled", err: context.Canceled, want: true},
		{name: "eof", err: io.EOF, want: true},
		{name: "unexpected eof", err: io.ErrUnexpectedEOF, want: true},
		{name: "net timeout", err: stubNetError{timeout: true}, want: true},
		{name: "net error", err: &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}, want: true},
		{name: "url error", err: &url.Error{Op: "Get", URL: "https://example.com/a.gz", Err: errors.New("tls handshake timeout")}, want: true},
		{name: "local permission error", err: &os.PathError{Op: "open", Path: "/tmp/a", Err: os.ErrPermission}, want: false},
		{name: "generic error", err: errors.New("invalid artifact name"), want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := IsTransientDownloadError(tc.err); got != tc.want {
				t.Fatalf("IsTransientDownloadError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
