package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
	_ "time/tzdata"
	"unicode"
	"unicode/utf8"
)

const (
	findTool       = "meetingtimes_find"
	checkTool      = "meetingtimes_check"
	calendarTool   = "meetingtimes_calendar"
	maxArguments   = 48 << 10
	maxPeople      = 8
	maxBusyPeriods = 16
	maxDates       = 14
	maxMinutes     = 240
	maxChoices     = 5
	marginLimit    = 120
)

var (
	errInput     = errors.New("input")
	errZone      = errors.New("zone")
	errWindow    = errors.New("window")
	errInstant   = errors.New("instant")
	errSelection = errors.New("selection")
	errScope     = errors.New("scope")
	zonePattern  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+-]*(/[A-Za-z0-9_+-]+)+$`)
)

// The first participant supplies the organizer's grid and calendar dates.
// A label is optional. The planner never needs a name or contact address.
type request struct {
	People  []participant `json:"participants"`
	Minutes int           `json:"duration_minutes,omitempty"`
	From    string        `json:"from,omitempty"`
	Days    int           `json:"days,omitempty"`
	Step    int           `json:"step_minutes,omitempty"`
	Limit   int           `json:"limit,omitempty"`
	Start   string        `json:"start,omitempty"`
	Preview string        `json:"preview,omitempty"`
	Title   string        `json:"title,omitempty"`
}

type participant struct {
	Zone    string       `json:"zone"`
	Label   string       `json:"label,omitempty"`
	Hours   []window     `json:"hours,omitempty"`
	DaysOff []string     `json:"days_off,omitempty"`
	Busy    []busyPeriod `json:"busy,omitempty"`
}

type window struct {
	Start    string `json:"start"`
	End      string `json:"end"`
	Weekdays []int  `json:"weekdays,omitempty"`
}

type busyPeriod struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

// Check the full key sequence before normal decoding. Repeated properties,
// nulls and case aliases can otherwise reverse an availability constraint.
func shape(d *json.Decoder, depth int) (map[string]bool, error) {
	if depth > 8 {
		return nil, errInput
	}
	token, err := d.Token()
	if err != nil || token == nil {
		return nil, errInput
	}
	switch token {
	case json.Delim('{'):
		keys := map[string]bool{}
		for d.More() {
			name, err := d.Token()
			key, ok := name.(string)
			if err != nil || !ok || key == "" || len(key) > 32 || keys[key] || len(keys) >= 10 {
				return nil, errInput
			}
			for _, c := range key {
				if c != '_' && (c < 'a' || c > 'z') {
					return nil, errInput
				}
			}
			keys[key] = true
			if _, err := shape(d, depth+1); err != nil {
				return nil, err
			}
		}
		if end, err := d.Token(); err != nil || end != json.Delim('}') {
			return nil, errInput
		}
		return keys, nil
	case json.Delim('['):
		n := 0
		for d.More() {
			n++
			if n > 28 {
				return nil, errInput
			}
			if _, err := shape(d, depth+1); err != nil {
				return nil, err
			}
		}
		if end, err := d.Token(); err != nil || end != json.Delim(']') {
			return nil, errInput
		}
	}
	return nil, nil
}

func decodeInput(raw []byte, target any) (map[string]bool, error) {
	return decodeBoundedInput(raw, target, maxArguments)
}

func decodeBoundedInput(raw []byte, target any, limit int) (map[string]bool, error) {
	if len(raw) == 0 || len(raw) > limit || !utf8.Valid(raw) {
		return nil, errInput
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	fields, err := shape(decoder, 0)
	if err != nil || fields == nil {
		return nil, errInput
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errInput
	}
	decoder = json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(target) != nil {
		return nil, errInput
	}
	return fields, nil
}

func parseRequest(tool string, raw []byte) (request, error) {
	q := request{Minutes: 30, Days: 7, Step: 30, Limit: 3}
	fields, err := decodeInput(raw, &q)
	if err != nil || len(q.People) < 2 || len(q.People) > maxPeople || q.Minutes < 1 || q.Minutes > maxMinutes {
		return request{}, errInput
	}
	switch tool {
	case findTool:
		if _, ok := civil(q.From); !ok || fields["start"] || fields["title"] || fields["preview"] ||
			q.Days < 1 || q.Days > maxDates || q.Limit < 1 || q.Limit > maxChoices || (q.Step != 15 && q.Step != 30 && q.Step != 60) {
			return request{}, errInput
		}
	case checkTool, calendarTool:
		if fields["from"] || fields["days"] || fields["limit"] || fields["step_minutes"] {
			return request{}, errInput
		}
		if _, ok := parseInstant(q.Start); !ok {
			return request{}, errInstant
		}
		if tool == calendarTool {
			if len(q.Preview) != 64 || !labelOK(q.Title, 100) || q.Title == "" {
				return request{}, errSelection
			}
		} else if fields["preview"] || fields["title"] {
			return request{}, errInput
		}
	default:
		return request{}, errInput
	}
	return q, nil
}

func labelOK(text string, limit int) bool {
	return strings.TrimSpace(text) == text && utf8.RuneCountInString(text) <= limit && strings.IndexFunc(text, func(r rune) bool {
		return r == utf8.RuneError || unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
	}) < 0
}

// UTC here is a container for a civil date only. Adding 24 elapsed hours
// to a local midnight can land on a different calendar date than intended.
func civil(s string) (time.Time, bool) {
	d, err := time.Parse(time.DateOnly, s)
	return d, err == nil && d.Year() > 0 && d.Year() < 9999 && d.Format(time.DateOnly) == s
}

func dayKey(t time.Time) int {
	y, m, d := t.Date()
	return y*10000 + int(m)*100 + d
}

func parseInstant(s string) (time.Time, bool) {
	at, err := time.Parse(time.RFC3339, s)
	if err != nil || at.Year() < 1 || at.Year() >= 9999 || at.Second() != 0 || at.Nanosecond() != 0 ||
		(at.Format(time.RFC3339) != s && at.Format("2006-01-02T15:04:05-07:00") != s) {
		return time.Time{}, false
	}
	_, offset := at.Zone()
	return at.UTC(), offset >= -14*3600 && offset <= 14*3600 && at.UTC().Year() > 0 && at.UTC().Year() < 9999
}

func clockValue(s string, allowMidnight bool) (int, bool) {
	if allowMidnight && s == "24:00" {
		return 1440, true
	}
	at, err := time.Parse("15:04", s)
	return at.Hour()*60 + at.Minute(), err == nil && len(s) == 5
}

type interval struct{ start, end int64 }
type shift struct {
	start, end int
	days       [7]bool
}
type schedule struct {
	zone   *time.Location
	label  string
	shifts []shift
	off    map[int]bool
	busy   []interval
}

// Materialize implicit windows before comparing schedules. Keep explicit
// empty arrays distinguishable from omitted values until validation.
func effectiveHours(hours []window) []window {
	if hours == nil {
		hours = []window{{Start: "09:00", End: "17:00"}}
	} else {
		hours = slices.Clone(hours)
	}
	for i := range hours {
		if hours[i].Weekdays == nil {
			hours[i].Weekdays = []int{1, 2, 3, 4, 5}
		}
	}
	return hours
}

func namedZone(name string) (*time.Location, error) {
	if len(name) > 96 || name != "UTC" && !zonePattern.MatchString(name) || strings.HasPrefix(name, "right/") || strings.HasPrefix(name, "posix/") {
		return nil, errZone
	}
	zone, err := time.LoadLocation(name)
	if err != nil {
		return nil, errZone
	}
	return zone, nil
}

func compile(p participant) (schedule, error) {
	var none schedule
	zone, err := namedZone(p.Zone)
	if err != nil {
		return none, err
	}
	if !labelOK(p.Label, 32) || len(p.Busy) > maxBusyPeriods || len(p.DaysOff) > 28 {
		return none, errInput
	}
	result := schedule{zone: zone, label: p.Label, off: map[int]bool{}}
	p.Hours = effectiveHours(p.Hours)
	if len(p.Hours) == 0 || len(p.Hours) > 4 {
		return none, errWindow
	}
	for _, w := range p.Hours {
		start, a := clockValue(w.Start, false)
		end, b := clockValue(w.End, true)
		if !a || !b || start == end {
			return none, errWindow
		}
		sh := shift{start: start, end: end}
		if len(w.Weekdays) == 0 || len(w.Weekdays) > 7 {
			return none, errWindow
		}
		for _, day := range w.Weekdays {
			if day < 1 || day > 7 || sh.days[day%7] {
				return none, errWindow
			}
			sh.days[day%7] = true
		}
		result.shifts = append(result.shifts, sh)
	}
	for _, s := range p.DaysOff {
		date, ok := civil(s)
		if !ok || result.off[dayKey(date)] {
			return none, errWindow
		}
		result.off[dayKey(date)] = true
	}
	for _, b := range p.Busy {
		start, ok := parseInstant(b.Start)
		end, valid := parseInstant(b.End)
		if !ok || !valid || !end.After(start) {
			return none, errInstant
		}
		result.busy = append(result.busy, interval{start.Unix(), end.Unix()})
	}
	return result, nil
}
