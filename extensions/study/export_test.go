package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	fsrs "github.com/open-spaced-repetition/go-fsrs/v4"
)

func exportCall(t *testing.T, a *app, args any) string {
	t.Helper()
	var raw json.RawMessage
	switch v := args.(type) {
	case nil:
		raw = nil
	case json.RawMessage:
		raw = v
	case []byte:
		raw = v
	default:
		raw = sheetJSON(t, v)
	}
	text, err := a.callTool(t.Context(), exportTool, raw)
	if err != nil {
		t.Fatalf("export %s: %v", string(raw), err)
	}
	return text
}

type exportMetaValues struct {
	format, status, topic  string
	includeSchedule        bool
	limit, exported, total int
	truncated              bool
}

var exportMetaPattern = regexp.MustCompile(`format=([a-z]+) status=([a-z]+) topic=(any|'[^']*') include_schedule=(true|false) limit=(\d+) exported=(\d+) total=(\d+) truncated=(true|false)`)

func parseExportMeta(t *testing.T, line string) exportMetaValues {
	t.Helper()
	m := exportMetaPattern.FindStringSubmatch(line)
	if m == nil {
		t.Fatalf("metadata line malformed: %q", line)
	}
	limit, _ := strconv.Atoi(m[5])
	exported, _ := strconv.Atoi(m[6])
	total, _ := strconv.Atoi(m[7])
	return exportMetaValues{
		format: m[1], status: m[2], topic: m[3],
		includeSchedule: m[4] == "true",
		limit:           limit, exported: exported, total: total,
		truncated: m[8] == "true",
	}
}

// splitExport splits the metadata header and footer from the structured body.
func splitExport(t *testing.T, format, text string) (header, body, footer string, meta exportMetaValues) {
	t.Helper()
	lines := strings.SplitAfter(text, "\n")
	if len(lines) < 2 {
		t.Fatalf("export too short: %q", text)
	}
	header = lines[0]
	last := len(lines) - 1
	for last > 0 && lines[last] == "" {
		last--
	}
	footer = lines[last]
	body = strings.Join(lines[1:last], "")
	switch format {
	case "csv", "tsv":
		if !strings.HasPrefix(header, "# study_export ") || !strings.HasPrefix(footer, "# end study_export ") {
			t.Fatalf("csv/tsv metadata framing: %q / %q", header, footer)
		}
	case "markdown":
		if !strings.HasPrefix(header, "<!-- study_export ") || !strings.HasPrefix(footer, "<!-- end study_export ") {
			t.Fatalf("markdown metadata framing: %q / %q", header, footer)
		}
	}
	hm := parseExportMeta(t, header)
	fm := parseExportMeta(t, footer)
	if hm != fm {
		t.Fatalf("header and footer disagree: %+v vs %+v", hm, fm)
	}
	return header, body, footer, hm
}

func parseCSVBody(t *testing.T, body string) [][]string {
	t.Helper()
	r := csv.NewReader(strings.NewReader(body))
	records, err := r.ReadAll()
	if err != nil {
		t.Fatalf("csv body invalid: %v\n%s", err, body)
	}
	return records
}

func parseTSVBody(t *testing.T, body string) [][]string {
	t.Helper()
	lines := strings.Split(body, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	out := make([][]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, strings.Split(line, "\t"))
	}
	return out
}

func exportTestApp(t *testing.T, cards []cardText, src Source) *app {
	t.Helper()
	a := testApp(t, &fakeHub{}, defaults())
	if len(cards) > 0 {
		if n, err := a.addDirect(cards, src); err != nil || n != len(cards) {
			t.Fatalf("addDirect: %d %v", n, err)
		}
	}
	return a
}

