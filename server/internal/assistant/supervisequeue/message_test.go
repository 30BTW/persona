package supervisequeue

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestPendingRelayOrder(t *testing.T) {
	const (
		limit   = 3
		maxWait = 5 * time.Minute
	)
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	queued := now.Add(-time.Minute)
	later := queued.Add(time.Millisecond)

	head := func(modify func(*db.RelayMessage[string, string])) db.RelayMessage[string, string] {
		m := db.RelayMessage[string, string]{From: "source", Tool: "conversation_send", QueuedAt: queued}
		if modify != nil {
			modify(&m)
		}
		return m
	}
	second := func(modify func(*db.RelayMessage[string, string])) db.RelayMessage[string, string] {
		m := db.RelayMessage[string, string]{From: "source", Tool: "conversation_send", QueuedAt: later}
		if modify != nil {
			modify(&m)
		}
		return m
	}

	for _, tc := range []struct {
		name         string
		head         db.RelayMessage[string, string]
		second       db.RelayMessage[string, string]
		urgentSecond bool
		wantBlocked  [2]bool
	}{
		{
			name:        "tried before verification",
			head:        head(func(m *db.RelayMessage[string, string]) { m.TriedAt = queued }),
			second:      second(nil),
			wantBlocked: [2]bool{false, true},
		},
		{
			name:        "doubted only recovery",
			head:        head(func(m *db.RelayMessage[string, string]) { m.DoubtedAt = queued }),
			second:      second(nil),
			wantBlocked: [2]bool{false, true},
		},
		{
			name: "same enqueue time keeps queue order",
			head: head(func(m *db.RelayMessage[string, string]) {
				m.Looks = 1
				m.LookAfter = queued.Add(10 * time.Second)
			}),
			second:      second(func(m *db.RelayMessage[string, string]) { m.QueuedAt = queued }),
			wantBlocked: [2]bool{false, true},
		},
		{
			name: "under five minutes still waits",
			head: head(func(m *db.RelayMessage[string, string]) {
				m.QueuedAt = now.Add(-4*time.Minute - 59*time.Second)
				m.Looks = 1
			}),
			second: second(func(m *db.RelayMessage[string, string]) {
				m.QueuedAt = now.Add(-4*time.Minute - 59*time.Second).Add(time.Millisecond)
			}),
			wantBlocked: [2]bool{false, true},
		},
		{
			name: "at five minutes releases",
			head: head(func(m *db.RelayMessage[string, string]) {
				m.QueuedAt = now.Add(-maxWait)
				m.Looks = 1
			}),
			second: second(func(m *db.RelayMessage[string, string]) {
				m.QueuedAt = now.Add(-maxWait).Add(time.Millisecond)
			}),
			wantBlocked: [2]bool{false, false},
		},
		{
			name:        "two read failures still waits",
			head:        head(func(m *db.RelayMessage[string, string]) { m.ReadFailures = 2 }),
			second:      second(nil),
			wantBlocked: [2]bool{false, true},
		},
		{
			name:        "three read failures releases",
			head:        head(func(m *db.RelayMessage[string, string]) { m.ReadFailures = 3 }),
			second:      second(nil),
			wantBlocked: [2]bool{false, false},
		},
		{
			name: "future look after without an attempt does not block",
			head: head(func(m *db.RelayMessage[string, string]) {
				m.LookAfter = now.Add(10 * time.Second)
			}),
			second:      second(nil),
			wantBlocked: [2]bool{false, false},
		},
		{
			name: "withdrawn head does not block",
			head: head(func(m *db.RelayMessage[string, string]) {
				m.TriedAt = queued
				m.Withdrawn = true
			}),
			second:      second(nil),
			wantBlocked: [2]bool{false, false},
		},
		{
			name:        "other sender independent",
			head:        head(func(m *db.RelayMessage[string, string]) { m.TriedAt = queued }),
			second:      second(func(m *db.RelayMessage[string, string]) { m.From = "other" }),
			wantBlocked: [2]bool{false, false},
		},
		{
			name:        "owner message independent",
			head:        head(func(m *db.RelayMessage[string, string]) { m.TriedAt = queued }),
			second:      second(func(m *db.RelayMessage[string, string]) { m.Owner = true }),
			wantBlocked: [2]bool{false, false},
		},
		{
			name:         "urgent message independent",
			head:         head(func(m *db.RelayMessage[string, string]) { m.TriedAt = queued }),
			second:       second(nil),
			urgentSecond: true,
			wantBlocked:  [2]bool{false, false},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			messages := []db.RelayMessage[string, string]{tc.head, tc.second}
			behind := PendingRelayOrder(len(messages), func(i int) *db.RelayMessage[string, string] {
				return &messages[i]
			}, now, maxWait, limit)
			for i, want := range tc.wantBlocked {
				if got := behind(i, i == 1 && tc.urgentSecond); got != want {
					t.Errorf("behind(%d) = %v, want %v", i, got, want)
				}
			}
		})
	}

	// Queue index is a tie-breaker, never the primary order: the earlier
	// enqueue time may sit at a later index after priority reordering.
	t.Run("enqueue time precedes queue index", func(t *testing.T) {
		messages := []db.RelayMessage[string, string]{
			{From: "source", Tool: "conversation_send", QueuedAt: later, TriedAt: later},
			{From: "source", Tool: "conversation_send", QueuedAt: queued, Looks: 1},
		}
		behind := PendingRelayOrder(len(messages), func(i int) *db.RelayMessage[string, string] {
			return &messages[i]
		}, now, maxWait, limit)
		if !behind(0, false) {
			t.Errorf("later-time message at index 0 must wait behind the earlier head")
		}
		if behind(1, false) {
			t.Errorf("earliest pending head must not block itself")
		}
	})
}

func TestRecheckExpiredReceiptPreservesDelivery(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name            string
		age             time.Duration
		queued, expired bool
	}{
		{"waiting", time.Minute, true, false},
		{"expired", 11 * time.Minute, true, true},
		{"not queued", 11 * time.Minute, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := db.RelayMessage[string, string]{OnceID: "once", TriedAt: now.Add(-tc.age), DeliveryQueued: tc.queued, LookAfter: now.Add(time.Minute), LaterID: 42}
			want := m
			if tc.expired {
				want.LookAfter = time.Time{}
			}
			RecheckExpiredReceipt(&m, now, 10*time.Minute)
			if m != want {
				t.Fatalf("receipt after recheck = %+v, want %+v", m, want)
			}
			encoded, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			var decoded db.RelayMessage[string, string]
			if err = json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatal(err)
			}
			want.LaterID = 0
			if decoded != want {
				t.Fatalf("persisted relay = %+v, want %+v", decoded, want)
			}
		})
	}
}
