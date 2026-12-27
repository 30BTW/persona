package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

var errWarrantyLead = errors.New("a selected review date would be before the reference date, reduce the lead time")

type warrantyExport struct {
	Events   int    `json:"events"`
	Lead     int    `json:"lead_days"`
	Language string `json:"language"`
	Names    bool   `json:"include_names"`
	Calendar string `json:"icalendar"`
}

// Fold at UTF-8 boundaries. The initial space of each continuation line
// counts toward the RFC 5545 limit of 75 octets.
func warrantyLine(b *strings.Builder, s string) {
	width := 0
	for _, r := range s {
		size := len(string(r))
		if width+size > 75 {
			b.WriteString("\r\n ")
			width = 1
		}
		b.WriteRune(r)
		width += size
	}
	b.WriteString("\r\n")
}

func warrantyText(value string) string {
	return strings.NewReplacer("\\", "\\\\", ";", "\\;", ",", "\\,", "\r\n", "\\n", "\r", "\\n", "\n", "\\n").Replace(value)
}

// Emit all-day, transparent events. A DATE start without a duration or
// end describes exactly one calendar day, even across an offset change.
// No alarm, attendee, network reference or scheduling request is added.
func warrantyCalendar(r warrantyReport, q warrantyRequest, now time.Time) (warrantyExport, error) {
	type event struct {
		day          time.Time
		number       int
		uid, summary string
	}
	var events []event
	label := warrantyLabels[q.Language]
	ref, _ := warrantyDate(q.AsOf)
	for _, number := range q.Rows {
		row := r.Rows[number-1]
		day, valid := warrantyDate(row.Expires)
		if !valid || !row.Exportable {
			return warrantyExport{}, errWarrantySelection
		}
		reminder := day.AddDate(0, 0, -q.Lead)
		if reminder.Before(ref) {
			return warrantyExport{}, errWarrantyLead
		}
		title := fmt.Sprintf(label.item, number)
		if q.Names && row.Name != "" {
			title = row.Name
		}
		// The same entity keeps one identity across reordered reviews.
		// Raw inventory IDs and instance addresses stay out of the file.
		key := sha256.Sum256([]byte("homebox-warranty-v1/" + q.IDs[number-1]))
		events = append(events, event{
			day: reminder, number: number, uid: hex.EncodeToString(key[:16]) + "@persona.invalid",
			summary: label.review + " · " + title + " · " + row.Expires,
		})
	}
	slices.SortFunc(events, func(a, b event) int { return cmp.Or(a.day.Compare(b.day), cmp.Compare(a.number, b.number)) })
	var b strings.Builder
	line := func(value string) { warrantyLine(&b, value) }
	line("BEGIN:VCALENDAR")
	line("VERSION:2.0")
	line("PRODID:-//Persona//Homebox Warranty Review//EN")
	stamp := now.UTC().Format("20060102T150405Z")
	for _, e := range events {
		line("BEGIN:VEVENT")
		line("UID:" + e.uid)
		line("DTSTAMP:" + stamp)
		line("DTSTART;VALUE=DATE:" + e.day.Format("20060102"))
		line("TRANSP:TRANSPARENT")
		line("CLASS:PRIVATE")
		line("SUMMARY:" + warrantyText(e.summary))
		line("END:VEVENT")
	}
	line("END:VCALENDAR")
	return warrantyExport{Events: len(events), Lead: q.Lead, Names: q.Names, Language: q.Language, Calendar: b.String()}, nil
}
