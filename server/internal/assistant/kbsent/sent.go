// Package kbsent marks the lines of a knowledge base day that the owner sent from Persona, by the sent-as-user ledger
// (docs/extensions/extensions.md "Messages sent as the user"). It is the core's (#16266): an extension's kb.day with
// sent.read (kb.extension_day) is marked whether or not the history import module is in the build and switched on.
// An installed import provider's kb.sent_markers reads the same marks, but only while that module's importer runs:
// without it the call is refused before the marks are read (assistant/knowledge/kb_provider.go).
package kbsent

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kb"
)

// Archive clocks have minute precision. Allow two minutes of send/collection clock
// skew on either side of that minute, without prefix or fuzzy text matching.
const kbSentSlack = 2 * time.Minute

type kbSentStore interface {
	SentAsUsersForArchive(context.Context, string, time.Time, time.Time) ([]connectorwire.SentAsUser, error)
}

type kbSentLine struct {
	message  *kb.DayMessage
	identity kb.MessageIdentity
	minute   time.Time
	body     string
	mine     bool
}

// DayStart is the start of the day that now is in, in now's zone.
type DayStart func(now time.Time) time.Time

func kbZone(zone *time.Location) *time.Location {
	if zone == nil {
		return time.UTC
	}
	return zone
}

// Day is the day p names, each of its lines marked as sent by the user when the store's ledger says so. st is the
// assistant's store: one without the ledger gives the day as it is, SentOrigin "unavailable". The ledger (the
// manager's Postgres) and the day files are both the core's, so the marks are too: computing them depends on neither
// the history import module nor an import provider (#16266).
func Day(ctx context.Context, st any, dayStart DayStart, e *kb.Engine, p assistantwire.KBDayParams) (assistantwire.KBDayResult, error) {
	if e == nil {
		return assistantwire.KBDayResult{Day: p.Day, Messages: []kb.DayMessage{}, SentOrigin: "unavailable"}, errors.New("knowledge base unavailable")
	}
	messages, prev, next, identity, err := e.DayWithIdentity(p.ID.String(), p.Day)
	out := assistantwire.KBDayResult{Day: p.Day, Messages: messages, Prev: prev, Next: next, SentOrigin: "unavailable"}
	if out.Messages == nil {
		out.Messages = []kb.DayMessage{}
	}
	if err != nil {
		return out, err
	}
	ledger, ok := st.(kbSentStore)
	if !ok || identity.Chat == nil {
		return out, nil
	}
	connector := identity.Chat.Connector
	if connector == "" {
		connector = identity.Chat.Source
	}
	if connector == "" {
		return out, nil
	}
	zone := kbZone(identity.Zone)
	identity.Zone = zone
	day, err := time.ParseInLocation("2006-01-02 15:04", p.Day+" 12:00", zone)
	if err != nil {
		return out, err
	}
	if dayStart == nil {
		dayStart = func(now time.Time) time.Time {
			local := now.In(zone)
			y, m, d := local.Date()
			return time.Date(y, m, d, 0, 0, 0, 0, zone)
		}
	}
	var lines []kbSentLine
	lines = append(lines, kbSentLines(messages, identity, p.Day)...)
	// Include adjacent days in ambiguity checks: one send near midnight must not
	// mark a line on each of two separately requested day pages.
	for _, d := range []time.Time{day.AddDate(0, 0, -1), day.AddDate(0, 0, 1)} {
		date := d.Format("2006-01-02")
		ms, _, _, ids, err := e.DayWithIdentity(p.ID.String(), date)
		if errors.Is(err, kb.ErrNotFound) {
			continue
		}
		if err != nil {
			return out, err
		}
		if ids.Zone == nil {
			ids.Zone = zone
		}
		lines = append(lines, kbSentLines(ms, ids, date)...)
	}
	rows, err := ledger.SentAsUsersForArchive(ctx, connector, dayStart(day).Add(-kbSentSlack), dayStart(day.AddDate(0, 0, 1)).Add(kbSentSlack))
	if err != nil {
		return out, err
	}
	kbMarkSent(lines, identity.Chat, rows)
	out.SentOrigin = "available"
	return out, nil
}

func kbSentLines(messages []kb.DayMessage, identity kb.DayIdentity, day string) []kbSentLine {
	zone := kbZone(identity.Zone)
	out := make([]kbSentLine, 0, len(messages))
	for i := range messages {
		m := &messages[i]
		if len(m.Text) < 7 {
			continue
		}
		at, err := time.ParseInLocation("2006-01-02 15:04", day+" "+m.Text[:5], zone)
		if err != nil || m.Text[5] != ' ' || at.In(zone).Format("2006-01-02 15:04") != day+" "+m.Text[:5] {
			continue
		}
		// Repeated DST wall-clock minutes do not identify one instant. Leave them
		// unmarked unless a receipt supplies its original absolute timestamp.
		sender, body, ok := strings.Cut(m.Text[6:], ": ")
		if !ok {
			continue
		}
		id, known := identity.Messages[m.N]
		mine := sender == "我" // i18n-ignore: the archive's canonical owner label
		if known {
			mine = id.Mine && !id.Ambiguous
		}
		bodyKey := kbSentText(body)
		var extras []time.Time
		if !id.At.IsZero() {
			at = id.At.Truncate(time.Minute)
		} else if extras = kbSentRepeatedInstants(at, zone); len(extras) > 0 {
			mine = false
			id.Ambiguous = true
		}
		out = append(out, kbSentLine{message: m, identity: id, minute: at, body: bodyKey, mine: mine})
		for _, shifted := range extras {
			out = append(out, kbSentLine{message: m, identity: kb.MessageIdentity{Ambiguous: true}, minute: shifted, body: bodyKey})
		}
	}
	return out
}