func TestExportToolIsListedOnlyAsAReadTool(t *testing.T) {
	a := exportTestApp(t, nil, Source{Kind: srcManual})
	out, err := a.connector(t.Context(), "tools.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	read := out.(map[string]any)["tools"].([]tool)
	out, err = a.connector(t.Context(), "actions.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	actions := out.(map[string]any)["tools"].([]tool)
	idx := -1
	for i, item := range read {
		if item.Name == exportTool {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatal("study_export missing from tools.list")
	}
	for _, item := range actions {
		if item.Name == exportTool {
			t.Fatal("study_export listed as an action")
		}
	}
	props := read[idx].InputSchema["properties"].(map[string]any)
	for _, name := range []string{"format", "topic", "status", "include_schedule", "limit"} {
		if props[name] == nil {
			t.Fatalf("missing schema property %s", name)
		}
	}
	if read[idx].InputSchema["additionalProperties"] != false {
		t.Fatal("schema allows unknown properties")
	}
	// Calling through the connector works and returns text.
	raw := json.RawMessage(`{"contribution":"study","name":"study_export","args":{}}`)
	res, err := a.connector(t.Context(), "tools.call", raw)
	if err != nil {
		t.Fatal(err)
	}
	if text := res.(map[string]any)["text"].(string); text == "" {
		t.Fatal("empty connector reply")
	}
	if _, err := a.connector(t.Context(), "actions.do", json.RawMessage(`{"contribution":"study","name":"study_export","args":{},"request_id":"r1"}`)); err == nil {
		t.Fatal("study_export accepted as an action")
	}
}

func TestExportDefaultsAndFormats(t *testing.T) {
	a := exportTestApp(t, []cardText{
		{Front: "What is ATP?", Back: "Energy currency", Topic: "Biology"},
		{Front: "2+2", Back: "4", Topic: "Math"},
		{Front: "Capital of Japan", Back: "Tokyo", Topic: "Geography"},
	}, Source{Kind: srcManual})

	// Empty, null-free args default to CSV, status all, limit 100.
	for _, args := range []any{nil, json.RawMessage(`{}`), map[string]any{}} {
		text := exportCall(t, a, args)
		header, body, _, meta := splitExport(t, "csv", text)
		if meta.format != "csv" || meta.status != "all" || meta.topic != "any" || meta.includeSchedule || meta.limit != 100 ||
			meta.exported != 3 || meta.total != 3 || meta.truncated {
			t.Fatalf("defaults: %+v\n%s", meta, header)
		}
		records := parseCSVBody(t, body)
		if !reflect.DeepEqual(records[0], []string{"front", "back", "topic"}) {
			t.Fatalf("header row: %v", records[0])
		}
		// Sorted by topic then stable card id.
		if len(records) != 4 || records[1][2] != "Biology" || records[2][2] != "Geography" || records[3][2] != "Math" {
			t.Fatalf("sort order: %v", records)
		}
	}

	// TSV format.
	tsv := exportCall(t, a, map[string]any{"format": "tsv"})
	_, tsvBody, _, tsvMeta := splitExport(t, "tsv", tsv)
	if tsvMeta.format != "tsv" || tsvMeta.exported != 3 {
		t.Fatalf("tsv meta: %+v", tsvMeta)
	}
	tsvRecords := parseTSVBody(t, tsvBody)
	if len(tsvRecords) != 4 || !reflect.DeepEqual(tsvRecords[0], []string{"front", "back", "topic"}) {
		t.Fatalf("tsv records: %v", tsvRecords)
	}

	// Markdown format.
	md := exportCall(t, a, map[string]any{"format": "markdown"})
	_, mdBody, _, mdMeta := splitExport(t, "markdown", md)
	if mdMeta.format != "markdown" || mdMeta.exported != 3 {
		t.Fatalf("markdown meta: %+v", mdMeta)
	}
	for _, want := range []string{"# Study cards", "## Topic: Biology", "**Question:**", "What is ATP?", "**Answer:**", "Energy currency", "### Card 1 (id: "} {
		if !strings.Contains(mdBody, want) {
			t.Fatalf("markdown body missing %q:\n%s", want, mdBody)
		}
	}
	if strings.Contains(mdBody, "Schedule:") {
		t.Fatal("schedule line without include_schedule")
	}

	// include_schedule adds the four columns and schedule line.
	sched := exportCall(t, a, map[string]any{"include_schedule": true})
	_, schedBody, _, schedMeta := splitExport(t, "csv", sched)
	if !schedMeta.includeSchedule {
		t.Fatalf("schedule flag: %+v", schedMeta)
	}
	records := parseCSVBody(t, schedBody)
	if !reflect.DeepEqual(records[0], []string{"front", "back", "topic", "status", "reviews", "lapses", "due_utc"}) {
		t.Fatalf("schedule header: %v", records[0])
	}
	if len(records[1]) != 7 || records[1][3] != statusNew || records[1][4] != "0" || records[1][5] != "0" || records[1][6] == "" {
		t.Fatalf("schedule row: %v", records[1])
	}
	mdSched := exportCall(t, a, map[string]any{"format": "markdown", "include_schedule": true})
	if !strings.Contains(mdSched, "**Schedule:** status=new, reviews=0, lapses=0, due_utc=") {
		t.Fatalf("markdown schedule missing:\n%s", mdSched)
	}
}

func TestExportFiltersByTopicAndStatus(t *testing.T) {
	a := testApp(t, &fakeHub{}, defaults())
	if n, err := a.addDirect([]cardText{
		{Front: "Weak question", Back: "weak answer", Topic: "Algebra"},
		{Front: "Shaky question", Back: "shaky answer", Topic: "Algebra"},
		{Front: "Solid question", Back: "solid answer", Topic: "Geometry"},
		{Front: "New question", Back: "new answer", Topic: "History"},
		{Front: "Due question", Back: "due answer", Topic: "Algebra"},
	}, Source{Kind: srcManual}); err != nil || n != 5 {
		t.Fatal(n, err)
	}
	// Build one card of each mastery status deterministically.
	byFront := map[string]*Card{}
	for _, c := range a.st.Cards {
		byFront[c.Front] = c
	}
	now := a.now()
	setState := func(front string, state fsrs.State, stability, difficulty float64, lapses uint64, lastReview, due time.Time) {
		c := byFront[front]
		c.FSRS.State = state
		c.FSRS.Stability = stability
		c.FSRS.Difficulty = difficulty
		c.FSRS.Lapses = lapses
		c.FSRS.LastReview = lastReview
		c.FSRS.Due = due
		c.FSRS.Reps = lapses + 1
	}
	setState("Weak question", fsrs.Review, 0.5, 10, 4, now.Add(-time.Hour), now.Add(24*time.Hour))
	setState("Shaky question", fsrs.Review, 2, 6, 0, now.Add(-24*time.Hour), now.Add(24*time.Hour))
	setState("Solid question", fsrs.Review, 30, 3, 0, now.Add(-time.Hour), now.Add(72*time.Hour))
	setState("Due question", fsrs.Review, 30, 3, 0, now.Add(-time.Hour), now.Add(-time.Hour))
	for front, want := range map[string]string{
		"Weak question": statusWeak, "Shaky question": statusShaky, "Solid question": statusSolid, "New question": statusNew,
	} {
		got := scoreCard(a.sched, byFront[front], nil, now).Status
		if got != want {
			t.Fatalf("%s mastery = %s, want %s", front, got, want)
		}
	}

	cases := []struct {
		status string
		want   []string
	}{
		{statusWeak, []string{"Weak question"}},
		{statusShaky, []string{"Shaky question"}},
		{statusSolid, []string{"Solid question", "Due question"}},
		{statusNew, []string{"New question"}},
		{"due", []string{"Due question", "New question"}}, // NewPerDay allows the new card today.
		{"all", []string{"Weak question", "Shaky question", "Due question", "Solid question", "New question"}},
	}
	for _, tc := range cases {
		text := exportCall(t, a, map[string]any{"status": tc.status, "include_schedule": true})
		_, body, _, meta := splitExport(t, "csv", text)
		if meta.status != tc.status || meta.exported != len(tc.want) || meta.total != len(tc.want) || meta.truncated {
			t.Fatalf("%s meta: %+v", tc.status, meta)
		}
		records := parseCSVBody(t, body)
		var got []string
		for _, row := range records[1:] {
			got = append(got, row[0])
		}
		sort.Strings(got)
		want := append([]string(nil), tc.want...)
		sort.Strings(want)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %v want %v", tc.status, got, want)
		}
	}

	// Topic filter matches exactly ignoring case and preserves sorted order.
	text := exportCall(t, a, map[string]any{"topic": "algebra"})
	_, body, _, meta := splitExport(t, "csv", text)
	if meta.topic != "'algebra'" || meta.total != 3 {
		t.Fatalf("topic meta: %+v", meta)
	}
	records := parseCSVBody(t, body)
	for _, row := range records[1:] {
		if row[2] != "Algebra" {
			t.Fatalf("topic filter leaked %v", row)
		}
	}
	// A topic with control and BiDi characters is cleaned before matching.
	cleaned := exportCall(t, a, map[string]any{"topic": "\u200bAlgebra\u202e\n"})
	_, _, _, meta = splitExport(t, "csv", cleaned)
	if meta.topic != "'Algebra'" || meta.total != 3 {
		t.Fatalf("cleaned topic: %+v", meta)
	}
	// No match returns a friendly bounded message.
	for _, args := range []map[string]any{
		{"topic": "Nothing here"}, {"status": statusWeak, "topic": "Geometry"}, {"status": "drafts"},
	} {
		msg := exportCall(t, a, args)
		if !strings.Contains(msg, "Nothing matches this export") || !strings.Contains(msg, "0 matched") ||
			len(msg) > 400 || strings.Contains(msg, "# study_export") {
			t.Fatalf("empty message: %q", msg)
		}
	}
}

func TestExportDraftsDueAndSuspendedCards(t *testing.T) {
	a := testApp(t, &fakeHub{}, config{NewPerDay: 0})
	src := Source{Kind: srcManual, Title: "Source Topic", Ref: "private/ref"}
	if n, err := a.addDirect([]cardText{
		{Front: "Due card", Back: "A", Topic: "Alpha"},
		{Front: "Future card", Back: "B", Topic: "Alpha"},
		{Front: "Paused due card", Back: "C", Topic: "Alpha"},
	}, src); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	now := a.now()
	for _, c := range a.st.Cards {
		c.FSRS.State = fsrs.Review
		c.FSRS.Stability, c.FSRS.Difficulty, c.FSRS.LastReview = 10, 5, now.Add(-time.Hour)
		switch c.Front {
		case "Due card":
			c.FSRS.Due = now.Add(-time.Hour)
		case "Future card":
			c.FSRS.Due = now.Add(24 * time.Hour)
		case "Paused due card":
			c.FSRS.Due = now.Add(-time.Hour)
			c.Suspended = true
		}
	}
	// NewPerDay 0 excludes new cards from due.
	if _, err := a.addDirect([]cardText{{Front: "Fresh card", Back: "D", Topic: "Alpha"}}, src); err != nil {
		t.Fatal(err)
	}
	dueText := exportCall(t, a, map[string]any{"status": "due"})
	_, dueBody, _, dueMeta := splitExport(t, "csv", dueText)
	dueRecords := parseCSVBody(t, dueBody)
	if dueMeta.total != 1 || len(dueRecords) != 2 || dueRecords[1][0] != "Due card" {
		t.Fatalf("due filter: %+v %v", dueMeta, dueRecords)
	}
	allText := exportCall(t, a, map[string]any{"status": "all"})
	_, allBody, _, allMeta := splitExport(t, "csv", allText)
	if allMeta.total != 4 {
		t.Fatalf("all should keep paused cards: %+v", allMeta)
	}
	if !strings.Contains(allBody, "Paused due card") {
		t.Fatal("paused card missing from all export")
	}

	// Drafts export with fallback topic and schedule placeholders.
	if n, err := a.addDrafts([]cardText{
		{Front: "Draft one", Back: "Back one", Topic: "Draft Topic"},
		{Front: "Draft two", Back: "Back two"},
	}, Source{Kind: srcManual, Title: "Source Topic"}); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	draftText := exportCall(t, a, map[string]any{"status": "drafts", "include_schedule": true})
	_, draftBody, _, draftMeta := splitExport(t, "csv", draftText)
	if draftMeta.status != "drafts" || draftMeta.total != 2 {
		t.Fatalf("drafts meta: %+v", draftMeta)
	}
	records := parseCSVBody(t, draftBody)
	if len(records) != 3 {
		t.Fatalf("draft rows: %v", records)
	}
	for _, row := range records[1:] {
		if row[3] != "draft" || row[4] != "0" || row[5] != "0" || row[6] != "" {
			t.Fatalf("draft schedule cells: %v", row)
		}
	}
	filtered := exportCall(t, a, map[string]any{"status": "drafts", "topic": "source topic"})
	_, filteredBody, _, filteredMeta := splitExport(t, "csv", filtered)
	if filteredMeta.total != 1 || !strings.Contains(filteredBody, "Draft two") {
		t.Fatalf("draft topic filter: %+v\n%s", filteredMeta, filteredBody)
	}
}

func TestExportScheduleColumnsUseUTCDate(t *testing.T) {
	a := testApp(t, &fakeHub{}, defaults())
	if _, err := a.addDirect([]cardText{{Front: "Q", Back: "A", Topic: "T"}}, Source{Kind: srcManual}); err != nil {
		t.Fatal(err)
	}
	for _, c := range a.st.Cards {
		c.FSRS.State = fsrs.Review
		c.FSRS.Stability, c.FSRS.Difficulty, c.FSRS.LastReview = 30, 3, a.now().Add(-time.Hour)
		c.FSRS.Reps, c.FSRS.Lapses = 7, 2
		// 01:00 at UTC+8 is the previous UTC date.
		c.FSRS.Due = time.Date(2026, 11, 27, 1, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	}
	text := exportCall(t, a, map[string]any{"include_schedule": true})
	_, body, _, _ := splitExport(t, "csv", text)
	records := parseCSVBody(t, body)
	if len(records) != 2 {
		t.Fatalf("rows: %v", records)
	}
	row := records[1]
	if row[3] != statusSolid || row[4] != "7" || row[5] != "2" || row[6] != "2026-11-26" {
		t.Fatalf("schedule row: %v", row)
	}
}

func TestExportParameterCombinations(t *testing.T) {
	a := testApp(t, &fakeHub{}, defaults())
	if n, err := a.addDirect([]cardText{
		{Front: "Q1", Back: "A1", Topic: "Algebra"},
		{Front: "Q2", Back: "A2", Topic: "Geometry"},
	}, Source{Kind: srcManual}); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if n, err := a.addDrafts([]cardText{{Front: "D1", Back: "B1", Topic: "Algebra"}}, Source{Kind: srcManual}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	now := a.now()
	for _, c := range a.st.Cards {
		if c.Topic == "Algebra" {
			c.FSRS.State = fsrs.Review
			c.FSRS.Stability, c.FSRS.Difficulty, c.FSRS.Lapses, c.FSRS.Reps = 30, 3, 0, 2
			c.FSRS.LastReview, c.FSRS.Due = now.Add(-time.Hour), now.Add(48*time.Hour)
		} else {
			c.FSRS.State = fsrs.Review
			c.FSRS.Stability, c.FSRS.Difficulty, c.FSRS.Lapses, c.FSRS.Reps = 0.5, 10, 4, 5
			c.FSRS.LastReview, c.FSRS.Due = now.Add(-time.Hour), now.Add(48*time.Hour)
		}
	}
	combos := 0
	for _, format := range exportFormats {
		for _, status := range exportStatuses {
			for _, schedule := range []bool{false, true} {
				for _, topic := range []string{"", "algebra", "Missing"} {
					for _, limit := range []int{1, 100} {
						args := map[string]any{"format": format, "status": status, "include_schedule": schedule, "limit": limit}
						if topic != "" {
							args["topic"] = topic
						}
						text := exportCall(t, a, args)
						combos++
						if len(text) > maxExportBytes || text == "" {
							t.Fatalf("%v: bad output size %d", args, len(text))
						}
						if strings.HasPrefix(text, "Nothing matches this export") {
							if status == "all" && (topic == "" || topic == "algebra") {
								t.Fatalf("%v: unexpected empty export", args)
							}
							continue
						}
						_, body, _, meta := splitExport(t, format, text)
						if meta.format != format || meta.status != status || meta.includeSchedule != schedule || meta.limit != limit {
							t.Fatalf("%v: meta %+v", args, meta)
						}
						if topic != "" && meta.topic != exportTopicMeta(cleanExportTopic(topic)) {
							t.Fatalf("%v: topic meta %+v", args, meta)
						}
						if meta.exported > limit || meta.exported > meta.total || meta.truncated != (meta.exported < meta.total) {
							t.Fatalf("%v: counts %+v", args, meta)
						}
						switch format {
						case "csv":
							if records := parseCSVBody(t, body); len(records)-1 != meta.exported {
								t.Fatalf("%v: csv rows", args)
							}
						case "tsv":
							if rows := parseTSVBody(t, body); len(rows)-1 != meta.exported {
								t.Fatalf("%v: tsv rows", args)
							}
						case "markdown":
							if strings.Count(body, "### Card ") != meta.exported {
								t.Fatalf("%v: markdown cards", args)
							}
						}
					}
				}
			}
		}
	}
	if combos != 3*7*2*3*2 {
		t.Fatalf("combos = %d", combos)
	}
}

func TestExportStrictInputValidation(t *testing.T) {
	a := exportTestApp(t, []cardText{{Front: "Q", Back: "A", Topic: "T"}}, Source{Kind: srcManual})
	bad := []json.RawMessage{
		json.RawMessage(`not json`),
		json.RawMessage(`[]`),
		json.RawMessage(`"csv"`),
		json.RawMessage(`null`),
		json.RawMessage(`true`),
		json.RawMessage(`123`),
		json.RawMessage(`{}{}`),
		json.RawMessage(`{"format":"csv"} trailing`),
		json.RawMessage(`{"extra":1}`),
		json.RawMessage(`{"Format":"csv"}`),
		json.RawMessage(`{"format":"csv","format":"tsv"}`),
		json.RawMessage(`{"format":null}`),
		json.RawMessage(`{"topic":null}`),
		json.RawMessage(`{"limit":null}`),
		json.RawMessage(`{"format":1}`),
		json.RawMessage(`{"format":true}`),
		json.RawMessage(`{"format":[]}`),
		json.RawMessage(`{"format":{}}`),
		json.RawMessage(`{"format":""}`),
		json.RawMessage(`{"format":"CSV"}`),
		json.RawMessage(`{"format":"md"}`),
		json.RawMessage(`{"format":"xlsx"}`),
		json.RawMessage(`{"topic":1}`),
		json.RawMessage(`{"topic":true}`),
		json.RawMessage(`{"topic":[]}`),
		json.RawMessage(`{"topic":""}`),
		json.RawMessage(`{"topic":"   "}`),
		json.RawMessage(`{"topic":"\u200b\u202e"}`),
		json.RawMessage(`{"topic":"\u0000\u0007"}`),
		json.RawMessage(`{"topic":"` + strings.Repeat("知", maxExportTopic+1) + `"}`),
		json.RawMessage(`{"topic":"` + strings.Repeat("a", 5000) + `"}`),
		json.RawMessage(`{"status":1}`),
		json.RawMessage(`{"status":true}`),
		json.RawMessage(`{"status":[]}`),
		json.RawMessage(`{"status":""}`),
		json.RawMessage(`{"status":"ALL"}`),
		json.RawMessage(`{"status":"all "}`),
		json.RawMessage(`{"status":"paused"}`),
		json.RawMessage(`{"status":"mastered"}`),
		json.RawMessage(`{"status":"bogus"}`),
		json.RawMessage(`{"include_schedule":1}`),
		json.RawMessage(`{"include_schedule":"true"}`),
		json.RawMessage(`{"include_schedule":"yes"}`),
		json.RawMessage(`{"include_schedule":[]}`),
		json.RawMessage(`{"limit":"10"}`),
		json.RawMessage(`{"limit":true}`),
		json.RawMessage(`{"limit":1.5}`),
		json.RawMessage(`{"limit":1.0}`),
		json.RawMessage(`{"limit":1e2}`),
		json.RawMessage(`{"limit":[]}`),
		json.RawMessage(`{"limit":0}`),
		json.RawMessage(`{"limit":-1}`),
		json.RawMessage(`{"limit":201}`),
		json.RawMessage(`{"limit":9999}`),
		json.RawMessage([]byte("{\"topic\":\"\xff\"}")),
		json.RawMessage([]byte{0xff, 0xfe}),
		json.RawMessage(`{"format":"csv","format":"csv"}`),
	}
	for _, raw := range bad {
		text, err := a.callTool(t.Context(), exportTool, raw)
		if err == nil || text != "" {
			t.Fatalf("accepted invalid args %q: text=%q err=%v", string(raw), text, err)
		}
		if !errors.Is(err, errExportArgs) {
			t.Fatalf("error for %q = %v, want errExportArgs", string(raw), err)
		}
	}
	// Boundary values accepted.
	for _, raw := range []json.RawMessage{
		json.RawMessage(`{"limit":1}`),
		json.RawMessage(`{"limit":200}`),
		json.RawMessage(`{"topic":"` + strings.Repeat("知", maxExportTopic) + `"}`),
		json.RawMessage(`{"include_schedule":false}`),
	} {
		if text, err := a.callTool(t.Context(), exportTool, raw); err != nil || text == "" {
			t.Fatalf("rejected valid args %q: %v", string(raw), err)
		}
	}
	// Context cancellation is respected.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if text, err := a.callTool(ctx, exportTool, json.RawMessage(`{}`)); !errors.Is(err, context.Canceled) || text != "" {
		t.Fatalf("canceled export: %q %v", text, err)
	}
}

func TestExportFormulaInjectionGuards(t *testing.T) {
	a := testApp(t, &fakeHub{}, defaults())
	if n, err := a.addDirect([]cardText{{Front: "seed", Back: "seed", Topic: "T"}}, Source{Kind: srcManual}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	var seed *Card
	for _, c := range a.st.Cards {
		seed = c
	}
	cases := []struct {
		front, back, wantFront, wantBack string
	}{
		{"=1+1", "+SUM(A1)", "'=1+1", "'+SUM(A1)"},
		{"-2+3", "@cmd", "'-2+3", "'@cmd"},
		{" =cmd", "\t=cmd", "' =cmd", "'\t=cmd"},
		{"\n=cmd", "\r\n=cmd", "'\n=cmd", "'\n=cmd"},
		{"\u00a0=SUM(A1)", "\u3000+1", "'\u00a0=SUM(A1)", "'\u3000+1"},
		{"\u2003-1", "\u202f@cmd", "'\u2003-1", "'\u202f@cmd"},
		{"safe", "comma, quote \" and\nnewline", "safe", "comma, quote \" and\nnewline"},
	}
	for _, raw := range []string{"\u00a0=SUM(A1)", "\u3000+1", "\u2003-1", "\u202f@cmd", "\u1680=1"} {
		if !exportFormulaRisk(raw) {
			t.Fatalf("unicode whitespace formula risk missed: %q", raw)
		}
		if guarded := exportCell(raw, false); exportFormulaRisk(guarded) || !strings.HasPrefix(guarded, "'") {
			t.Fatalf("unicode whitespace formula not guarded: %q -> %q", raw, guarded)
		}
	}
	for i, tc := range cases {
		c := *seed
		c.ID = fmt.Sprintf("inj%d", i)
		c.Front, c.Back = tc.front, tc.back
		a.st.Cards[c.ID] = &c
	}
	text := exportCall(t, a, map[string]any{"limit": 200})
	_, body, _, meta := splitExport(t, "csv", text)
	records := parseCSVBody(t, body)
	if len(records)-1 != meta.exported {
		t.Fatalf("row count %d vs %d", len(records)-1, meta.exported)
	}
	found := map[string]string{}
	for _, row := range records[1:] {
		found[row[0]] = row[1]
		for _, cell := range row {
			if exportFormulaRisk(cell) {
				t.Fatalf("unguarded CSV cell %q", cell)
			}
		}
	}
	for _, tc := range cases {
		wantFront := exportCell(tc.front, false)
		wantBack := exportCell(tc.back, false)
		if found[wantFront] != wantBack {
			t.Fatalf("CSV cell %q: got back %q, want %q (all=%v)", tc.front, found[wantFront], wantBack, found)
		}
	}
	// TSV normalizes tabs and line breaks to spaces before guarding.
	tsv := exportCall(t, a, map[string]any{"format": "tsv", "limit": 200})
	_, tsvBody, _, tsvMeta := splitExport(t, "tsv", tsv)
	tsvRows := parseTSVBody(t, tsvBody)
	if len(tsvRows)-1 != tsvMeta.exported {
		t.Fatalf("tsv rows %d vs %d", len(tsvRows)-1, tsvMeta.exported)
	}
	for _, row := range tsvRows[1:] {
		if len(row) != 3 {
			t.Fatalf("tsv row columns: %q", row)
		}
		for _, cell := range row {
			if strings.ContainsAny(cell, "\t\r\n") {
				t.Fatalf("tsv cell kept a separator/newline: %q", cell)
			}
			if exportFormulaRisk(cell) {
				t.Fatalf("unguarded TSV cell %q", cell)
			}
		}
	}
	// The specific leading-whitespace bypasses are guarded.
	var tsvCells []string
	for _, row := range tsvRows[1:] {
		tsvCells = append(tsvCells, row...)
	}
	tsvJoined := strings.Join(tsvCells, "\n")
	if !strings.Contains(tsvJoined, "' =cmd") || !strings.Contains(tsvJoined, "'=1+1") {
		t.Fatalf("tsv guards missing:\n%s", tsvJoined)
	}
}

func TestExportSanitizesControlAndBidiCharacters(t *testing.T) {
	a := testApp(t, &fakeHub{}, defaults())
	if n, err := a.addDirect([]cardText{{Front: "seed", Back: "seed", Topic: "T"}}, Source{Kind: srcManual}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	var seed *Card
	for _, c := range a.st.Cards {
		seed = c
	}
	c := *seed
	c.ID = "clean1"
	c.Front = "A\x00B\x07C\x1b[31mD\u202eE\u2066F\ufeffG\u2028H"
	c.Back = "line1\r\nline2\rline3\nline4"
	c.Topic = "Top\u200bic\u202e"
	a.st.Cards[c.ID] = &c
	text := exportCall(t, a, map[string]any{"status": "all"})
	_, body, _, meta := splitExport(t, "csv", text)
	if meta.exported != 2 {
		t.Fatalf("meta: %+v", meta)
	}
	records := parseCSVBody(t, body)
	var row []string
	for _, r := range records[1:] {
		if r[0] == "ABC[31mDEFGH" {
			row = r
		}
	}
	if row == nil {
		t.Fatalf("sanitized row missing: %v", records)
	}
	if row[1] != "line1\nline2\nline3\nline4" || row[2] != "Topic" {
		t.Fatalf("sanitized cells: %q %q", row[1], row[2])
	}
	if strings.ContainsAny(text, "\x00\x07\x1b\u202e\u2066\ufeff\u2028\u200b") {
		t.Fatal("dangerous control or BiDi character survived")
	}
	// TSV turns line breaks into spaces.
	tsv := exportCall(t, a, map[string]any{"format": "tsv"})
	_, tsvBody, _, _ := splitExport(t, "tsv", tsv)
	if !strings.Contains(tsvBody, "line1 line2 line3 line4") {
		t.Fatalf("tsv line normalization: %q", tsvBody)
	}
}

func TestExportMarkdownEscaping(t *testing.T) {
	a := testApp(t, &fakeHub{}, defaults())
	if n, err := a.addDirect([]cardText{{Front: "seed", Back: "seed", Topic: "T"}}, Source{Kind: srcManual}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	var seed *Card
	for _, c := range a.st.Cards {
		seed = c
	}
	c := *seed
	c.ID = "md1"
	c.Topic = "a-->b"
	c.Front = "# Heading\n- item\n1. ordered\n> quote\n* bold * _x_ [link](https://example.com) ![img](x.png) <script>alert(1)</script> `code` | table | &amp; $math =x"
	c.Back = "---\n===\n    indented"
	a.st.Cards[c.ID] = &c
	text := exportCall(t, a, map[string]any{"format": "markdown"})
	header, body, _, meta := splitExport(t, "markdown", text)
	if meta.exported != 2 {
		t.Fatalf("meta: %+v", meta)
	}
	if strings.Count(header, "-->") != 1 {
		t.Fatalf("metadata comment closed early: %q", header)
	}
	for _, bad := range []string{
		"\n# Heading", "\n- item", "\n1. ordered", "\n> quote", "\n---", "\n===",
		"<script>", "[link](", "![img]", "`code`",
	} {
		if strings.Contains(body, bad) {
			t.Fatalf("unescaped markdown %q survived:\n%s", bad, body)
		}
	}
	for _, want := range []string{
		`\# Heading`, `\- item`, `1\. ordered`, `\> quote`, `\* bold`, `\[link\]`, `\!\[img\]`,
		`\<script\>`, "\\`code\\`", `\| table \|`, `\&amp;`, `\$math`, `\---`, `\===`, `a--\>b`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("escaped markdown missing %q:\n%s", want, body)
		}
	}
}

func TestExportWorstCaseMetadataFitsPreviewBudget(t *testing.T) {
	q := exportQuery{format: "markdown", status: "drafts", topic: strings.Repeat("<", maxExportTopic), includeSchedule: true, limit: maxExportLimit}
	for _, total := range []int{1, 200, 20000} {
		for _, exported := range []int{0, min(total, maxExportLimit)} {
			truncated := exported < total
			header := exportHeader(q, exported, total, truncated)
			footer := exportFooter(q, exported, total, truncated)
			if len(header)+len("# Study cards\n\n")+len(footer) > maxPreviewBytes {
				t.Fatalf("metadata alone is %d bytes (total=%d exported=%d)", len(header)+len("# Study cards\n\n")+len(footer), total, exported)
			}
		}
	}
}

func TestExportLongTopicMetadataStaysBounded(t *testing.T) {
	topic := strings.Repeat("<", maxTopic)
	a := exportTestApp(t, []cardText{{Front: "Q", Back: "A", Topic: topic}}, Source{Kind: srcManual})
	for _, format := range exportFormats {
		text := exportCall(t, a, map[string]any{"format": format, "topic": topic})
		if len(text) > maxExportBytes {
			t.Fatalf("%s long topic output %d bytes", format, len(text))
		}
		header, _, footer, meta := splitExport(t, format, text)
		if meta.topic == "any" || meta.total != 1 {
			t.Fatalf("%s lost the topic filter: %+v", format, meta)
		}
		if format == "markdown" && (strings.Count(header, "-->") != 1 || strings.Count(footer, "-->") != 1) {
			t.Fatalf("markdown metadata closed early: %q", header)
		}
	}
	// A maximum-length query that matches nothing still returns a bounded hint.
	msg := exportCall(t, a, map[string]any{"format": "markdown", "topic": strings.Repeat("<", maxExportTopic)})
	if len(msg) > maxExportBytes || !strings.HasPrefix(msg, "Nothing matches this export") || strings.Contains(msg, "-->") {
		t.Fatalf("long empty message: %d %q", len(msg), msg)
	}
}

func TestExportMetadataLineIsSafeCSV(t *testing.T) {
	a := testApp(t, &fakeHub{}, defaults())
	topics := []string{`x,=1+1,"q"-->'\`, "=1+1,cmd"}
	for i, topic := range topics {
		if _, err := a.addDirect([]cardText{{Front: fmt.Sprintf("Q%d", i), Back: "A", Topic: topic}}, Source{Kind: srcManual}); err != nil {
			t.Fatal(err)
		}
	}
	for _, topic := range topics {
		for _, schedule := range []bool{false, true} {
			text := exportCall(t, a, map[string]any{"format": "csv", "topic": topic, "include_schedule": schedule})
			records, err := csv.NewReader(strings.NewReader(text)).ReadAll()
			if err != nil {
				t.Fatalf("whole CSV output is not parseable: %v\n%s", err, text)
			}
			cols := 3
			if schedule {
				cols = 7
			}
			if len(records) != 4 {
				t.Fatalf("records = %d: %v", len(records), records)
			}
			if len(records[0]) != cols || !strings.HasPrefix(records[0][0], "# study_export ") || len(records[3]) != cols ||
				!strings.HasPrefix(records[3][0], "# end study_export ") {
				t.Fatalf("metadata rows malformed: %v", records)
			}
			for _, row := range records {
				if len(row) != cols {
					t.Fatalf("row width %d, want %d: %v", len(row), cols, row)
				}
				for _, cell := range row {
					if exportFormulaRisk(cell) {
						t.Fatalf("unguarded cell %q in %v", cell, records)
					}
				}
			}
			if records[2][2] != exportCell(topic, false) {
				t.Fatalf("topic cell %q, want %q", records[2][2], exportCell(topic, false))
			}
		}
		// TSV metadata rows have the same width and stay safe cells.
		tsv := exportCall(t, a, map[string]any{"format": "tsv", "topic": topic})
		for i, line := range strings.Split(strings.TrimSuffix(tsv, "\n"), "\n") {
			cells := strings.Split(line, "\t")
			if len(cells) != 3 {
				t.Fatalf("tsv line %d has %d cells: %q", i, len(cells), line)
			}
			for _, cell := range cells {
				if exportFormulaRisk(cell) {
					t.Fatalf("unguarded TSV cell %q in %q", cell, line)
				}
			}
		}
	}
}

func TestExportCardTopicFallbackAfterCleaning(t *testing.T) {
	a := testApp(t, &fakeHub{}, defaults())
	if _, err := a.addDirect([]cardText{{Front: "Q1", Back: "A1", Topic: "​"}}, Source{Kind: srcManual, Title: "Fallback Topic"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.addDirect([]cardText{{Front: "Q2", Back: "A2", Topic: "​"}}, Source{Kind: srcManual, Title: "​"}); err != nil {
		t.Fatal(err)
	}
	text := exportCall(t, a, map[string]any{"status": "all"})
	_, body, _, meta := splitExport(t, "csv", text)
	if meta.total != 2 {
		t.Fatalf("meta: %+v", meta)
	}
	records := parseCSVBody(t, body)
	got := map[string]string{}
	for _, row := range records[1:] {
		got[row[0]] = row[2]
	}
	if got["Q1"] != "Fallback Topic" || got["Q2"] != untitledTopic {
		t.Fatalf("topics: %v", got)
	}
	filtered := exportCall(t, a, map[string]any{"topic": "fallback topic"})
	_, filteredBody, _, filteredMeta := splitExport(t, "csv", filtered)
	if filteredMeta.total != 1 || !strings.Contains(filteredBody, "Q1") {
		t.Fatalf("fallback topic filter: %+v\n%s", filteredMeta, filteredBody)
	}
}

func TestExportTopicMetadataAvoidsDoubleHyphen(t *testing.T) {
	topics := []string{"a -- b", "go-fsrs", "a-->b", "---"}
	a := testApp(t, &fakeHub{}, defaults())
	for i, topic := range topics {
		if _, err := a.addDirect([]cardText{{Front: fmt.Sprintf("Q%d", i), Back: "A", Topic: topic}}, Source{Kind: srcManual}); err != nil {
			t.Fatal(err)
		}
	}
	for _, topic := range topics {
		text := exportCall(t, a, map[string]any{"format": "markdown", "topic": topic})
		header, _, footer, meta := splitExport(t, "markdown", text)
		if meta.total != 1 {
			t.Fatalf("topic %q meta %+v", topic, meta)
		}
		inner := strings.TrimSuffix(strings.TrimPrefix(header, "<!-- "), " -->\n")
		if strings.Contains(inner, "--") {
			t.Fatalf("topic %q left double hyphen in header metadata: %q", topic, inner)
		}
		finner := strings.TrimSuffix(strings.TrimPrefix(footer, "<!-- end study_export "), " -->\n")
		if strings.Contains(finner, "--") {
			t.Fatalf("topic %q left double hyphen in footer metadata: %q", topic, finner)
		}
		switch topic {
		case "a -- b":
			if !strings.Contains(inner, `a -\u002d b`) {
				t.Fatalf("double hyphen not escaped: %q", inner)
			}
		case "go-fsrs":
			if !strings.Contains(inner, "go-fsrs") {
				t.Fatalf("single hyphen should stay readable: %q", inner)
			}
		case "---":
			if !strings.Contains(inner, `-\u002d\u002d`) {
				t.Fatalf("triple hyphen escaping: %q", inner)
			}
		}
	}
}

func TestExportLongSourceTitleFallbackMatchesTopicOf(t *testing.T) {
	a := testApp(t, &fakeHub{}, defaults())
	titles := []string{strings.Repeat("长", maxTopic+1), strings.Repeat("知", maxExportTopic+1)}
	for i, title := range titles {
		front := fmt.Sprintf("Long card %d", i)
		if _, err := a.addDirect([]cardText{{Front: front, Back: "A"}}, Source{Kind: srcManual, Title: title}); err != nil {
			t.Fatal(err)
		}
		var card *Card
		for _, c := range a.st.Cards {
			if c.Front == front {
				card = c
			}
		}
		if card == nil {
			t.Fatal("card missing")
		}
		want := topicOf(card)
		if utf8.RuneCountInString(want) != maxTopic || !strings.HasSuffix(want, "…") {
			t.Fatalf("topicOf clip: %q (%d runes)", want, utf8.RuneCountInString(want))
		}
		if got := cardExportTopic(card); got != want {
			t.Fatalf("cardExportTopic %q != topicOf %q", got, want)
		}
		for _, format := range exportFormats {
			text := exportCall(t, a, map[string]any{"format": format, "status": "all", "topic": want})
			if strings.HasPrefix(text, "Nothing matches this export") {
				t.Fatalf("%s filter %q missed card %d", format, want, i)
			}
			_, body, _, meta := splitExport(t, format, text)
			if meta.total != 1 || meta.exported != 1 {
				t.Fatalf("%s meta %+v", format, meta)
			}
			switch format {
			case "csv":
				if rows := parseCSVBody(t, body); len(rows) != 2 || rows[1][2] != want {
					t.Fatalf("csv topic %v, want %q", rows, want)
				}
			case "tsv":
				if rows := parseTSVBody(t, body); len(rows) != 2 || rows[1][2] != want {
					t.Fatalf("tsv topic %v, want %q", rows, want)
				}
			case "markdown":
				if !strings.Contains(body, "## Topic: "+want) {
					t.Fatalf("markdown topic missing %q:\n%s", want, body)
				}
			}
		}
		if utf8.RuneCountInString(title) <= maxExportTopic {
			text := exportCall(t, a, map[string]any{"topic": title})
			if !strings.HasPrefix(text, "Nothing matches this export") {
				t.Fatalf("unclipped title %q matched", title)
			}
		} else {
			if text, err := a.callTool(t.Context(), exportTool, sheetJSON(t, map[string]any{"topic": title})); err == nil || text != "" {
				t.Fatalf("overlong topic accepted: %q %v", text, err)
			}
		}
	}
	// Drafts use the same cleanTopic and maxTopic clipping for their source title fallback.
	draftTitle := strings.Repeat("题", maxTopic+1)
	if n, err := a.addDrafts([]cardText{{Front: "Long draft", Back: "B"}}, Source{Kind: srcManual, Title: draftTitle}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	var draft Draft
	for _, d := range a.st.Drafts {
		if d.Front == "Long draft" {
			draft = d
		}
	}
	wantDraft := cleanTopic(draftTitle)
	if utf8.RuneCountInString(wantDraft) != maxTopic || draftExportTopic(draft) != wantDraft {
		t.Fatalf("draft topic %q, want %q", draftExportTopic(draft), wantDraft)
	}
	text := exportCall(t, a, map[string]any{"status": "drafts", "topic": wantDraft})
	_, body, _, meta := splitExport(t, "csv", text)
	rows := parseCSVBody(t, body)
	if meta.total != 1 || len(rows) != 2 || rows[1][2] != wantDraft {
		t.Fatalf("draft export %+v %v", meta, rows)
	}
}

func TestExportHashPrefixedCardsSurviveAllFormats(t *testing.T) {
	a := testApp(t, &fakeHub{}, defaults())
	if _, err := a.addDirect([]cardText{{Front: "# 标题", Back: "答案", Topic: "T"}}, Source{Kind: srcManual}); err != nil {
		t.Fatal(err)
	}
	for _, format := range exportFormats {
		text := exportCall(t, a, map[string]any{"format": format})
		headPrefix, footPrefix := "# study_export ", "# end study_export "
		if format == "markdown" {
			headPrefix, footPrefix = "<!-- study_export ", "<!-- end study_export "
		}
		var headers, footers int
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, headPrefix) {
				headers++
			}
			if strings.HasPrefix(line, footPrefix) {
				footers++
			}
		}
		if headers != 1 || footers != 1 {
			t.Fatalf("%s metadata markers: header=%d footer=%d\n%s", format, headers, footers, text)
		}
		switch format {
		case "csv":
			if !strings.Contains(text, "\n# 标题,答案,T\n") {
				t.Fatalf("csv card line lost:\n%s", text)
			}
			records, err := csv.NewReader(strings.NewReader(text)).ReadAll()
			if err != nil {
				t.Fatalf("csv parse: %v", err)
			}
			found := false
			for _, row := range records {
				if len(row) >= 3 && row[0] == "# 标题" {
					found = true
				}
			}
			if !found {
				t.Fatalf("csv card row missing: %v", records)
			}
		case "tsv":
			if !strings.Contains(text, "\n# 标题\t答案\tT\n") {
				t.Fatalf("tsv card line lost:\n%s", text)
			}
		case "markdown":
			if !strings.Contains(text, `\# 标题`) {
				t.Fatalf("markdown card text missing:\n%s", text)
			}
			if strings.Contains(text, "\n# 标题\n") {
				t.Fatal("markdown card became a raw heading")
			}
		}
	}
	// Tool and docs name only the exact marker lines and warn against deleting other # lines.
	desc := exportDefinition().Description
	for _, want := range []string{"# study_export", "# end study_export", "never delete other lines that start with #"} {
		if !strings.Contains(desc, want) {
			t.Fatalf("tool description missing %q", want)
		}
	}
	skill, err := os.ReadFile("skills/quiz/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# study_export ", "# end study_export ", "绝不要删除其他以 `#` 开头"} {
		if !strings.Contains(string(skill), want) {
			t.Fatalf("SKILL.md missing %q", want)
		}
	}
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"study_export header and end marker", "never delete other lines that start with #"} {
		if !strings.Contains(string(readme), want) {
			t.Fatalf("README missing %q", want)
		}
	}
	// Notices state the bounded limits and narrowing advice in all three languages.
	for locale, wants := range map[string][]string{
		"en":      {"200 cards", "28 KiB", "narrow the filter"},
		"zh-Hans": {"200 张卡片", "28 KiB", "缩小筛选范围"},
		"ja":      {"200枚・28KiB", "絞り込んで"},
	} {
		msg := exportMessages[locale]
		for _, field := range []string{msg.Truncated, msg.TruncatedNone} {
			for _, want := range wants {
				if !strings.Contains(field, want) {
					t.Fatalf("%s notice missing %q: %q", locale, want, field)
				}
			}
		}
	}
}

func TestExportDeterministicSortAndLimit(t *testing.T) {
	a := exportTestApp(t, []cardText{
		{Front: "Q1", Back: "A1", Topic: "Zeta"},
		{Front: "Q2", Back: "A2", Topic: "Alpha"},
		{Front: "Q3", Back: "A3", Topic: "Alpha"},
		{Front: "Q4", Back: "A4", Topic: "Beta"},
	}, Source{Kind: srcManual})
	first := exportCall(t, a, map[string]any{"limit": 200})
	second := exportCall(t, a, map[string]any{"limit": 200})
	if first != second {
		t.Fatal("export is not deterministic")
	}
	_, body, _, meta := splitExport(t, "csv", first)
	if meta.exported != 4 || meta.total != 4 || meta.truncated {
		t.Fatalf("meta: %+v", meta)
	}
	records := parseCSVBody(t, body)
	var topics []string
	for _, row := range records[1:] {
		topics = append(topics, row[2])
	}
	if !reflect.DeepEqual(topics, []string{"Alpha", "Alpha", "Beta", "Zeta"}) {
		t.Fatalf("topic order: %v", topics)
	}
	// Same topic sorted by stable card ID.
	var ids []string
	q := exportQuery{format: "csv", status: "all", limit: 200}
	entries, _ := collectExport(a.st, a.sched, a.now(), a.loc, a.cfg.NewPerDay, q)
	for _, e := range entries {
		if e.topic == "Alpha" {
			ids = append(ids, e.id)
		}
	}
	if len(ids) != 2 || ids[0] >= ids[1] {
		t.Fatalf("card ID order: %v", ids)
	}
	// Limit truncates but reports the full matched total.
	limited := exportCall(t, a, map[string]any{"limit": 2})
	_, limitedBody, _, limitedMeta := splitExport(t, "csv", limited)
	if limitedMeta.limit != 2 || limitedMeta.exported != 2 || limitedMeta.total != 4 || !limitedMeta.truncated {
		t.Fatalf("limited meta: %+v", limitedMeta)
	}
	if rows := parseCSVBody(t, limitedBody); len(rows) != 3 {
		t.Fatalf("limited rows: %v", rows)
	}
}

func TestExportByteBudgetKeepsWholeRecords(t *testing.T) {
	a := testApp(t, &fakeHub{}, defaults())
	// Long cards that cannot all fit in 28 KiB.
	var cards []cardText
	for i := 0; i < 40; i++ {
		cards = append(cards, cardText{
			Front: fmt.Sprintf("Question %02d %s", i, strings.Repeat("问", 200)),
			Back:  fmt.Sprintf("Answer %02d %s", i, strings.Repeat("答", 500)),
			Topic: fmt.Sprintf("Topic %02d", i%5),
		})
	}
	if n, err := a.addDirect(cards, Source{Kind: srcManual}); err != nil || n != len(cards) {
		t.Fatal(n, err)
	}
	for _, format := range []string{"csv", "tsv", "markdown"} {
		text := exportCall(t, a, map[string]any{"format": format, "limit": 200})
		if len(text) > maxExportBytes {
			t.Fatalf("%s export is %d bytes", format, len(text))
		}
		if utf8.RuneCountInString(text) > maxExportBytes {
			t.Fatalf("%s runes exceed budget", format)
		}
		_, body, _, meta := splitExport(t, format, text)
		if !meta.truncated || meta.exported >= meta.total || meta.total != 40 {
			t.Fatalf("%s meta: %+v", format, meta)
		}
		switch format {
		case "csv":
			records := parseCSVBody(t, body)
			if len(records)-1 != meta.exported {
				t.Fatalf("csv rows %d != %d", len(records)-1, meta.exported)
			}
			for _, row := range records[1:] {
				if len(row) != 3 || !strings.HasPrefix(row[0], "Question ") || !strings.HasPrefix(row[1], "Answer ") {
					t.Fatalf("partial csv row: %v", row)
				}
			}
		case "tsv":
			rows := parseTSVBody(t, body)
			if len(rows)-1 != meta.exported {
				t.Fatalf("tsv rows %d != %d", len(rows)-1, meta.exported)
			}
			for _, row := range rows[1:] {
				if len(row) != 3 || !strings.HasPrefix(row[0], "Question ") {
					t.Fatalf("partial tsv row: %v", row)
				}
			}
		case "markdown":
			if got := strings.Count(body, "### Card "); got != meta.exported {
				t.Fatalf("markdown cards %d != %d", got, meta.exported)
			}
			if strings.Count(body, "**Question:**") != meta.exported || strings.Count(body, "**Answer:**") != meta.exported {
				t.Fatal("partial markdown card")
			}
		}
		// Adding the next whole record would exceed the budget.
		q := exportQuery{format: format, status: "all", limit: 200}
		entries, total := collectExport(a.st, a.sched, a.now(), a.loc, a.cfg.NewPerDay, q)
		gotText, gotExported, gotTruncated := buildExport(q, entries, total, maxExportBytes)
		if gotText != text || gotExported != meta.exported || !gotTruncated {
			t.Fatalf("buildExport mismatch: %d %v", gotExported, gotTruncated)
		}
		if gotExported < len(entries) {
			nextText, nextExported, _ := buildExport(q, entries[:gotExported+1], total, maxExportBytes)
			if nextExported != gotExported || nextText != text {
				t.Fatalf("%s exported %d but the next whole record fit", format, gotExported)
			}
		}
	}
}

func TestExportReadOnlyNoHubAndNoHostPaths(t *testing.T) {
	dir := t.TempDir()
	spy := &exportSpyHub{}
	a, err := openApp(dir, defaults(), "", nil, "Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	a.now = func() time.Time { return t0 }
	if _, err := a.addDirect([]cardText{
		{Front: "Q", Back: "A", Topic: "Algebra"},
	}, Source{Kind: srcObsidian, Ref: "/home/private/vault/secret-note.md", Title: "Secret note"}); err != nil {
		t.Fatal(err)
	}
	if n, _ := a.addDrafts([]cardText{{Front: "Draft", Back: "B", Topic: "Algebra"}}, Source{Kind: srcManual, Ref: "/tmp/private"}); n != 1 {
		t.Fatal("draft")
	}
	a.hub = spy
	beforeFile, err := os.ReadFile(a.path)
	if err != nil {
		t.Fatal(err)
	}
	beforeState, _ := json.Marshal(a.st)
	for _, args := range []map[string]any{
		{}, {"format": "tsv"}, {"format": "markdown"}, {"status": "drafts"}, {"include_schedule": true}, {"topic": "Algebra"},
	} {
		text := exportCall(t, a, args)
		if strings.Contains(text, dir) || strings.Contains(text, "/home/private") || strings.Contains(text, "secret-note") || strings.Contains(text, "/tmp/private") || strings.Contains(text, "Secret note") {
			t.Fatalf("host or source path leaked: %q", text)
		}
	}
	afterFile, err := os.ReadFile(a.path)
	if err != nil {
		t.Fatal(err)
	}
	afterState, _ := json.Marshal(a.st)
	if !bytes.Equal(beforeFile, afterFile) || !bytes.Equal(beforeState, afterState) {
		t.Fatal("export changed the state")
	}
	if spy.count() != 0 {
		t.Fatalf("export called the hub %d times", spy.count())
	}
	// Invalid input errors do not echo the host path either.
	if _, err := a.callTool(t.Context(), exportTool, json.RawMessage(`{"format":"bad"}`)); err == nil || strings.Contains(err.Error(), dir) {
		t.Fatalf("invalid input error: %v", err)
	}
}

type exportSpyHub struct {
	mu    sync.Mutex
	calls int
}

func (h *exportSpyHub) hit() {
	h.mu.Lock()
	h.calls++
	h.mu.Unlock()
}
func (h *exportSpyHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls
}
func (h *exportSpyHub) ModelComplete(context.Context, wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
	h.hit()
	return wire.ModelCompleteResult{}, errors.New("unexpected model call")
}
func (h *exportSpyHub) KBList(context.Context, wire.KBListParams) (wire.KBListResult, error) {
	h.hit()
	return wire.KBListResult{}, errors.New("unexpected kb list")
}
func (h *exportSpyHub) KBGet(context.Context, wire.KBGetParams) (wire.KBGetResult, error) {
	h.hit()
	return wire.KBGetResult{}, errors.New("unexpected kb get")
}
func (h *exportSpyHub) Call(context.Context, string, any, any) error {
	h.hit()
	return errors.New("unexpected hub call")
}
func (h *exportSpyHub) Invalidate(string) error {
	h.hit()
	return errors.New("unexpected invalidate")
}
func (h *exportSpyHub) Badge(string, string, string) error {
	h.hit()
	return errors.New("unexpected badge")
}

func TestExportConcurrentReadsAndUpdates(t *testing.T) {
	a := testApp(t, &fakeHub{}, defaults())
	var cards []cardText
	for i := 0; i < 25; i++ {
		cards = append(cards, cardText{Front: fmt.Sprintf("Q%d", i), Back: "A", Topic: fmt.Sprintf("T%d", i%5)})
	}
	if n, err := a.addDirect(cards, Source{Kind: srcManual}); err != nil || n != 25 {
		t.Fatal(n, err)
	}
	ids := make([]string, 0, len(a.st.Cards))
	for id := range a.st.Cards {
		ids = append(ids, id)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 128)
	formats := []string{"csv", "tsv", "markdown"}
	statuses := []string{"all", "due", "weak", "drafts"}
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 12; i++ {
				args := map[string]any{
					"format":           formats[(g+i)%len(formats)],
					"status":           statuses[(g+i)%len(statuses)],
					"include_schedule": i%2 == 0,
					"limit":            50,
				}
				text, err := a.callTool(context.Background(), exportTool, sheetJSON(t, args))
				if err != nil {
					errs <- err
					return
				}
				if len(text) > maxExportBytes || len(text) == 0 {
					errs <- fmt.Errorf("bounded export violated: %d", len(text))
					return
				}
				v, err := a.viewWith(context.Background(), pageState{Mode: modeExport, ExportFormat: formats[g%len(formats)], ExportStatus: "all"}, "", 4, "en")
				if err == nil {
					err = wire.CheckView(v)
				}
				if err != nil {
					errs <- err
					return
				}
				if _, err := a.grade(ids[(g*7+i)%len(ids)], fsrs.Good); err != nil {
					errs <- err
					return
				}
				if i%3 == 0 {
					if _, err := a.addDrafts([]cardText{{Front: fmt.Sprintf("Draft %d %d", g, i), Back: "B", Topic: "T0"}}, Source{Kind: srcManual}); err != nil {
						errs <- err
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
