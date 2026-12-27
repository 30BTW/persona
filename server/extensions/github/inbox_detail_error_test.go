package github

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/github/internal/wire"
)

func TestPermanentDetailErrorClassification(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"deleted issue 404", fmt.Errorf("GitHub GET: 404 Not Found"), true},
		{"gone issue 410", fmt.Errorf("GitHub GET: 410 Gone"), true},
		{"forbidden repo 403", fmt.Errorf("GitHub GET: 403 Forbidden"), true},
		{"unauthorized 401 stays retryable", fmt.Errorf("GitHub GET: 401 Unauthorized"), false},
		{"proxy auth 407 stays retryable", fmt.Errorf("GitHub GET: 407 Proxy Authentication Required"), false},
		{"request timeout 408 stays retryable", fmt.Errorf("GitHub GET: 408 Request Timeout"), false},
		{"rate limit 429 stays retryable", fmt.Errorf("GitHub GET: 429 Too Many Requests"), false},
		{"rate limited 403 stays retryable", fmt.Errorf("GitHub GET: 403 rate limit"), false},
		{"server error 500 stays retryable", fmt.Errorf("GitHub GET: 500 Internal Server Error"), false},
		{"transport failure stays retryable", fmt.Errorf("GitHub request failed"), false},
		{"account change stays retryable", ErrAccountChanged, false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isPermanentDetailError(tc.err); got != tc.want {
				t.Fatalf("isPermanentDetailError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestApplyNotificationsPermanentDetailErrorDoesNotHoldPoll(t *testing.T) {
	now := time.Now().UTC()
	notification := Notification{
		ID:        wire.NotificationID("1"),
		Reason:    "mention",
		UpdatedAt: now,
	}
	notification.Subject.Type = wire.SubjectIssue
	notification.Subject.URL = "https://api.github.com/repos/example-org/example-repo/issues/7"
	notification.Subject.Title = "Need a look"
	notification.Repository.FullName = "example-org/example-repo"

	for _, tc := range []struct {
		name string
		code int
		want bool // retry
	}{
		{"404 is permanent and advances the watermark", http.StatusNotFound, false},
		{"410 is permanent and advances the watermark", http.StatusGone, false},
		{"500 stays retryable", http.StatusInternalServerError, true},
		{"429 stays retryable", http.StatusTooManyRequests, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var inbox Inbox
			req := Request(func(_ context.Context, method, path string, _ http.Header, _ any) (int, http.Header, error) {
				if method == http.MethodGet && path == "/repos/example-org/example-repo/issues/7" {
					return tc.code, http.Header{}, fmt.Errorf("GitHub GET: %d %s", tc.code, http.StatusText(tc.code))
				}
				t.Fatalf("unexpected request %s %s", method, path)
				return http.StatusNotFound, nil, nil
			})
			p := inbox.Poller(req, Rules{}, InboxIO{
				Account:    func(context.Context) string { return "me" },
				RatesLow:   func() bool { return false },
				MaxDetails: DefaultMaxDetails,
			})
			_, retry := p.ApplyNotifications(t.Context(), []Notification{notification}, true, now)
			if retry != tc.want {
				t.Fatalf("retry = %v, want %v (watermark must advance only for permanent refusals)", retry, tc.want)
			}
		})
	}
}