// Like echo matching, ignore whitespace changes; retain case, punctuation and the
// entire text. A clipped ledger prefix must never claim a longer human message.
func kbSentText(s string) string { return strings.Join(strings.Fields(s), "") }

func kbMarkSent(lines []kbSentLine, chat *kb.Chat, rows []connectorwire.SentAsUser) {
	byRef := map[string][]int{}
	byText := map[string][]int{}
	for i, l := range lines {
		if !l.mine && !l.identity.Ambiguous {
			continue
		}
		if l.identity.Ref != "" {
			byRef[l.identity.Ref] = append(byRef[l.identity.Ref], i)
		}
		if l.body != "" {
			byText[l.body] = append(byText[l.body], i)
		}
	}
	for _, ids := range byText {
		sort.Slice(ids, func(i, j int) bool { return lines[ids[i]].minute.Before(lines[ids[j]].minute) })
	}
	usedRows, usedLines := map[int]bool{}, map[int]bool{}
	match := func(candidates map[int][]int) {
		counts := map[int]int{}
		for _, ids := range candidates {
			for _, i := range ids {
				counts[i]++
			}
		}
		for r, ids := range candidates {
			if len(ids) != 1 || counts[ids[0]] != 1 || usedLines[ids[0]] || !lines[ids[0]].mine || lines[ids[0]].identity.Ambiguous {
				continue
			}
			i := ids[0]
			m := lines[i].message
			m.SentBy, m.SentLedgerID, m.RecalledAt = "assistant", rows[r].ID, rows[r].RecalledAt
			usedRows[r], usedLines[i] = true, true
		}
	}
	exact := map[int][]int{}
	for r, row := range rows {
		if !kbSentExactTarget(chat, row) {
			continue
		}
		if ref := kbSentRef(row); ref != "" {
			exact[r] = byRef[ref]
		}
	}
	match(exact)
	fallback := map[int][]int{}
	for r, row := range rows {
		if usedRows[r] || !kbSentTarget(chat, row) {
			continue
		}
		// A nonunique exact reference cannot become a content guess.
		if len(exact[r]) > 0 {
			continue
		}
		text := kbSentText(row.Text)
		ids := byText[text]
		start := sort.Search(len(ids), func(i int) bool { return lines[ids[i]].minute.Add(time.Minute + kbSentSlack).After(row.At) })
		for _, i := range ids[start:] {
			l := lines[i]
			if l.minute.Add(-kbSentSlack).After(row.At) {
				break
			}
			if l.identity.Ref != "" && row.MessageRef != "" && !usedLines[i] {
				continue
			}
			fallback[r] = append(fallback[r], i)
		}
	}
	match(fallback)
}

// Generic destinations must equal the archive source ID, without lossy ID or
// display-name conversions. Unknown target shapes deliberately do not match.
func kbSentTarget(chat *kb.Chat, row connectorwire.SentAsUser) bool {
	connector := chat.Connector
	if connector == "" {
		connector = chat.Source
	}
	if row.Connector != connector || chat.SourceID == "" {
		return false
	}
	var target map[string]json.RawMessage
	if json.Unmarshal(row.Target, &target) != nil {
		return false
	}
	for _, key := range []string{"chat", "thread", "channel", "conversation", "recipient", "to", "ref"} {
		var value string
		if json.Unmarshal(target[key], &value) != nil || value == "" {
			continue
		}
		if value == chat.SourceID {
			return true
		}
	}
	return false
}

func kbSentRef(row connectorwire.SentAsUser) string {
	if row.MessageRef == "" {
		return ""
	}
	if row.Connector == "github" {
		switch row.Action {
		case "github_comment":
			return "c" + row.MessageRef
		case "github_review":
			return "r" + row.MessageRef
		default:
			return ""
		}
	}
	return row.MessageRef
}

// Inspect both adjacent zone offsets, including half-hour DST rollbacks.
func kbSentRepeatedInstants(at time.Time, zone *time.Location) []time.Time {
	zone = kbZone(zone)
	local := at.In(zone)
	clock := local.Format("2006-01-02 15:04")
	start, end := local.ZoneBounds()
	_, offset := local.Zone()
	var extras []time.Time
	for _, edge := range []time.Time{start, end} {
		if edge.IsZero() {
			continue
		}
		for _, near := range []time.Time{edge.Add(-time.Second), edge} {
			_, other := near.In(zone).Zone()
			if other == offset {
				continue
			}
			shifted := at.Add(time.Duration(offset-other) * time.Second)
			if shifted.In(zone).Format("2006-01-02 15:04") != clock || shifted.Equal(at) {
				continue
			}
			dup := false
			for _, ex := range extras {
				if ex.Equal(shifted) {
					dup = true
					break
				}
			}
			if !dup {
				extras = append(extras, shifted)
			}
		}
	}
	return extras
}

func kbSentRepeatedMinute(at time.Time, zone *time.Location) bool {
	return len(kbSentRepeatedInstants(at, zone)) > 0
}

// These providers issue globally unique message IDs (GitHub's resource kind is
// included by kbSentRef). Other connectors must also establish the destination.
func kbSentExactTarget(chat *kb.Chat, row connectorwire.SentAsUser) bool {
	connector := chat.Connector
	if connector == "" {
		connector = chat.Source
	}
	if connector != row.Connector {
		return false
	}
	switch connector {
	case "lark", "github":
		return chat.Source == connector || kbSentTarget(chat, row)
	default:
		return kbSentTarget(chat, row)
	}
}
