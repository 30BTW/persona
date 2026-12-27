package main

import (
	"strings"
	"time"
	"unicode/utf8"
)

// RFC 5545 folds physical lines at 75 octets. A continuation starts with
// a space. Keep every Unicode code point intact across the fold.
func writeLine(out *strings.Builder, text string) {
	width := 0
	for _, r := range text {
		n := utf8.RuneLen(r)
		if width+n > 75 {
			out.WriteString("\r\n ")
			width = 1
		}
		out.WriteRune(r)
		width += n
	}
	out.WriteString("\r\n")
}

// This is local calendar text for one explicit choice. No organizer,
// attendee, availability rule, address, alarm or external link is added.
func calendar(choice option, title string, now time.Time) string {
	escape := strings.NewReplacer("\\", "\\\\", ",", "\\,", ";", "\\;", "\r\n", "\\n", "\r", "\\n", "\n", "\\n")
	stamp := func(t time.Time) string { return t.UTC().Format("20060102T150405Z") }
	var out strings.Builder
	for _, line := range []string{
		"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//Persona//Meeting Times//EN",
		"BEGIN:VEVENT", "UID:" + choice.Preview[:32] + "@persona.invalid",
		"DTSTAMP:" + stamp(now), "DTSTART:" + stamp(choice.Start), "DTEND:" + stamp(choice.End),
		"CLASS:PRIVATE", "SUMMARY:" + escape.Replace(title), "END:VEVENT", "END:VCALENDAR",
	} {
		writeLine(&out, line)
	}
	return out.String()
}
