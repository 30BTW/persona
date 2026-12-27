package main

import (
	"context"
	"strings"
	"unicode/utf8"
)

type busyProperty struct {
	key, value string
	params     map[string]string
}

func propertyToken(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if r != '-' && !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// Delimiters inside quoted parameter values do not end the header.
// Property values are never interpreted as file names or network URLs.
func parseBusyProperty(line string) (busyProperty, error) {
	var p busyProperty
	quoted := false
	begin := 0
	for i, c := range line {
		if c == '"' {
			quoted = !quoted
			continue
		}
		if quoted || c != ':' && c != ';' {
			continue
		}
		part := line[begin:i]
		if begin == 0 {
			if !propertyToken(part) {
				return p, errBusyFormat
			}
			p.key = strings.ToUpper(part)
		} else {
			name, val, ok := strings.Cut(part, "=")
			name = strings.ToUpper(name)
			if !ok || !propertyToken(name) || val == "" || len(p.params) >= 32 {
				return p, errBusyFormat
			}
			if p.params == nil {
				p.params = map[string]string{}
			}
			if _, exists := p.params[name]; exists {
				return p, errBusyFormat
			}
			if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
				val = val[1 : len(val)-1]
			}
			if val == "" {
				return p, errBusyFormat
			}
			p.params[name] = val
		}
		if c == ':' {
			p.value = line[i+1:]
			return p, nil
		}
		begin = i + 1
	}
	return p, errBusyFormat
}

func calendarLines(ctx context.Context, text string, read func(busyProperty) error) error {
	const maxLineBytes = 8192
	if !utf8.ValidString(text) || strings.ContainsAny(text, "\x00\uFFFD") {
		return errBusyFormat
	}
	var line strings.Builder
	flush := func() error {
		if line.Len() == 0 {
			return nil
		}
		p, err := parseBusyProperty(line.String())
		line.Reset()
		if err != nil {
			return err
		}
		return read(p)
	}
	count := 0
	for physical := range strings.SplitSeq(strings.TrimPrefix(text, "\uFEFF"), "\n") {
		count++
		if count > 4096 {
			return errBusyLimit
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		physical = strings.TrimSuffix(physical, "\r")
		if strings.IndexFunc(physical, func(r rune) bool { return r < 32 && r != '\t' || r == 127 }) >= 0 {
			return errBusyFormat
		}
		if strings.HasPrefix(physical, " ") || strings.HasPrefix(physical, "\t") {
			if line.Len() == 0 {
				return errBusyFormat
			}
			physical = physical[1:]
		} else if err := flush(); err != nil {
			return err
		}
		if line.Len()+len(physical) > maxLineBytes {
			return errBusyLimit
		}
		line.WriteString(physical)
	}
	return flush()
}

type busyComponent struct {
	fields  map[string]busyProperty
	periods []busyProperty
}

func (c *busyComponent) accept(p busyProperty) error {
	switch p.key {
	case "RRULE", "RDATE", "EXDATE", "EXRULE", "RECURRENCE-ID":
		return errBusySeries
	case "FREEBUSY":
		c.periods = append(c.periods, p)
	case "UID", "DTSTART", "DTEND", "DURATION", "STATUS", "TRANSP":
		if _, duplicate := c.fields[p.key]; duplicate || p.value == "" {
			return errBusyFormat
		}
		c.fields[p.key] = p
	case "METHOD", "VERSION":
		return errBusyFormat
	}
	return nil
}

func (r *busyReader) calendar(ctx context.Context, source string) error {
	var stack []string
	var version, method string
	var part busyComponent
	closed := false
	seen := map[string]bool{}
	components := 0
	err := calendarLines(ctx, source, func(p busyProperty) error {
		if closed {
			return errBusyFormat
		}
		parent := ""
		if len(stack) > 0 {
			parent = stack[len(stack)-1]
		}
		if p.key == "BEGIN" || p.key == "END" {
			if len(p.params) != 0 || !propertyToken(p.value) {
				return errBusyFormat
			}
			kind := strings.ToUpper(p.value)
			if p.key == "BEGIN" {
				switch kind {
				case "VCALENDAR":
					if parent != "" {
						return errBusyFormat
					}
				case "VEVENT", "VFREEBUSY":
					if parent != "VCALENDAR" {
						return errBusyFormat
					}
					components++
					if components > maxBusyComponents {
						return errBusyLimit
					}
					part = busyComponent{fields: map[string]busyProperty{}}
				case "VTIMEZONE":
					if parent != "VCALENDAR" {
						return errBusyFormat
					}
				case "STANDARD", "DAYLIGHT":
					if parent != "VTIMEZONE" {
						return errBusyFormat
					}
				case "VALARM":
					if parent != "VEVENT" {
						return errBusyFormat
					}
				default:
					return errBusyFormat
				}
				stack = append(stack, kind)
				return nil
			}
			if kind != parent {
				return errBusyFormat
			}
			stack = stack[:len(stack)-1]
			switch kind {
			case "VCALENDAR":
				closed = true
			case "VEVENT", "VFREEBUSY":
				if uid := part.fields["UID"].value; uid != "" {
					if seen[uid] {
						return errBusySeries
					}
					seen[uid] = true
				}
				if kind == "VEVENT" {
					return r.event(part)
				}
				return r.freeBusy(part)
			}
			return nil
		}
		switch parent {
		case "":
			return errBusyFormat
		case "VCALENDAR":
			switch p.key {
			case "VERSION":
				if version != "" || len(p.params) > 0 || p.value != "2.0" {
					return errBusyFormat
				}
				version = p.value
			case "METHOD":
				if method != "" || len(p.params) > 0 || p.value == "" {
					return errBusyFormat
				}
				method = strings.ToUpper(p.value)
			case "DTSTART", "DTEND", "DURATION", "RRULE", "FREEBUSY":
				return errBusyFormat
			}
		case "VEVENT", "VFREEBUSY":
			return part.accept(p)
			// Alarms and embedded zone definitions have no execution path.
			// Named event times use the installed IANA database exclusively.
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !closed || len(stack) != 0 || version != "2.0" || components == 0 ||
		method != "" && method != "PUBLISH" && !(method == "REPLY" && r.result.Events == 0) {
		return errBusyFormat
	}
	return nil
}
