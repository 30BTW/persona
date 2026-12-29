// Package urgentcalltest checks call visibility with the assistant's real space and grant readers.
//
//persona:layer testkit
package urgentcalltest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"maps"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/db"
)

// CheckAnswerVisibility exercises the whole header before the client has identified a single call.
// The fixture supplies a tagged main conversation, a health conversation and the provider grants.
func CheckAnswerVisibility(t *testing.T, d *db.DB, now time.Time, read func(context.Context, string, bool) string,
	hides func(extension, space string) bool, failTrust func()) {
	ctx := t.Context()
	const main, health = "main-0000-0000", "slee-0000-0000"
	calls := []db.UrgentCall{
		{ID: "main", Conversation: main},
		{ID: "private", Conversation: health},
		{ID: "unbound"},
		{ID: "missing", Conversation: "missing"},
		{ID: "orphan", Conversation: "orphan"},
	}
	for i := range calls {
		c := &calls[i]
		c.State, c.CreatedAt, c.Title = urgentcall.CallRinging, now, "opening-"+c.ID
		if err := d.InsertUrgentCall(ctx, *c); err != nil {
			t.Fatal(err)
		}
	}
	update := func(c *db.UrgentCall, state string, at *time.Time) {
		t.Helper()
		c.State, c.AnsweredAt = state, at
		if ok, err := d.UpdateUrgentCall(ctx, *c); err != nil || !ok {
			t.Fatalf("update %s: %v %v", c.ID, ok, err)
		}
		c.Version++
	}
	snapshot := func(ext string, full bool) map[string]string {
		t.Helper()
		value := read(ctx, ext, full)
		if value == "" {
			return nil
		}
		raw, err := base64.RawURLEncoding.DecodeString(value)
		if err != nil {
			t.Fatal(err)
		}
		var rows []struct {
			ID           string `json:"call_id"`
			Conversation string `json:"conversation_id"`
		}
		if err := json.Unmarshal(raw, &rows); err != nil || len(rows) == 0 {
			t.Fatalf("expected a nonempty list or no header: %s, %v", raw, err)
		}
		got := make(map[string]string, len(rows))
		for _, row := range rows {
			got[row.ID] = row.Conversation
		}
		if len(got) != len(rows) {
			t.Fatal("duplicate call IDs")
		}
		return got
	}
	spaces := map[string]string{main: "", health: "health", "": ""}
	ordinary := map[string]string{"main": main, "unbound": ""}
	both := map[string]string{"main": main, "unbound": "", "private": health}
	all := maps.Clone(both)
	all["missing"] = "missing"
	all["orphan"] = "orphan"
	for _, tc := range []struct {
		name, ext string
		full      bool
		want      map[string]string
	}{
		{"direct", "provider", true, all},
		{"relayed", "provider", false, ordinary},
		{"market", "market", false, ordinary},
		{"revoked", "qa-memory", false, ordinary},
		{"empty ID", "", false, ordinary},
		{"owner", "own", false, both},
		{"category", "qa-other", false, both},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := snapshot(tc.ext, tc.full); !maps.Equal(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
	t.Run("filtered empty", func(t *testing.T) {
		update(&calls[0], urgentcall.CallEnded, nil)
		update(&calls[2], urgentcall.CallEnded, nil)
		if got := read(ctx, "qa-memory", false); got != "" {
			t.Fatal("filtered calls must leave no header")
		}
	})
	t.Run("intersection", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			ext := rapid.SampledFrom([]string{"", "provider", "qa-memory", "own", "qa-other"}).Draw(rt, "provider")
			want := map[string]string{}
			visible := map[string]string{}
			for i := range calls {
				c := &calls[i]
				state := rapid.SampledFrom([]string{"ringing", "answered", "ended", "missed", "declined", "failed", "cancelled"}).Draw(rt, c.ID+" state")
				var at *time.Time
				if rapid.Bool().Draw(rt, c.ID+" timestamp") {
					age := rapid.SampledFrom([]time.Duration{0, time.Minute, 5 * time.Minute, 5*time.Minute + time.Microsecond, time.Hour}).Draw(rt, c.ID+" age")
					when := now.Add(-age)
					at = &when
				}
				update(c, state, at)
				if (state != "ringing" && state != "answered") || at != nil && now.Sub(*at) > 5*time.Minute {
					continue
				}
				want[c.ID] = c.Conversation
				space, known := spaces[c.Conversation]
				if known && !hides(ext, space) {
					visible[c.ID] = c.Conversation
				}
			}
			for full, expected := range map[bool]map[string]string{true: want, false: visible} {
				if got := snapshot(ext, full); !maps.Equal(got, expected) {
					rt.Fatalf("provider %q, full=%t: got %v, want %v", ext, full, got, expected)
				}
			}
		})
	})
	t.Run("grant read failed", func(t *testing.T) {
		for i := range calls {
			update(&calls[i], urgentcall.CallRinging, nil)
		}
		failTrust()
		if got := snapshot("own", false); !maps.Equal(got, ordinary) {
			t.Errorf("failed grant read: got %v, want %v", got, ordinary)
		}
	})
}
