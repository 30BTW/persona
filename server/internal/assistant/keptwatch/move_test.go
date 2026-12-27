package keptwatch

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type moved struct {
	id          int64
	from, title string
	text        string
	waits       bool
	at, lookBy  time.Time
}

func movedWake(m moved) (string, bool, time.Time) { return m.from, m.waits, m.at }
func movedText(ms []moved) (out []string) {
	for _, m := range ms {
		out = append(out, m.text)
	}
	return out
}

func TestDueTakesTheSendersMessagesWhoseTimeHasCome(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	quiet := []moved{
		{from: "a", waits: true, text: "held by the cap"},
		{from: "b", waits: true, text: "another sender's"},
		{from: "a", text: "silent"},
		{from: "a", waits: true, at: now, text: "due now"},
		{from: "a", waits: true, at: now.Add(2 * time.Hour), text: "in two hours"},
		{from: "a", waits: true, at: now.Add(time.Hour), text: "in an hour"},
	}
	due, rest, next := Due(quiet, "a", now, movedWake)
	if got := movedText(due); !slices.Equal(got, []string{"held by the cap", "due now"}) {
		t.Errorf("due = %q", got)
	}
	if got := movedText(rest); !slices.Equal(got, []string{"another sender's", "silent", "in two hours", "in an hour"}) || !next.Equal(now.Add(time.Hour)) {
		t.Errorf("rest = %q, next %v", got, next)
	}
	if _, _, next := Due(quiet[:4], "a", now, movedWake); !next.IsZero() {
		t.Errorf("next = %v with none left to wake for", next)
	}
}

func TestJoinedKeepsOrderAndTheNewestTitle(t *testing.T) {
	due := []moved{{title: "Old", text: "one"}, {title: "New", text: "two"}, {text: "three"}}
	if title, text := Joined(due, func(m moved) (string, string) { return m.title, m.text }); title != "New" || text != "one\n\ntwo\n\nthree" {
		t.Errorf("joined = %q, %q", title, text)
	}
}

func TestUnwokenKeepsTheMessagesToBeRead(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	quiet := []moved{{from: "a", waits: true, at: now.Add(time.Hour), text: "x"}, {from: "b", waits: true, text: "y"}}
	kept, changed := Unwoken(quiet, "a", now, movedWake, func(m moved, lookBy time.Time) moved { m.waits, m.lookBy = false, lookBy; return m })
	if len(kept) != 2 || kept[0].waits || !kept[0].lookBy.Equal(now.Add(LookBy)) || kept[1] != quiet[1] || !slices.Equal(changed, kept[:1]) {
		t.Errorf("kept %+v, changed %+v", kept, changed)
	}
	if !quiet[0].waits {
		t.Error("the caller's messages changed")
	}
}

func TestAnyCarriedAndTheRowsOfKeptMessages(t *testing.T) {
	quiet := []moved{{id: 1, text: "x"}, {text: "no row"}, {id: 3, text: "bad"}}
	same := func(a, b moved) bool { return a.id == b.id }
	items := func(s []moved) []moved { return s }
	if AnyCarried(map[string][]moved{"k": {{id: 9}}}, items, quiet, same) || !AnyCarried(map[string][]moved{"j": nil, "k": {{id: 9}, {id: 3}}}, items, quiet, same) {
		t.Error("a carry is not told by its items")
	}
	rows := EncodeKept("conv", quiet, func(m moved) int64 { return m.id }, func(conv string, m moved, _ string) (db.RelayLaterRow, error) {
		if m.text == "bad" {
			return db.RelayLaterRow{}, errors.New("cannot be written")
		}
		return db.RelayLaterRow{ID: m.id, ConversationID: conv, Payload: json.RawMessage(`{}`)}, nil
	})
	if len(rows) != 1 || rows[0].ID != 1 || rows[0].ConversationID != "conv" {
		t.Errorf("rows = %+v", rows)
	}
	senders := WakeSenders([]moved{{from: "a", waits: true}, {from: "b"}, {from: "a", waits: true}}, func(m moved) string {
		if m.waits {
			return m.from
		}
		return ""
	})
	if !slices.Equal(senders, []string{"a"}) {
		t.Errorf("senders = %q", senders)
	}
}
