package briefing

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func mustLoadZone(test *testing.T, name string) *time.Location {
	test.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		test.Fatalf("load zone %s: %v", name, err)
	}
	return loc
}

func TestPrepareTwelveHourWindowAcrossZonesAndDST(test *testing.T) {
	zones := []*time.Location{
		time.UTC,
		time.FixedZone("UTC+8", 8*3600),
		time.FixedZone("UTC-5", -5*3600),
		time.FixedZone("UTC+5:30", 5*3600+1800),
		time.FixedZone("UTC+14", 14*3600),
		time.FixedZone("UTC-11", -11*3600),
		mustLoadZone(test, "America/New_York"),
		mustLoadZone(test, "Europe/Berlin"),
		mustLoadZone(test, "Australia/Sydney"),
	}

	instants := []time.Time{
		time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 3, 8, 10, 0, 0, 0, time.FixedZone("EDT", -4*3600)),  // after US spring forward
		time.Date(2026, 3, 29, 10, 0, 0, 0, time.FixedZone("CEST", 2*3600)), // after EU spring forward
		time.Date(2026, 4, 5, 10, 0, 0, 0, time.FixedZone("AEST", 10*3600)), // after AU fall back
		time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC),
		time.Date(2026, 10, 4, 12, 0, 0, 0, time.FixedZone("AEDT", 11*3600)), // after AU spring forward
		time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC),
		time.Date(2026, 11, 1, 10, 0, 0, 0, time.FixedZone("EST", -5*3600)), // after US fall back
		time.Date(2026, 12, 31, 23, 59, 59, 999999999, time.UTC),
		time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2028, 2, 29, 12, 0, 0, 0, time.UTC), // leap day
	}

	seenLocalClockShift := 0
	for _, at := range instants {
		for _, loc := range zones {
			local := at.In(loc)
			windowStart := local.Add(-12 * time.Hour)
			// A DST transition inside the window changes the wall-clock hour difference.
			if (local.Hour()-windowStart.Hour()+24)%24 != 12 {
				seenLocalClockShift++
			}
			exact := windowStart
			for _, disabledLoc := range zones {
				boundary := exact.In(disabledLoc)
				if prepare(snapshot{At: local, DisabledAt: &boundary}).Quiet {
					test.Fatalf("at=%v loc=%s disable at exact -12h in %s should not be quiet", at, loc, disabledLoc)
				}
				before := exact.Add(-time.Nanosecond).In(disabledLoc)
				if !prepare(snapshot{At: local, DisabledAt: &before}).Quiet {
					test.Fatalf("at=%v loc=%s disable 1ns before -12h in %s should be quiet", at, loc, disabledLoc)
				}
				after := exact.Add(time.Nanosecond).In(disabledLoc)
				if prepare(snapshot{At: local, DisabledAt: &after}).Quiet {
					test.Fatalf("at=%v loc=%s disable 1ns after -12h in %s should not be quiet", at, loc, disabledLoc)
				}
			}
			future := local.Add(time.Hour)
			if prepare(snapshot{At: local, DisabledAt: &future}).Quiet {
				test.Fatalf("at=%v loc=%s future disable should not be quiet", at, loc)
			}
			stale := windowStart.Add(-time.Hour)
			if !prepare(snapshot{At: local, DisabledAt: &stale}).Quiet {
				test.Fatalf("at=%v loc=%s stale disable should be quiet", at, loc)
			}
		}
	}
	if seenLocalClockShift == 0 {
		test.Fatal("anti-vacuity: no instant crossed a DST wall-clock shift")
	}

	// A wrong wall-clock subtraction across the fall-back night lands an hour before the true boundary.
	ny := mustLoadZone(test, "America/New_York")
	at := time.Date(2026, 11, 1, 10, 0, 0, 0, ny) // EST, after the 02:00 fall back
	start := at.Add(-12 * time.Hour)
	if start.In(ny).Hour() == at.Hour()-12 {
		test.Fatalf("expected DST wall-clock shift: at=%v start=%v", at, start.In(ny))
	}
	wallClock := time.Date(at.Year(), at.Month(), at.Day(), at.Hour()-12, at.Minute(), at.Second(), at.Nanosecond(), ny)
	if wallClock.Equal(start) || !wallClock.Before(start) {
		test.Fatalf("wall-clock boundary %v should be before true boundary %v", wallClock, start)
	}
	if !prepare(snapshot{At: at, DisabledAt: &wallClock}).Quiet {
		test.Fatal("wall-clock boundary is more than 12 real hours old and must be quiet")
	}
	if prepare(snapshot{At: at, DisabledAt: &start}).Quiet {
		test.Fatal("true 12h boundary must count as recent")
	}
}

