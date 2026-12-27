package agentprefs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSessionSnoozeLifecycleAndRoutes(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	st := &platformtest.MemStore{}
	liveRow := proto.Session{
		MachineID: "mac",
		SessionID: "sess-1",
		Status:    proto.StatusIdle,
		State:     proto.StateUnread,
		UpdatedAt: now.Add(-10 * time.Minute),
	}
	liveRow.SetAliases([]string{"alias-1"})

	h := &fakeHost{FakeBase: platformtest.NewBase(t), owner: &fakeOwner{}}
	h.SetStore(st)
	c := New(
		h,
		WithCanonicalMachine(func(m string) string { return m }),
		WithLiveSession(func(machine, sid string) (proto.Session, bool) {
			if machine == "mac" && (sid == "sess-1" || sid == "alias-1") {
				return liveRow, true
			}
			return proto.Session{}, false
		}),
		WithClock(func() time.Time { return now }),
	)
	c.Routes()

	postFn := h.Route("POST /api/v1/sessions/{mid}/{sid}/snooze")
	delFn := h.Route("DELETE /api/v1/sessions/{mid}/{sid}/snooze")
	if postFn == nil || delFn == nil {
		t.Fatal("missing snooze routes")
	}

	callSnooze := func(fn http.HandlerFunc, method, path, role, body string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.SetPathValue("mid", "mac")
		req.SetPathValue("sid", "sess-1")
		req.Header.Set(assistantwire.RoleHeader, role)
		w := httptest.NewRecorder()
		fn(w, req)
		return w.Code, w.Body.String()
	}

	// Non-full access is forbidden.
	if code, _ := callSnooze(postFn, "POST", "/api/v1/sessions/mac/sess-1/snooze", "answer", `{"until":"2026-12-27T12:00:00Z"}`); code != http.StatusForbidden {
		t.Fatalf("non-full POST = %d, want 403", code)
	}
	// Past timestamp is rejected.
	if code, _ := callSnooze(postFn, "POST", "/api/v1/sessions/mac/sess-1/snooze", "full", `{"until":"2026-12-27T09:00:00Z"}`); code != http.StatusBadRequest {
		t.Fatalf("past POST = %d, want 400", code)
	}
	// Valid future snooze succeeds and persists.
	until := now.Add(2 * time.Hour)
	code, body := callSnooze(postFn, "POST", "/api/v1/sessions/mac/sess-1/snooze", "full", `{"until":"`+until.Format(time.RFC3339)+`"}`)
	if code != http.StatusOK {
		t.Fatalf("valid POST = %d %s", code, body)
	}
	var resp struct {
		OK           bool      `json:"ok"`
		SnoozedUntil time.Time `json:"snoozed_until"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil || !resp.OK || !resp.SnoozedUntil.Equal(until) {
		t.Fatalf("unexpected POST response: %s (%v)", body, err)
	}

	// ApplySnoozes projects snoozed_until and returns earliest expiry.
	list := []proto.Session{liveRow}
	due := c.ApplySnoozes("mac", list, now)
	if !due.Equal(until) || !list[0].SnoozedUntil().Equal(until) {
		t.Fatalf("ApplySnoozes = due=%v row=%v, want %v", due, list[0].SnoozedUntil(), until)
	}

	// Alias lookup sees the same snooze deadline.
	if got := c.SnoozedUntil("mac", "other-id", []string{"sess-1"}, now); !got.Equal(until) {
		t.Fatalf("alias SnoozedUntil = %v, want %v", got, until)
	}

	// Expiry on read: once now >= until, ApplySnoozes clears snoozed_until immediately without requiring a DB write first.
	expiredList := []proto.Session{liveRow}
	if due := c.ApplySnoozes("mac", expiredList, until); !due.IsZero() || !expiredList[0].SnoozedUntil().IsZero() {
		t.Fatalf("expired ApplySnoozes = due=%v row=%v, want zero", due, expiredList[0].SnoozedUntil())
	}

	// Auto-wake on newer activity (working / needs_you / unread after snoozed_at).
	activeList := []proto.Session{liveRow}
	activeList[0].State = proto.StateNeedsYou
	activeList[0].PendingInteractions = 1
	activeList[0].UpdatedAt = now.Add(time.Minute)
	if due := c.ApplySnoozes("mac", activeList, now.Add(time.Minute)); !due.IsZero() || !activeList[0].SnoozedUntil().IsZero() {
		t.Fatalf("auto-wake ApplySnoozes = due=%v row=%v, want zero", due, activeList[0].SnoozedUntil())
	}

	// Re-snooze and verify DELETE clears it.
	if code, body := callSnooze(postFn, "POST", "/api/v1/sessions/mac/sess-1/snooze", "full", `{"until":"`+until.Format(time.RFC3339)+`"}`); code != http.StatusOK {
		t.Fatalf("re-snooze POST = %d %s", code, body)
	}
	if code, body := callSnooze(delFn, "DELETE", "/api/v1/sessions/mac/sess-1/snooze", "full", ""); code != http.StatusOK {
		t.Fatalf("DELETE = %d %s", code, body)
	}
	if c.IsSnoozed("mac", liveRow, now) {
		t.Fatal("session still snoozed after DELETE")
	}

	// PruneExpiredSnoozes removes expired records from store.
	if _, err := c.SetSnooze(context.Background(), "mac", "sess-1", nil, until); err != nil {
		t.Fatal(err)
	}
	if pruned := c.PruneExpiredSnoozes(context.Background(), until.Add(time.Second)); pruned != 1 {
		t.Fatalf("PruneExpiredSnoozes = %d, want 1", pruned)
	}
}
