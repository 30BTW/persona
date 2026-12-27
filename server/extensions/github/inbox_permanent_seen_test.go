package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/github/internal/wire"
)

// TestPollPermanentDetailFailuresRememberStampAndDeliverReadable places more
// permanently inaccessible notifications ahead of one readable one, past the
// bounded detail budget. The second poll must not fetch the same permanent
// stamps again, must reach the readable notification, and must advance the
// poll watermark.
func TestPollPermanentDetailFailuresRememberStampAndDeliverReadable(t *testing.T) {
	const permanent = DefaultMaxDetails + 5 // 35, above the 30-detail budget
	const readableNumber = permanent + 1

	now := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	buildNotification := func(number int, newer time.Time) wire.Notification {
		var n wire.Notification
		n.ID = wire.NotificationID(fmt.Sprintf("n-%d", number))
		n.Reason = "mention"
		n.UpdatedAt = newer
		n.Subject.Type = wire.SubjectIssue
		n.Subject.URL = fmt.Sprintf("https://api.github.com/repos/example-org/example-repo/issues/%d", number)
		n.Subject.Title = fmt.Sprintf("Issue %d", number)
		n.Repository.FullName = "example-org/example-repo"
		n.Repository.HTMLURL = "https://github.com/example-org/example-repo"
		return n
	}

	notifications := make([]wire.Notification, 0, permanent+1)
	for i := 1; i <= permanent; i++ {
		notifications = append(notifications, buildNotification(i, now.Add(time.Duration(i)*time.Second)))
	}
	notifications = append(notifications, buildNotification(readableNumber, now.Add(-time.Hour)))
	listJSON, err := json.Marshal(notifications)
	if err != nil {
		t.Fatal(err)
	}

	var issueCalls []int
	req := Request(func(_ context.Context, method, path string, _ http.Header, out any) (int, http.Header, error) {
		switch {
		case strings.HasPrefix(path, "/notifications?"):
			if err := json.Unmarshal(listJSON, out); err != nil {
				return http.StatusInternalServerError, nil, err
			}
			return http.StatusOK, http.Header{"Last-Modified": {"Mon, 27 Dec 2026 09:00:00 GMT"}}, nil
		case strings.Contains(path, "/comments"):
			_ = json.Unmarshal([]byte(`[]`), out)
			return http.StatusOK, http.Header{}, nil
		case strings.Contains(path, "/issues/"):
			rest := strings.TrimPrefix(path, "/repos/example-org/example-repo/issues/")
			rest = strings.SplitN(rest, "?", 2)[0]
			number := 0
			if _, err := fmt.Sscanf(rest, "%d", &number); err != nil {
				return http.StatusNotFound, http.Header{}, err
			}
			issueCalls = append(issueCalls, number)
			if number <= permanent {
				code := http.StatusNotFound
				if number%2 == 0 {
					code = http.StatusForbidden
				}
				return code, http.Header{}, fmt.Errorf("GitHub GET: %d %s", code, http.StatusText(code))
			}
			issue := fmt.Sprintf(`{"number":%d,"title":"Readable","state":"open","body":"hello","comments":0,"user":{"login":"alice"},"html_url":"https://github.com/example-org/example-repo/issues/%d","created_at":%q,"updated_at":%q}`,
				number, number, now.Format(time.RFC3339), now.Format(time.RFC3339))
			_ = json.Unmarshal([]byte(issue), out)
			return http.StatusOK, http.Header{}, nil
		default:
			return http.StatusNotFound, http.Header{}, fmt.Errorf("unexpected request %s %s", method, path)
		}
	})

	var inbox Inbox
	poller := inbox.Poller(req, Rules{}, InboxIO{
		Account:      func(context.Context) string { return "me" },
		RatesLow:     func() bool { return false },
		PauseLeft:    func() time.Duration { return 0 },
		MaxDetails:   DefaultMaxDetails,
		AvatarRef:    func(context.Context, string, string) string { return "" },
		PreviousLast: func(context.Context, string) string { return "" },
	})

	// First poll: the bounded budget is spent on the first permanent failures,
	// so the readable notification is not reached yet and the watermark holds.
	if _, _, err := poller.Poll(context.Background()); err != nil {
		t.Fatalf("first poll: %v", err)
	}
	if len(issueCalls) != DefaultMaxDetails {
		t.Fatalf("first poll issue calls = %d, want %d (budget)", len(issueCalls), DefaultMaxDetails)
	}
	for i, number := range issueCalls {
		if number != i+1 {
			t.Fatalf("first poll call %d = issue %d, want %d", i, number, i+1)
		}
	}
	if inbox.lastModified != "" {
		t.Fatalf("watermark advanced after budget starvation: lastModified=%q", inbox.lastModified)
	}

	// Second poll: the permanent stamps already seen must be skipped, leaving
	// budget for the remaining permanent failures and the readable one.
	issueCalls = nil
	if _, _, err := poller.Poll(context.Background()); err != nil {
		t.Fatalf("second poll: %v", err)
	}
	wantCalls := []int{31, 32, 33, 34, 35, readableNumber}
	if len(issueCalls) != len(wantCalls) {
		t.Fatalf("second poll issue calls = %v, want %v", issueCalls, wantCalls)
	}
	for i, number := range issueCalls {
		if number != wantCalls[i] {
			t.Fatalf("second poll issue calls = %v, want %v", issueCalls, wantCalls)
		}
	}
	if inbox.lastModified == "" {
		t.Fatal("watermark did not advance after the readable notification was processed")
	}
	if inbox.fullAt.IsZero() {
		t.Fatal("full poll timestamp was not recorded after a successful poll")
	}
	rows := inbox.Collect()
	if len(rows) != 1 || rows[0].Thread != "example-org/example-repo#36" {
		t.Fatalf("readable notification not delivered: %+v", rows)
	}
}