func TestPrepareQuietSignalMatrix(test *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	base := snapshot{At: at}
	basePlan := prepare(base)
	if !basePlan.Quiet || !basePlan.Checkpoint || basePlan.FallbackOnly || !slices.Equal(basePlan.Summary, []string{"none"}) ||
		basePlan.WaitingRows != 0 || basePlan.AcceptRows != 0 {
		test.Fatalf("base plan = %+v", basePlan)
	}

	countFields := []struct {
		name   string
		mutate func(*snapshot, int)
	}{
		{"waiting", func(s *snapshot, v int) { s.Waiting = v }},
		{"failed", func(s *snapshot, v int) { s.Failed = v }},
		{"done", func(s *snapshot, v int) { s.Done = v }},
		{"accept", func(s *snapshot, v int) { s.Accept = v }},
		{"later", func(s *snapshot, v int) { s.Later = v }},
		{"topics", func(s *snapshot, v int) { s.Topics = v }},
		{"progress", func(s *snapshot, v int) { s.Progress = v }},
		{"decisions", func(s *snapshot, v int) { s.Decisions = v }},
		{"followups", func(s *snapshot, v int) { s.Followups = v }},
		{"changes", func(s *snapshot, v int) { s.Changes = v }},
		{"captures", func(s *snapshot, v int) { s.Captures = v }},
		{"suggestions", func(s *snapshot, v int) { s.Suggestions = v }},
		{"contributions", func(s *snapshot, v int) { s.Contributions = v }},
	}
	summarySections := map[string]bool{"waiting": true, "failed": true, "done": true, "accept": true, "later": true, "topics": true}
	for _, field := range countFields {
		for _, value := range []int{1, 2, 29, 30, 31, 100} {
			facts := base
			field.mutate(&facts, value)
			got := prepare(facts)
			if got.Quiet || !got.Checkpoint || got.FallbackOnly {
				test.Fatalf("%s=%d plan flags = %+v", field.name, value, got)
			}
			wantSummary := []string{"none"}
			if summarySections[field.name] {
				wantSummary = []string{field.name}
			}
			if !slices.Equal(got.Summary, wantSummary) {
				test.Fatalf("%s=%d summary = %v, want %v", field.name, value, got.Summary, wantSummary)
			}
		}
		for _, value := range []int{0, -1, -7} {
			facts := base
			field.mutate(&facts, value)
			got := prepare(facts)
			if !got.Quiet || !slices.Equal(got.Summary, []string{"none"}) || got.WaitingRows != 0 || got.AcceptRows != 0 {
				test.Fatalf("%s=%d should stay quiet: %+v", field.name, value, got)
			}
		}
	}

	boolFields := []struct {
		name   string
		mutate func(*snapshot)
	}{
		{"incomplete", func(s *snapshot) { s.Incomplete = true }},
		{"truncated", func(s *snapshot) { s.Truncated = true }},
		{"report", func(s *snapshot) { s.Report = true }},
		{"waiting_unknown", func(s *snapshot) { s.WaitingUnknown = true }},
		{"undated_disable", func(s *snapshot) { s.UndatedDisable = true }},
		{"day", func(s *snapshot) { s.Day = true }},
		{"activity", func(s *snapshot) { s.Activity = true }},
		{"confirmations", func(s *snapshot) { s.Confirmations = true }},
		{"leader_update", func(s *snapshot) { s.LeaderUpdate = true }},
		{"direction_update", func(s *snapshot) { s.DirectionUpdate = true }},
	}
	for _, field := range boolFields {
		facts := base
		field.mutate(&facts)
		got := prepare(facts)
		if got.Quiet {
			test.Fatalf("%s should not be quiet: %+v", field.name, got)
		}
		switch field.name {
		case "incomplete":
			if !got.Checkpoint || got.FallbackOnly || !slices.Equal(got.Summary, []string{"incomplete"}) {
				test.Fatalf("incomplete plan = %+v", got)
			}
		case "truncated":
			if got.Checkpoint || got.FallbackOnly || !slices.Equal(got.Summary, []string{"incomplete"}) {
				test.Fatalf("truncated plan = %+v", got)
			}
		case "report":
			if got.Checkpoint || !got.FallbackOnly || !slices.Equal(got.Summary, []string{"none"}) {
				test.Fatalf("report plan = %+v", got)
			}
		case "waiting_unknown":
			if !got.Checkpoint || got.FallbackOnly || !slices.Equal(got.Summary, []string{"waiting_unknown"}) {
				test.Fatalf("waiting_unknown plan = %+v", got)
			}
		default:
			if !got.Checkpoint || got.FallbackOnly || !slices.Equal(got.Summary, []string{"none"}) {
				test.Fatalf("%s plan = %+v", field.name, got)
			}
		}
	}

	// WaitingUnknown suppresses the waiting section but keeps other sections.
	facts := base
	facts.WaitingUnknown = true
	facts.Waiting = 9
	facts.Failed = 2
	if got := prepare(facts); !slices.Equal(got.Summary, []string{"failed"}) || got.Quiet {
		test.Fatalf("waiting_unknown with other sections = %+v", got)
	}

	// DisabledAt window edges and zero-value defense.
	exact := at.Add(-12 * time.Hour)
	before := exact.Add(-time.Nanosecond)
	after := exact.Add(time.Nanosecond)
	zero := time.Time{}
	for _, tc := range []struct {
		name string
		at   *time.Time
		want bool
	}{
		{"nil", nil, true},
		{"zero", &zero, true},
		{"stale", &before, true},
		{"exact", &exact, false},
		{"inside", &after, false},
		{"future", ptrTime(at.Add(time.Hour)), false},
	} {
		facts := snapshot{At: at, DisabledAt: tc.at}
		if got := prepare(facts); got.Quiet != tc.want {
			test.Fatalf("disabledAt %s: quiet=%t want %t (%+v)", tc.name, got.Quiet, tc.want, got)
		}
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

func TestPrepareSummaryOrderAndRowCaps(test *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	canonical := []string{"waiting", "failed", "done", "accept", "later", "topics", "incomplete"}
	lengths := map[int]int{}
	for mask := range 1 << len(canonical) {
		facts := snapshot{At: at}
		var want []string
		for bit, section := range canonical {
			if mask&(1<<bit) == 0 {
				continue
			}
			want = append(want, section)
			switch section {
			case "waiting":
				facts.Waiting = 1
			case "failed":
				facts.Failed = 1
			case "done":
				facts.Done = 1
			case "accept":
				facts.Accept = 1
			case "later":
				facts.Later = 1
			case "topics":
				facts.Topics = 1
			case "incomplete":
				facts.Incomplete = true
			}
		}
		got := prepare(facts)
		if len(want) == 0 {
			want = []string{"none"}
		}
		if !slices.Equal(got.Summary, want) {
			test.Fatalf("mask %07b summary = %v, want %v", mask, got.Summary, want)
		}
		if len(want) > 1 && got.Quiet {
			test.Fatalf("mask %07b should not be quiet: %+v", mask, got)
		}
		lengths[len(got.Summary)]++
	}
	if lengths[7] == 0 || lengths[1] == 0 || lengths[6] == 0 {
		test.Fatalf("anti-vacuity: summary lengths %v", lengths)
	}

	maxInt := int(^uint(0) >> 1)
	for _, tc := range []struct {
		name            string
		waiting, accept int
		wantWaiting     int
		wantAccept      int
		wantWaitingSec  bool
		wantAcceptSec   bool
	}{
		{"negative", -5, -9, 0, 0, false, false},
		{"zero", 0, 0, 0, 0, false, false},
		{"one", 1, 1, 1, 1, true, true},
		{"below_cap", 29, 29, 29, 29, true, true},
		{"at_cap", 30, 30, 30, 30, true, true},
		{"above_cap", 31, 31, 30, 30, true, true},
		{"large", 100, 32, 30, 30, true, true},
		{"max_int", maxInt, maxInt, 30, 30, true, true},
	} {
		got := prepare(snapshot{At: at, Waiting: tc.waiting, Accept: tc.accept})
		if got.WaitingRows != tc.wantWaiting || got.AcceptRows != tc.wantAccept {
			test.Fatalf("%s rows = (%d, %d), want (%d, %d)", tc.name, got.WaitingRows, got.AcceptRows, tc.wantWaiting, tc.wantAccept)
		}
		if slices.Contains(got.Summary, "waiting") != tc.wantWaitingSec || slices.Contains(got.Summary, "accept") != tc.wantAcceptSec {
			test.Fatalf("%s summary = %v", tc.name, got.Summary)
		}
	}
}

func TestDecodeSnapshotStrictBoundaries(test *testing.T) {
	const baseAt = `"At":"2026-12-01T00:00:00Z"`
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	// Escaped key names decode to their canonical names.
	escaped, err := decodeSnapshot(strings.NewReader("{\"\\u0041t\":\"2026-12-01T00:00:00Z\",\"\\u0057aiting\":7}"))
	if err != nil || !escaped.At.Equal(at) || escaped.Waiting != 7 {
		test.Fatalf("escaped keys = %+v, %v", escaped, err)
	}
	// Whitespace around keys, values, and the object is accepted.
	spaced := " \n\t{ \"At\" : \"2026-12-01T00:00:00Z\" , \"Waiting\" : 0 , \"DisabledAt\" : null } \r\n"
	if decoded, err := decodeSnapshot(strings.NewReader(spaced)); err != nil || !decoded.At.Equal(at) || decoded.Waiting != 0 || decoded.DisabledAt != nil {
		test.Fatalf("spaced snapshot = %+v, %v", decoded, err)
	}
	// Offsets and fractional seconds preserve the instant.
	offset, err := decodeSnapshot(strings.NewReader(`{"At":"2026-12-01T08:00:00.123456789+08:00","DisabledAt":"2026-11-30T19:00:00.5-05:00"}`))
	if err != nil || !offset.At.Equal(at.Add(123456789)) || offset.DisabledAt == nil || !offset.DisabledAt.Equal(time.Date(2026, 12, 1, 0, 0, 0, 500000000, time.UTC)) {
		test.Fatalf("offset snapshot = %+v, %v", offset, err)
	}

	maxInt := int(^uint(0) >> 1)
	maxPayload := fmt.Sprintf(`{"At":"2026-12-01T00:00:00Z","Waiting":%d,"Accept":%d}`, maxInt, maxInt)
	decoded, err := decodeSnapshot(strings.NewReader(maxPayload))
	if err != nil {
		test.Fatalf("max int snapshot rejected: %v", err)
	}
	if plan := prepare(decoded); plan.WaitingRows != 30 || plan.AcceptRows != 30 || !slices.Equal(plan.Summary, []string{"waiting", "accept"}) {
		test.Fatalf("max int plan = %+v", plan)
	}
	if _, err := decodeSnapshot(strings.NewReader(fmt.Sprintf(`{%s,"Waiting":%d0}`, baseAt, maxInt))); err == nil {
		test.Fatal("overflowing integer was accepted")
	}

	rejected := []struct {
		name string
		body string
	}{
		{"empty_object", `{}`},
		{"escaped_duplicate_at", "{\"At\":\"2026-12-01T00:00:00Z\",\"\\u0041t\":\"2026-12-01T00:00:00Z\"}"},
		{"duplicate_waiting_escaped", "{" + baseAt + ",\"Waiting\":1,\"\\u0057aiting\":2}"},
		{"unknown_empty_key", `{` + baseAt + `,"":1}`},
		{"unknown_key", `{` + baseAt + `,"Title":"private"}`},
		{"case_folded_key", `{` + baseAt + `,"waiting":1}`},
		{"upper_key", `{` + baseAt + `,"WAITING":1}`},
		{"at_lowercase_z", `{"At":"2026-12-01T00:00:00z"}`},
		{"at_lowercase_t", `{"At":"2026-12-01t00:00:00Z"}`},
		{"at_date_only", `{"At":"2026-12-01"}`},
		{"at_unquoted", `{"At":20261201}`},
		{"at_null", `{"At":null}`},
		{"at_array", `{"At":["2026-12-01T00:00:00Z"]}`},
		{"disabled_at_zero", `{` + baseAt + `,"DisabledAt":"0001-01-01T00:00:00Z"}`},
		{"disabled_at_string_null", `{` + baseAt + `,"DisabledAt":"null"}`},
		{"disabled_at_number", `{` + baseAt + `,"DisabledAt":123}`},
		{"disabled_at_object", `{` + baseAt + `,"DisabledAt":{}}`},
		{"disabled_at_bad_offset", `{` + baseAt + `,"DisabledAt":"2026-12-01T00:00:00+25:00"}`},
		{"waiting_float_negative_zero", `{` + baseAt + `,"Waiting":-0.0}`},
		{"waiting_float_zero", `{` + baseAt + `,"Waiting":0.0}`},
		{"waiting_exponent", `{` + baseAt + `,"Waiting":1e0}`},
		{"waiting_plus", `{` + baseAt + `,"Waiting":+1}`},
		{"waiting_hex", `{` + baseAt + `,"Waiting":0x10}`},
		{"waiting_leading_zero", `{` + baseAt + `,"Waiting":01}`},
		{"waiting_string", `{` + baseAt + `,"Waiting":"1"}`},
		{"waiting_bool", `{` + baseAt + `,"Waiting":true}`},
		{"waiting_array", `{` + baseAt + `,"Waiting":[1]}`},
		{"waiting_object", `{` + baseAt + `,"Waiting":{}}`},
		{"waiting_trailing_comma", `{` + baseAt + `,"Waiting":1,}`},
		{"report_string", `{` + baseAt + `,"Report":"true"}`},
		{"report_number", `{` + baseAt + `,"Report":1}`},
		{"report_zero", `{` + baseAt + `,"Report":0}`},
		{"report_upper", `{` + baseAt + `,"Report":True}`},
		{"report_array", `{` + baseAt + `,"Report":[]}`},
		{"trailing_comma", `{` + baseAt + `,}`},
		{"trailing_null", `{` + baseAt + `} null`},
		{"trailing_array", `{` + baseAt + `} []`},
		{"missing_comma", `{` + baseAt + ` "Waiting":1}`},
		{"unterminated", `{` + baseAt},
		{"top_string", `"x"`},
		{"top_number", `1`},
		{"top_bool", `true`},
		{"top_array", `[]`},
	}
	// -0 is valid JSON and decodes as zero, not a negative count.
	negZero, err := decodeSnapshot(strings.NewReader(`{` + baseAt + `,"Waiting":-0}`))
	if err != nil || negZero.Waiting != 0 {
		test.Fatalf("negative zero = %+v, %v", negZero, err)
	}
	// Every non-nullable struct field rejects explicit null and upper-case spelling.
	typ := reflect.TypeFor[snapshot]()
	for i := range typ.NumField() {
		name := typ.Field(i).Name
		if name == "At" {
			continue
		}
		if name == "DisabledAt" {
			continue
		}
		rejected = append(rejected,
			struct {
				name string
				body string
			}{"null_" + name, fmt.Sprintf(`{%s,%q:null}`, baseAt, name)},
			struct {
				name string
				body string
			}{"upper_" + name, fmt.Sprintf(`{%s,%q:1}`, baseAt, strings.ToUpper(name))},
		)
	}

	prog := Program()
	for _, tc := range rejected {
		test.Run(tc.name, func(t *testing.T) {
			if _, err := decodeSnapshot(strings.NewReader(tc.body)); err == nil {
				t.Fatalf("decodeSnapshot accepted %s", tc.name)
			}
			rec := newPrepareRecorder()
			prog.HTTP.ServeHTTP(rec, prepareRequest(tc.body))
			if rec.Code != 400 || rec.Body.Len() != 0 {
				t.Fatalf("HTTP accepted or leaked body for %s: status=%d body=%q", tc.name, rec.Code, rec.Body.String())
			}
		})
	}

	// Full snapshot with every field round-trips exactly.
	disabled := at.Add(-3 * time.Hour)
	full := snapshot{
		At: at, Report: true, Truncated: true, WaitingUnknown: true, Incomplete: true,
		Waiting: 1, Failed: 2, Done: 3, Accept: 4, Later: 5, Topics: 6, Progress: 7,
		Decisions: 8, Followups: 9, Changes: 10, Captures: 11, Suggestions: 12, Contributions: 13,
		Day: true, Activity: true, Confirmations: true, LeaderUpdate: true, DirectionUpdate: true,
		DisabledAt: &disabled, UndatedDisable: true,
	}
	raw, err := json.Marshal(full)
	if err != nil {
		test.Fatal(err)
	}
	got, err := decodeSnapshot(bytes.NewReader(raw))
	if err != nil {
		test.Fatalf("decode full snapshot: %v", err)
	}
	if !got.At.Equal(full.At) || got.DisabledAt == nil || !got.DisabledAt.Equal(disabled) {
		test.Fatalf("timestamps differ: %+v", got)
	}
	got.At, got.DisabledAt = full.At, &disabled
	if !reflect.DeepEqual(got, full) {
		test.Fatalf("full snapshot mismatch:\n got=%+v\nwant=%+v", got, full)
	}
}