// TestPermanentFailureReprocessesWhenStampChanges confirms a permanent refusal
// is remembered only for that notification's updated_at stamp: a later edit
// changes the stamp and the thread is read once again.
func TestPermanentFailureReprocessesWhenStampChanges(t *testing.T) {
	stamp := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	n := wire.Notification{
		ID:        wire.NotificationID("n-1"),
		Reason:    "mention",
		UpdatedAt: stamp,
	}
	n.Subject.Type = wire.SubjectIssue
	n.Subject.URL = "https://api.github.com/repos/example-org/example-repo/issues/7"
	n.Repository.FullName = "example-org/example-repo"

	var inbox Inbox
	calls := 0
	req := Request(func(_ context.Context, _, path string, _ http.Header, _ any) (int, http.Header, error) {
		if strings.Contains(path, "/issues/7") {
			calls++
			return http.StatusNotFound, http.Header{}, fmt.Errorf("GitHub GET: 404 Not Found")
		}
		t.Fatalf("unexpected request %s", path)
		return http.StatusNotFound, nil, nil
	})
	poller := inbox.Poller(req, Rules{}, InboxIO{
		Account:    func(context.Context) string { return "me" },
		RatesLow:   func() bool { return false },
		MaxDetails: DefaultMaxDetails,
	})

	if _, retry := poller.ApplyNotifications(context.Background(), []wire.Notification{n}, true, time.Now()); retry {
		t.Fatal("permanent 404 should not request retry")
	}
	if calls != 1 {
		t.Fatalf("first call count = %d, want 1", calls)
	}

	// Same stamp is skipped without another detail read.
	if _, retry := poller.ApplyNotifications(context.Background(), []wire.Notification{n}, true, time.Now()); retry {
		t.Fatal("same stamp should not request retry")
	}
	if calls != 1 {
		t.Fatalf("same stamp re-read detail: calls = %d, want 1", calls)
	}

	// A new updated_at is a new stamp and is processed again.
	n.UpdatedAt = stamp.Add(time.Minute)
	if _, retry := poller.ApplyNotifications(context.Background(), []wire.Notification{n}, true, time.Now()); retry {
		t.Fatal("changed stamp permanent 404 should not request retry")
	}
	if calls != 2 {
		t.Fatalf("changed stamp did not re-read detail: calls = %d, want 2", calls)
	}
}

// TestTransientDetailFailuresAreRetriedWithoutSeen verifies 401/407/408/429/5xx
// failures keep retrying and never record the stamp as seen.
func TestTransientDetailFailuresAreRetriedWithoutSeen(t *testing.T) {
	notification := wire.Notification{
		ID:        wire.NotificationID("n-1"),
		Reason:    "mention",
		UpdatedAt: time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC),
	}
	notification.Subject.Type = wire.SubjectIssue
	notification.Subject.URL = "https://api.github.com/repos/example-org/example-repo/issues/7"
	notification.Repository.FullName = "example-org/example-repo"

	for _, code := range []int{http.StatusUnauthorized, http.StatusProxyAuthRequired, http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var inbox Inbox
			calls := 0
			req := Request(func(_ context.Context, _, path string, _ http.Header, _ any) (int, http.Header, error) {
				if strings.Contains(path, "/issues/7") {
					calls++
					return code, http.Header{}, fmt.Errorf("GitHub GET: %d %s", code, http.StatusText(code))
				}
				t.Fatalf("unexpected request %s", path)
				return http.StatusNotFound, nil, nil
			})
			poller := inbox.Poller(req, Rules{}, InboxIO{
				Account:    func(context.Context) string { return "me" },
				RatesLow:   func() bool { return false },
				MaxDetails: DefaultMaxDetails,
			})

			for round := 1; round <= 2; round++ {
				_, retry := poller.ApplyNotifications(context.Background(), []wire.Notification{notification}, true, time.Now())
				if !retry {
					t.Fatalf("round %d: transient %d failure did not request retry", round, code)
				}
				if calls != round {
					t.Fatalf("round %d: detail calls = %d, want %d (retry must re-read)", round, calls, round)
				}
			}
			inbox.mu.Lock()
			_, seen := inbox.seen[notification.ID]
			inbox.mu.Unlock()
			if seen {
				t.Fatalf("transient %d failure recorded the stamp as seen", code)
			}
		})
	}
}
