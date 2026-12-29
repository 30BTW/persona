package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

func labelDates() (today, yesterday, tomorrow string) {
	return fixedTestNow.Format(time.DateOnly), fixedTestNow.AddDate(0, 0, -1).Format(time.DateOnly), fixedTestNow.AddDate(0, 0, 1).Format(time.DateOnly)
}

func callLabels(t *testing.T, a *app, raw string) (string, error) {
	t.Helper()
	return a.callTool(t.Context(), labelsUIRequest("UTC"), "todoist_labels", json.RawMessage(raw))
}

func TestLabelsSummaryCountsDeduplicatesAndSorts(t *testing.T) {
	freezeNow(t)
	clearProxyEnv(t)
	today, yesterday, tomorrow := labelDates()
	pages := map[string][]task{
		"": {
			{ID: "t1", Content: "Alpha", Labels: []string{"Work", "urgent"}, Priority: 4, Due: &dueDate{Date: today}},
			{ID: "t2", Content: "Beta", Labels: []string{"work", "later"}, Priority: 3, Due: &dueDate{Date: yesterday}},
			{ID: "t3", Content: "Gamma", Labels: []string{"later", "Home"}, Priority: 1, Due: &dueDate{Date: today}},
			{ID: "t4", Content: "Delta", Labels: []string{"Home"}, Priority: 2, Due: &dueDate{Date: tomorrow}},
			{ID: "t5", Content: "Epsilon", Labels: []string{"Work"}, Priority: 4},
		},
		"p2": {
			{ID: "t5", Content: "Epsilon", Labels: []string{"Work"}, Priority: 4},
			{ID: "t6", Content: "Zeta", Labels: []string{"urgent", "later"}, Priority: 3, Due: &dueDate{Date: yesterday}},
		},
	}
	f := newScriptedTodoist(t, pages, map[string]string{"": "p2"})
	a := f.app()
	out, err := callLabels(t, a, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	wantHeader := "Todoist labels | project: all | priority: all | pages scanned: 2 | tasks scanned: 6 | matching tasks: 6 | overdue: 2 | due today: 2 | high priority: 4 | more tasks: no"
	if !strings.Contains(out, wantHeader) {
		t.Fatalf("header missing %q:\n%s", wantHeader, out)
	}
	wantLines := []string{
		"- later: 3 tasks (overdue: 2, due today: 1, P1/P2: 2)",
		"- Work: 3 tasks (overdue: 1, due today: 1, P1/P2: 3)",
		"- Home: 2 tasks (overdue: 0, due today: 1, P1/P2: 0)",
		"- urgent: 2 tasks (overdue: 1, due today: 1, P1/P2: 2)",
	}
	last := -1
	for _, line := range wantLines {
		idx := strings.Index(out, line)
		if idx < 0 {
			t.Fatalf("missing label line %q:\n%s", line, out)
		}
		if idx <= last {
			t.Fatalf("label order wrong at %q:\n%s", line, out)
		}
		last = idx
	}
	wantOutput := wantHeader + "\n" + strings.Join(wantLines, "\n") + "\n"
	if out != wantOutput {
		t.Fatalf("summary output mismatch:\ngot:  %q\nwant: %q", out, wantOutput)
	}
	reqs := f.recorded()
	if len(reqs) != 2 || reqs[0] != "/tasks?limit=50" || reqs[1] != "/tasks?cursor=p2&limit=50" {
		t.Fatalf("requests = %v", reqs)
	}
	for _, method := range f.recordedMethods() {
		if method != http.MethodGet {
			t.Fatalf("non-GET request: %v", f.recordedMethods())
		}
	}
}

func TestLabelsDefaultTwoPagesAndEarlyEnd(t *testing.T) {
	freezeNow(t)
	clearProxyEnv(t)
	today, _, _ := labelDates()
	pages := map[string][]task{
		"":   {{ID: "a", Content: "A", Labels: []string{"x"}, Due: &dueDate{Date: today}}},
		"p2": {{ID: "b", Content: "B", Labels: []string{"x"}}},
		"p3": {{ID: "c", Content: "C", Labels: []string{"x"}}},
	}
	f := newScriptedTodoist(t, pages, map[string]string{"": "p2", "p2": "p3"})
	out, err := callLabels(t, f.app(), `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "pages scanned: 2") || !strings.Contains(out, "tasks scanned: 2") ||
		!strings.Contains(out, "more tasks: yes") || !strings.Contains(out, "- x: 2 tasks") {
		t.Fatalf("default scan:\n%s", out)
	}
	if reqs := f.recorded(); len(reqs) != 2 {
		t.Fatalf("default pages issued %d requests: %v", len(reqs), reqs)
	}
	// A cursor that ends early stops the scan without a second request.
	short := newScriptedTodoist(t, map[string][]task{"": {{ID: "a", Content: "A", Labels: []string{"x"}}}}, nil)
	out, err = callLabels(t, short.app(), `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "pages scanned: 1") || !strings.Contains(out, "more tasks: no") || len(short.recorded()) != 1 {
		t.Fatalf("early end:\n%s requests=%v", out, short.recorded())
	}
}

func TestLabelsPagesLimitAndMoreFlag(t *testing.T) {
	pages := map[string][]task{"": {}}
	next := map[string]string{}
	prev := ""
	for i := range 7 {
		key := prev
		if i > 0 {
			key = fmt.Sprintf("p%d", i)
		}
		pages[key] = []task{{ID: fmt.Sprintf("task-%d", i), Content: "T", Labels: []string{"x"}}}
		n := fmt.Sprintf("p%d", i+1)
		next[key] = n
		prev = n
	}
	// The last page ends the cursor chain.
	pages["p6"] = []task{{ID: "task-6", Content: "T", Labels: []string{"x"}}}
	delete(next, "p6")
	f := newScriptedTodoist(t, pages, next)
	out, err := callLabels(t, f.app(), `{"pages":6}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "pages scanned: 6") || !strings.Contains(out, "more tasks: yes") || !strings.Contains(out, "- x: 6 tasks") {
		t.Fatalf("six-page scan:\n%s", out)
	}
	if len(f.recorded()) != 6 {
		t.Fatalf("pages=6 issued %d requests: %v", len(f.recorded()), f.recorded())
	}
	out, err = callLabels(t, f.app(), `{"pages":7}`)
	if err == nil {
		t.Fatal("pages=7 accepted")
	}
	out, err = callLabels(t, f.app(), `{"pages":1}`)
	if err != nil || !strings.Contains(out, "pages scanned: 1") || !strings.Contains(out, "more tasks: yes") {
		t.Fatalf("pages=1: %v\n%s", err, out)
	}
}

func TestLabelsProjectAndPriorityFilters(t *testing.T) {
	freezeNow(t)
	clearProxyEnv(t)
	today, yesterday, _ := labelDates()
	pages := map[string][]task{
		"": {
			{ID: "a", Content: "A", Labels: []string{"work"}, Priority: 4, Due: &dueDate{Date: today}},
			{ID: "b", Content: "B", Labels: []string{"work", "home"}, Priority: 3, Due: &dueDate{Date: yesterday}},
			{ID: "c", Content: "C", Labels: []string{"home"}, Priority: 2, Due: &dueDate{Date: today}},
			{ID: "d", Content: "D", Labels: []string{"work"}, Priority: 1},
		},
	}
	f := newScriptedTodoist(t, pages, nil)
	f.projectFilter = "proj-1"
	a := f.app()
	out, err := callLabels(t, a, `{"project_id":"proj-1","priority":1}`)
	if err != nil {
		t.Fatal(err)
	}
	want := "Todoist labels | project: proj-1 | priority: P1 | pages scanned: 1 | tasks scanned: 4 | matching tasks: 1 | overdue: 0 | due today: 1 | high priority: 1 | more tasks: no"
	if !strings.Contains(out, want) || !strings.Contains(out, "- work: 1 tasks (overdue: 0, due today: 1, P1/P2: 1)") ||
		strings.Contains(out, "home") {
		t.Fatalf("priority=1 filter:\n%s", out)
	}
	reqs := f.recorded()
	if len(reqs) != 1 || !strings.Contains(reqs[0], "project_id=proj-1") || !strings.Contains(reqs[0], "limit=50") {
		t.Fatalf("project request = %v", reqs)
	}
	// App priority 3 is API priority 2 (normal), matching task c.
	out, err = callLabels(t, a, `{"project_id":"proj-1","priority":3}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "priority: P3") || !strings.Contains(out, "matching tasks: 1") ||
		!strings.Contains(out, "- home: 1 tasks (overdue: 0, due today: 1, P1/P2: 0)") {
		t.Fatalf("priority=3 filter:\n%s", out)
	}
	for _, bad := range []string{`{"priority":0}`, `{"priority":5}`, `{"priority":-1}`} {
		if _, err := callLabels(t, a, bad); err == nil {
			t.Fatalf("accepted invalid priority %s", bad)
		}
	}
}

func TestLabelsLabelModeMatchesAndSummarizes(t *testing.T) {
	freezeNow(t)
	clearProxyEnv(t)
	today, yesterday, _ := labelDates()
	pages := map[string][]task{
		"": {
			{ID: "t1", Content: "Write report", Description: "Full description text\nsecond line", Labels: []string{"Reading", "later"}, Priority: 4, Due: &dueDate{Date: today + "T09:30:00"}, ProjectID: "proj-1", SectionID: "sec-1"},
			{ID: "t2", Content: "Read book", Labels: []string{"reading"}, Priority: 1, Due: &dueDate{Date: yesterday}},
			{ID: "t3", Content: "Other", Labels: []string{"read"}},
		},
	}
	f := newScriptedTodoist(t, pages, nil)
	f.setContext([]project{{ID: "proj-1", Name: "Work"}}, []section{{ID: "sec-1", ProjectID: "proj-1", Name: "Planning"}}, []label{{ID: "l1", Name: "Reading"}})
	a := f.app()
	out, err := callLabels(t, a, `{"label":"READING"}`)
	if err != nil {
		t.Fatal(err)
	}
	wantHeader := `Todoist label "READING" | project: all | priority: all | pages scanned: 1 | tasks scanned: 3 | matching tasks: 3 | matched: 2 | more tasks: no`
	if !strings.Contains(out, wantHeader) {
		t.Fatalf("label header missing %q:\n%s", wantHeader, out)
	}
	for _, want := range []string{
		"- Task t1: Write report",
		"priority: P1 | due: " + today + " 09:30 | project: Work | section: Planning | labels: Reading, later",
		"description: Full description text second line",
		"- Task t2: Read book",
		"priority: P4 | due: " + yesterday + " | project: none | section: none | labels: reading",
		"description: none",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("label output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "- Task t3:") {
		t.Fatalf("non-matching task listed:\n%s", out)
	}
	reqs := f.recorded()
	if len(reqs) != 4 || reqs[0] != "/tasks?limit=50" || reqs[1] != "/projects?limit=50" ||
		reqs[2] != "/sections?limit=50" || reqs[3] != "/labels?limit=50" {
		t.Fatalf("requests = %v", reqs)
	}

	// Control characters, BiDi overrides and zero-width characters are cleaned before matching.
	out, err = callLabels(t, a, `{"label":" rea\u202eding\u200b\u0000 "}`)
	if err != nil || !strings.Contains(out, "matched: 2") {
		t.Fatalf("cleaned label: %v\n%s", err, out)
	}
	// No matches still reports the bounded scan.
	out, err = callLabels(t, a, `{"label":"missing"}`)
	if err != nil || !strings.Contains(out, "matched: 0") || !strings.Contains(out, `No tasks with label "missing" in the scanned tasks.`) {
		t.Fatalf("missing label: %v\n%s", err, out)
	}
	// Limit trims matched tasks with an honest disclosure.
	out, err = callLabels(t, a, `{"label":"reading","limit":1}`)
	if err != nil || !strings.Contains(out, "matched: 2") ||
		!strings.Contains(out, "Showing first 1 of 2 matched tasks; raise limit to see more.") ||
		strings.Count(out, "- Task ") != 1 {
		t.Fatalf("label limit:\n%s", out)
	}
	// Priority filter narrows the matched tasks too.
	out, err = callLabels(t, a, `{"label":"reading","priority":1}`)
	if err != nil || !strings.Contains(out, "matched: 1") || !strings.Contains(out, "- Task t1:") || strings.Contains(out, "- Task t2:") {
		t.Fatalf("label+priority:\n%s", out)
	}
}

func TestLabelsLimitAndDefaultLimit(t *testing.T) {
	var tasks []task
	for i := range 25 {
		tasks = append(tasks, task{ID: fmt.Sprintf("t%02d", i), Content: "T", Labels: []string{fmt.Sprintf("label-%02d", i)}})
	}
	f := newScriptedTodoist(t, map[string][]task{"": tasks}, nil)
	out, err := callLabels(t, f.app(), `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(out, "- label-"); lines != defaultLabelLimit {
		t.Fatalf("default limit rendered %d labels, want %d:\n%s", lines, defaultLabelLimit, out)
	}
	if !strings.Contains(out, "Showing top 20 of 25 labels; raise limit to see more.") {
		t.Fatalf("default limit disclosure missing:\n%s", out)
	}
	out, err = callLabels(t, f.app(), `{"limit":50}`)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(out, "- label-"); lines != 25 || strings.Contains(out, "Showing top") {
		t.Fatalf("limit 50 rendered %d labels:\n%s", lines, out)
	}
	out, err = callLabels(t, f.app(), `{"limit":2}`)
	if err != nil || strings.Count(out, "- label-") != 2 || !strings.Contains(out, "Showing top 2 of 25 labels") {
		t.Fatalf("limit 2:\n%s", out)
	}
}

func TestLabelsRejectsInvalidArguments(t *testing.T) {
	f := newScriptedTodoist(t, nil, nil)
	a := f.app()
	longLabel := strings.Repeat("t", maxLabelRunes+1)
	cases := map[string][]byte{
		"unknown field":          []byte(`{"project_id":"p","extra":1}`),
		"duplicate key":          []byte(`{"label":"a","label":"b"}`),
		"case-folded duplicate":  []byte(`{"label":"a","LABEL":"b"}`),
		"escaped duplicate key":  []byte(`{"label":"a","\u006cabel":"b"}`),
		"folded duplicate key":   []byte(`{"page\u017f":1,"pages":2}`),
		"project id token":       []byte(`{"project_id":"proj-` + testToken + `"}`),
		"trailing token":         []byte(`{"label":"a"} {}`),
		"array root":             []byte(`[]`),
		"string root":            []byte(`"label"`),
		"number root":            []byte(`5`),
		"deep nesting":           []byte(strings.Repeat(`{"a":`, 70) + `{}` + strings.Repeat(`}`, 70)),
		"oversized payload":      []byte(`{"label":"` + strings.Repeat("x", maxToolArgBytes+10) + `"}`),
		"invalid UTF-8":          {'{', '"', 'l', 'a', 'b', 'e', 'l', '"', ':', '"', 0xff, '"', '}'},
		"invalid UTF-8 key":      {'{', '"', 0xff, '"', ':', '"', 'x', '"', '}'},
		"lone high surrogate":    []byte(`{"label":"\ud800"}`),
		"lone low surrogate":     []byte(`{"label":"\udc00"}`),
		"project wrong type":     []byte(`{"project_id":5}`),
		"project null":           []byte(`{"project_id":null}`),
		"project empty":          []byte(`{"project_id":""}`),
		"project spaces":         []byte(`{"project_id":"   "}`),
		"project dot":            []byte(`{"project_id":"."}`),
		"project dotdot":         []byte(`{"project_id":".."}`),
		"project traversal":      []byte(`{"project_id":"../other"}`),
		"project slash":          []byte(`{"project_id":"a/b"}`),
		"project query":          []byte(`{"project_id":"a?x=1"}`),
		"project fragment":       []byte(`{"project_id":"a#f"}`),
		"project control":        []byte(`{"project_id":"a\u0000b"}`),
		"project bidi":           []byte(`{"project_id":"a\u202eb"}`),
		"project zero width":     []byte(`{"project_id":"a\u200bb"}`),
		"project too long":       []byte(`{"project_id":"` + strings.Repeat("p", 129) + `"}`),
		"label wrong type":       []byte(`{"label":true}`),
		"label null":             []byte(`{"label":null}`),
		"label empty string":     []byte(`{"label":""}`),
		"label only spaces":      []byte(`{"label":"   "}`),
		"label too long":         []byte(`{"label":"` + longLabel + `"}`),
		"label only bidi":        []byte(`{"label":"\u202e\u200e"}`),
		"label only control":     []byte(`{"label":"\u0000\t"}`),
		"label only zero width":  []byte(`{"label":"\u200b"}`),
		"label only bom":         []byte(`{"label":"\ufeff"}`),
		"label only zwj":         []byte(`{"label":"\u200d"}`),
		"label only zwnj":        []byte(`{"label":"\u200c"}`),
		"label marker":           []byte(`{"label":"[REDACTED]"}`),
		"label lower marker":     []byte(`{"label":"[redacted]"}`),
		"label token":            []byte(`{"label":"lbl-` + testToken + `"}`),
		"priority wrong type":    []byte(`{"priority":"1"}`),
		"priority null":          []byte(`{"priority":null}`),
		"priority fractional":    []byte(`{"priority":1.5}`),
		"priority float integer": []byte(`{"priority":1.0}`),
		"priority exponent":      []byte(`{"priority":1e0}`),
		"priority zero":          []byte(`{"priority":0}`),
		"priority too high":      []byte(`{"priority":5}`),
		"priority negative":      []byte(`{"priority":-1}`),
		"priority overflow":      []byte(`{"priority":99999999999999999999}`),
		"pages wrong type":       []byte(`{"pages":"2"}`),
		"pages fractional":       []byte(`{"pages":1.5}`),
		"pages float integer":    []byte(`{"pages":1.0}`),
		"pages exponent":         []byte(`{"pages":1e1}`),
		"pages null":             []byte(`{"pages":null}`),
		"pages zero":             []byte(`{"pages":0}`),
		"pages too high":         []byte(`{"pages":7}`),
		"pages negative":         []byte(`{"pages":-1}`),
		"pages overflow":         []byte(`{"pages":99999999999999999999}`),
		"limit wrong type":       []byte(`{"limit":true}`),
		"limit fractional":       []byte(`{"limit":2.5}`),
		"limit float integer":    []byte(`{"limit":2.0}`),
		"limit exponent":         []byte(`{"limit":2e1}`),
		"limit null":             []byte(`{"limit":null}`),
		"limit zero":             []byte(`{"limit":0}`),
		"limit too high":         []byte(`{"limit":51}`),
		"limit negative":         []byte(`{"limit":-1}`),
		"limit overflow":         []byte(`{"limit":99999999999999999999}`),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := a.callTool(t.Context(), labelsUIRequest("UTC"), "todoist_labels", raw); err == nil {
				t.Fatalf("accepted invalid arguments: %s", raw)
			}
		})
	}
	if reqs := f.recorded(); len(reqs) != 0 {
		t.Fatalf("invalid arguments reached the server: %v", reqs)
	}

	// Boundary values and a null envelope are accepted.
	for _, raw := range []string{
		`null`,
		`{}`,
		`{"label":"` + strings.Repeat("t", maxLabelRunes) + `"}`,
		`{"label":"\ud83d\ude00"}`,
		`{"priority":1,"pages":1,"limit":1}`,
		`{"priority":4,"pages":6,"limit":50}`,
	} {
		if _, err := callLabels(t, a, raw); err != nil {
			t.Fatalf("rejected valid arguments %s: %v", raw, err)
		}
	}
	// A 128-character opaque project ID is forwarded as the real query parameter.
	longProject := strings.Repeat("p", 128)
	pf := newScriptedTodoist(t, nil, nil)
	pf.projectFilter = longProject
	if _, err := callLabels(t, pf.app(), `{"project_id":"`+longProject+`"}`); err != nil {
		t.Fatalf("rejected 128-character project ID: %v", err)
	}
	if reqs := pf.recorded(); len(reqs) != 1 || !strings.Contains(reqs[0], "project_id="+longProject) || !strings.Contains(reqs[0], "limit=50") {
		t.Fatalf("project boundary request = %v", reqs)
	}
}

func TestLabelsValidationBeforeConfiguration(t *testing.T) {
	a := newApp()
	for _, raw := range []string{`{"pages":99}`, `{"unknown":true}`, `{"label":null}`, `{"project_id":""}`, `{"priority":0}`} {
		if _, err := callLabels(t, a, raw); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
			t.Fatalf("invalid arguments on unconfigured app for %s = %v, want invalid arguments", raw, err)
		}
	}
	if _, err := callLabels(t, a, `{}`); err == nil || !errors.Is(err, errNoToken) {
		t.Fatalf("valid call on unconfigured app = %v, want errNoToken", err)
	}
	if _, err := a.callTool(t.Context(), labelsUIRequest("UTC"), "todoist_unknown", []byte(`{"x":1}`)); err == nil || !strings.Contains(err.Error(), "no tool") {
		t.Fatalf("unknown tool error = %v", err)
	}
	// An invalid token fails closed with the token error, after argument validation.
	bad := newApp()
	bad.client = newClient("https://api.todoist.com", "bad token")
	if _, err := callLabels(t, bad, `{"pages":99}`); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("invalid args with bad token = %v", err)
	}
	if _, err := callLabels(t, bad, `{}`); !errors.Is(err, errBadToken) {
		t.Fatalf("bad token error = %v, want errBadToken", err)
	}
}

func TestLabelsRedactsSecretsSplitByInvisibleCharacters(t *testing.T) {
	clearProxyEnv(t)
	token := testToken
	splitTitle := "Task " + token[:5] + "\u200b" + token[5:]
	splitDesc := "Desc " + token[:3] + "\u202e" + token[3:] +
		" password=supersecret123 Authorization: Bearer abcdef123456 envuser envpass" +
		" Author\u200bization: Bearer abcdef654321 Bear\u200ber xyzabc12345" +
		" pass\u200bword=supersecret456 api\u200b_key=apivalue123 env\u200buser env\u200bpass"
	splitLabel := "lbl-" + token[:4] + "\u200b" + token[4:]
	joinLabel := "join-" + token[:4] + "\u200d" + token[4:]
	credURL := "see https://user:pass@example.com/secret now"
	pages := map[string][]task{
		"": {{
			ID:          "split-1",
			Content:     splitTitle,
			Description: splitDesc,
			Labels:      []string{splitLabel, joinLabel, "safe"},
			ProjectID:   "proj-1",
			SectionID:   "sec-1",
		}},
	}
	f := newScriptedTodoist(t, pages, nil)
	f.setContext(
		[]project{{ID: "proj-1", Name: "Proj " + token[:6] + "\u200b" + token[6:]}},
		[]section{{ID: "sec-1", Name: "Sec " + token[:6] + "\u202e" + token[6:]}},
		nil,
	)
	a := f.app()
	t.Setenv("HTTP_PROXY", "http://envuser:envpass@proxy.example:8080")

	// Summary mode redacts the split label after cleaning.
	out, err := callLabels(t, a, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "lbl-"+redactedMarker) || !strings.Contains(out, "join-"+redactedMarker) || !strings.Contains(out, "safe") {
		t.Fatalf("summary did not redact split label:\n%s", out)
	}
	for _, leak := range []string{token, token[:3], token[3:], token[:4], token[4:], token[:5], token[5:], "\u200b", "\u202e", "\u200d", "envuser", "envpass"} {
		if strings.Contains(out, leak) {
			t.Fatalf("summary leaked %q:\n%s", leak, out)
		}
	}

	// Label filters that contain a secret or the redaction marker are rejected
	// instead of being redacted into a matching oracle.
	for _, bad := range []string{
		"lbl-" + token,
		"join-" + token,
		redactedMarker,
		"[redacted]",
		"safe-" + token,
	} {
		rawArg, _ := json.Marshal(map[string]string{"label": bad})
		if _, err := callLabels(t, a, string(rawArg)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
			t.Fatalf("accepted secret/marker label %q: %v", bad, err)
		}
	}
	// A safe label still matches and its output never echoes a token.
	out, err = callLabels(t, a, `{"label":"safe"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 1") || !strings.Contains(out, redactedMarker) {
		t.Fatalf("label mode did not match safe label:\n%s", out)
	}
	for _, leak := range []string{token, token[:3], token[3:], token[:4], token[4:], token[:5], token[5:], "\u200b", "\u202e", "\u200d", "supersecret123", "supersecret456", "abcdef123456", "abcdef654321", "xyzabc12345", "apivalue123", "user:pass", "envuser", "envpass"} {
		if strings.Contains(out, leak) {
			t.Fatalf("label output leaked %q:\n%s", leak, out)
		}
	}
	// A partial guess does not match any secret-bearing stored label.
	out, err = callLabels(t, a, `{"label":"lbl-`+token[4:8]+`"}`)
	if err != nil || !strings.Contains(out, "matched: 0") {
		t.Fatalf("partial secret guess matched: %v\n%s", err, out)
	}

	// A credential URL is cleared entirely and never emitted.
	urlTask := task{ID: "u1", Content: "Plain", Description: credURL, Labels: []string{"safe"}}
	uf := newScriptedTodoist(t, map[string][]task{"": {urlTask}}, nil)
	out, err = callLabels(t, uf.app(), `{"label":"safe"}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "user:pass") || strings.Contains(out, "https://") || strings.Contains(out, "example.com") {
		t.Fatalf("credential URL leaked:\n%s", out)
	}
	if !strings.Contains(out, redactedMarker) {
		t.Fatalf("credential URL not redacted:\n%s", out)
	}
}

func TestLabelsErrorsAreRedactedAndReadOnly(t *testing.T) {
	clearProxyEnv(t)
	f := newScriptedTodoist(t, map[string][]task{"": {{ID: "t1", Content: "Task", Labels: []string{"reading"}}}}, nil)
	a := f.app()
	out, err := callLabels(t, a, `{"label":"reading"}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{testToken, f.srv.URL, "127.0.0.1"} {
		if strings.Contains(out, leak) {
			t.Fatalf("output leaks %q:\n%s", leak, out)
		}
	}
	for _, method := range f.recordedMethods() {
		if method != http.MethodGet {
			t.Fatalf("todoist_labels issued a non-GET request: %v", f.recordedMethods())
		}
	}

	f.mu.Lock()
	f.failStatus = http.StatusUnauthorized
	f.mu.Unlock()
	if _, err := callLabels(t, a, `{}`); !errors.Is(err, errToken) || strings.Contains(err.Error(), testToken) {
		t.Fatalf("401 error = %v", err)
	}
	f.mu.Lock()
	f.failStatus = http.StatusTooManyRequests
	f.mu.Unlock()
	if _, err := callLabels(t, a, `{}`); !errors.Is(err, errRateLimited) {
		t.Fatalf("429 error = %v", err)
	}
	f.mu.Lock()
	f.failStatus = http.StatusInternalServerError
	f.mu.Unlock()
	if _, err := callLabels(t, a, `{}`); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("500 error = %v", err)
	}

	// Transport errors carrying the token, proxy credentials, headers and key=value
	// pairs stay redacted and keep the unavailable error chain.
	c := newClient("http://127.0.0.1:9428", testToken)
	c.http = ext.NewSafeHTTPClient(5*time.Second, ext.WithTransport(stubRoundTripper(func(*http.Request) (*http.Response, error) {
		return nil, errors.New(`Get "http://proxyuser:proxypass@127.0.0.1:9428/tasks?limit=50": Bearer ` + testToken +
			` token=topsecret Authorization: Bearer abcdef123456 https://alice:pw@example.com/x`)
	})))
	a2 := &app{client: c, receipts: newWriteStore("")}
	_, err = callLabels(t, a2, `{}`)
	if err == nil {
		t.Fatal("expected transport error")
	}
	if !errors.Is(err, errUnavailable) {
		t.Fatalf("transport error lost errUnavailable chain: %v", err)
	}
	msg := err.Error()
	for _, leak := range []string{testToken, "proxypass", "proxyuser", "topsecret", "abcdef123456", "alice:pw"} {
		if strings.Contains(msg, leak) {
			t.Fatalf("error leaks %q: %s", leak, msg)
		}
	}
	if !strings.Contains(msg, redactedMarker) {
		t.Fatalf("error lacks redaction marker: %s", msg)
	}
}

func TestLabelsToolListedWithStrictSchema(t *testing.T) {
	a := newApp()
	raw, err := a.connector(t.Context(), "tools.list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Tools []tool `json:"tools"`
	}
	if err := json.Unmarshal(data, &listed); err != nil {
		t.Fatal(err)
	}
	var found *tool
	for i := range listed.Tools {
		if listed.Tools[i].Name == "todoist_labels" {
			found = &listed.Tools[i]
		}
	}
	if found == nil {
		t.Fatalf("todoist_labels missing from tools.list: %s", data)
	}
	if found.InputSchema["additionalProperties"] != false {
		t.Fatalf("schema must reject unknown fields: %+v", found.InputSchema)
	}
	props, _ := found.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"project_id", "label", "priority", "pages", "limit"} {
		if _, ok := props[key]; !ok {
			t.Fatalf("schema missing %q: %+v", key, found.InputSchema)
		}
	}
	if got := props["project_id"].(map[string]any); got["minLength"] != float64(1) || got["maxLength"] != float64(128) {
		t.Fatalf("project_id schema = %+v", got)
	}
	if got := props["label"].(map[string]any); got["minLength"] != float64(1) || got["maxLength"] != float64(maxLabelRunes) {
		t.Fatalf("label schema = %+v", got)
	}
	if got := props["priority"].(map[string]any); got["minimum"] != float64(1) || got["maximum"] != float64(4) || got["description"] != priorityHelp {
		t.Fatalf("priority schema = %+v", got)
	}
	if got := props["pages"].(map[string]any); got["minimum"] != float64(1) || got["maximum"] != float64(maxTaskPages) || got["default"] != float64(defaultLabelPages) {
		t.Fatalf("pages schema = %+v", got)
	}
	if got := props["limit"].(map[string]any); got["minimum"] != float64(1) || got["maximum"] != float64(maxLabelLimit) || got["default"] != float64(defaultLabelLimit) {
		t.Fatalf("limit schema = %+v", got)
	}
}

func TestLabelsConcurrentCallsAreRaceFree(t *testing.T) {
	var tasks []task
	for i := range 80 {
		labels := []string{"reading", "later", "news"}
		if i%2 == 0 {
			labels = append(labels, "work")
		}
		priority := 1 + i%4
		tasks = append(tasks, task{ID: fmt.Sprintf("t%02d", i), Content: fmt.Sprintf("Task %d", i), Labels: labels, Priority: priority})
	}
	pages := map[string][]task{"": tasks[:30], "p2": tasks[30:60], "p3": tasks[60:]}
	f := newScriptedTodoist(t, pages, map[string]string{"": "p2", "p2": "p3"})
	f.projectFilter = "*"
	f.setContext([]project{{ID: "p", Name: "Work"}}, nil, nil)
	a := f.app()
	args := []string{
		`{"pages":2,"limit":5}`,
		`{"project_id":"p","priority":1}`,
		`{"label":"READING","limit":10}`,
		`{"pages":1}`,
		`{"label":"later","priority":2,"pages":3}`,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := range 8 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := range 8 {
				if _, err := a.callTool(ctx, labelsUIRequest("UTC"), "todoist_labels", json.RawMessage(args[(i+j)%len(args)])); err != nil {
					errs <- err
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestLabelsUnicodeSimpleFoldAndJoiners(t *testing.T) {
	pages := map[string][]task{
		"": {
			{ID: "fold-s", Content: "A", Labels: []string{"ſtring"}},
			{ID: "fold-k1", Content: "B", Labels: []string{"Kelvin"}},
			{ID: "fold-k2", Content: "C", Labels: []string{"\u212aelvin"}},
			{ID: "zwnj", Content: "D", Labels: []string{"می\u200cخواهم"}},
			{ID: "plain", Content: "E", Labels: []string{"میخواهم"}},
			{ID: "zwsp", Content: "F", Labels: []string{"read\u200bing"}},
			{ID: "same", Content: "G", Labels: []string{"reading"}},
		},
	}
	f := newScriptedTodoist(t, pages, nil)
	f.setContext(nil, nil, nil)
	a := f.app()
	out, err := callLabels(t, a, `{"label":"string"}`)
	if err != nil || !strings.Contains(out, "matched: 1") || !strings.Contains(out, "- Task fold-s:") {
		t.Fatalf("long-s fold match: %v\n%s", err, out)
	}
	out, err = callLabels(t, a, `{"label":"kelvin"}`)
	if err != nil || !strings.Contains(out, "matched: 2") || !strings.Contains(out, "- Task fold-k1:") || !strings.Contains(out, "- Task fold-k2:") {
		t.Fatalf("kelvin fold match: %v\n%s", err, out)
	}
	// Zero-width space is removed before matching, so it groups with reading.
	out, err = callLabels(t, a, `{"label":"reading"}`)
	if err != nil || !strings.Contains(out, "matched: 2") || !strings.Contains(out, "- Task zwsp:") || !strings.Contains(out, "- Task same:") {
		t.Fatalf("zwsp cleaning: %v\n%s", err, out)
	}
	// ZWNJ is legitimate text and stays distinct.
	out, err = callLabels(t, a, `{"label":"\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645"}`)
	if err != nil || !strings.Contains(out, "matched: 1") || !strings.Contains(out, "- Task zwnj:") || strings.Contains(out, "- Task plain:") {
		t.Fatalf("zwnj exact match: %v\n%s", err, out)
	}
	summary, err := callLabels(t, a, `{}`)
	if err != nil || !strings.Contains(summary, "- می\u200cخواهم: 1 tasks") || !strings.Contains(summary, "- میخواهم: 1 tasks") ||
		!strings.Contains(summary, "- reading: 2 tasks") || strings.Contains(summary, "read\u200bing") {
		t.Fatalf("summary cleaning/joiner handling:\n%s", summary)
	}
}

func TestLabelsOutputStaysWithinRuneAndByteLimits(t *testing.T) {
	freezeNow(t)
	clearProxyEnv(t)
	longTitle := strings.Repeat("长", 500)
	longDesc := strings.Repeat("述", 200)
	longLabel := "lbl-" + strings.Repeat("标", 100)
	var tasks []task
	for i := range 60 {
		tasks = append(tasks, task{
			ID:          fmt.Sprintf("t-%02d", i),
			Content:     longTitle,
			Description: longDesc,
			Labels:      []string{"safe", fmt.Sprintf("%s-%02d", longLabel, i)},
		})
	}
	f := newScriptedTodoist(t, map[string][]task{"": tasks[:50], "p2": tasks[50:]}, map[string]string{"": "p2"})
	f.setContext([]project{{ID: "p", Name: strings.Repeat("项", 300)}}, nil, nil)
	a := f.app()
	out, err := callLabels(t, a, `{"label":"safe","limit":50}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > maxLabelOutputBytes || utf8.RuneCountInString(out) > maxLabelOutputRunes {
		t.Fatalf("label output is %d bytes and %d runes", len(out), utf8.RuneCountInString(out))
	}
	if !strings.HasSuffix(out, "…") {
		t.Fatalf("clipped label output should end with an ellipsis: %q", out[max(0, len(out)-20):])
	}
	summary, err := callLabels(t, a, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(summary) > maxLabelOutputBytes || utf8.RuneCountInString(summary) > maxLabelOutputRunes {
		t.Fatalf("summary output is %d bytes and %d runes", len(summary), utf8.RuneCountInString(summary))
	}
}

func TestLabelsEmptyScanReportsNoLabels(t *testing.T) {
	f := newScriptedTodoist(t, map[string][]task{"": {}}, nil)
	out, err := callLabels(t, f.app(), `{}`)
	if err != nil {
		t.Fatal(err)
	}
	want := "Todoist labels | project: all | priority: all | pages scanned: 1 | tasks scanned: 0 | matching tasks: 0 | overdue: 0 | due today: 0 | high priority: 0 | more tasks: no"
	if !strings.Contains(out, want) || !strings.Contains(out, "No labels found in the scanned tasks.") {
		t.Fatalf("empty scan:\n%s", out)
	}
}

func TestLabelsSortsOriginalNameOnLowercaseTie(t *testing.T) {
	// U+0130 and i share strings.ToLower "i" but remain distinct labels.
	items := []task{
		{ID: "t1", Content: "A", Labels: []string{"İ"}},
		{ID: "t2", Content: "B", Labels: []string{"i"}},
	}
	f := newScriptedTodoist(t, map[string][]task{"": items}, nil)
	out, err := callLabels(t, f.app(), `{}`)
	if err != nil {
		t.Fatal(err)
	}
	iIdx := strings.Index(out, "- i: 1 tasks")
	capIdx := strings.Index(out, "- İ: 1 tasks")
	if iIdx < 0 || capIdx < 0 || iIdx > capIdx {
		t.Fatalf("original-name tie-break failed: i=%d İ=%d\n%s", iIdx, capIdx, out)
	}
}

func TestClipOutputEnforcesRuneAndByteBoundaries(t *testing.T) {
	exactASCII := strings.Repeat("a", maxLabelOutputRunes)
	if got := clipOutput(exactASCII, maxLabelOutputRunes, maxLabelOutputBytes); got != exactASCII {
		t.Fatalf("exact ASCII boundary changed: %d bytes", len(got))
	}
	overASCII := exactASCII + "b"
	if got := clipOutput(overASCII, maxLabelOutputRunes, maxLabelOutputBytes); len(got) > maxLabelOutputBytes ||
		utf8.RuneCountInString(got) > maxLabelOutputRunes || !strings.HasSuffix(got, "…") {
		t.Fatalf("over ASCII clip = %d bytes, %d runes", len(got), utf8.RuneCountInString(got))
	}
	exactCJK := strings.Repeat("汉", maxLabelOutputBytes/3)
	if got := clipOutput(exactCJK, maxLabelOutputRunes, maxLabelOutputBytes); got != exactCJK {
		t.Fatalf("exact CJK boundary changed: %d bytes, %d runes", len(got), utf8.RuneCountInString(got))
	}
	overCJK := exactCJK + "汉"
	if got := clipOutput(overCJK, maxLabelOutputRunes, maxLabelOutputBytes); len(got) > maxLabelOutputBytes ||
		utf8.RuneCountInString(got) > maxLabelOutputRunes || !strings.HasSuffix(got, "…") {
		t.Fatalf("over CJK clip = %d bytes, %d runes", len(got), utf8.RuneCountInString(got))
	}
}

func TestLabelsSkipSecretAndMarkerLabelsWhenFiltering(t *testing.T) {
	clearProxyEnv(t)
	secretLabel := "secret-" + testToken
	splitSecret := "split-" + testToken[:4] + "\u200b" + testToken[4:]
	items := []task{
		{ID: "t1", Content: "Has reading", Labels: []string{"reading", secretLabel}},
		{ID: "t2", Content: "Only marker", Labels: []string{redactedMarker}},
		{ID: "t3", Content: "Only split secret", Labels: []string{splitSecret}},
		{ID: "t4", Content: "Plain reading", Labels: []string{"reading"}},
	}
	f := newScriptedTodoist(t, map[string][]task{"": items}, nil)
	f.setContext(nil, nil, nil)
	a := f.app()
	out, err := callLabels(t, a, `{"label":"reading"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 2") || !strings.Contains(out, "- Task t1:") || !strings.Contains(out, "- Task t4:") ||
		strings.Contains(out, "- Task t2:") || strings.Contains(out, "- Task t3:") {
		t.Fatalf("safe label filter matched wrong tasks:\n%s", out)
	}
	for _, bad := range []string{secretLabel, splitSecret, redactedMarker, "[redacted]"} {
		arg, _ := json.Marshal(map[string]string{"label": bad})
		if _, err := callLabels(t, a, string(arg)); err == nil {
			t.Fatalf("accepted secret or marker label %q", bad)
		}
	}
	// A task with only a marker label cannot be matched by any safe label.
	out, err = callLabels(t, a, `{"label":"marker"}`)
	if err != nil || !strings.Contains(out, "matched: 0") {
		t.Fatalf("marker label matched: %v\n%s", err, out)
	}
}

func TestLabelsLimitHintAtMaximumLimit(t *testing.T) {
	var summaryTasks, labelTasks []task
	for i := range 55 {
		summaryTasks = append(summaryTasks, task{ID: fmt.Sprintf("s%02d", i), Content: "T", Labels: []string{fmt.Sprintf("label-%02d", i)}})
		labelTasks = append(labelTasks, task{ID: fmt.Sprintf("l%02d", i), Content: "T", Labels: []string{"safe"}})
	}
	summaryPages := map[string][]task{"": summaryTasks[:50], "p2": summaryTasks[50:]}
	labelPages := map[string][]task{"": labelTasks[:50], "p2": labelTasks[50:]}
	next := map[string]string{"": "p2"}
	sf := newScriptedTodoist(t, summaryPages, next)
	lf := newScriptedTodoist(t, labelPages, next)

	out, err := callLabels(t, sf.app(), `{"limit":50}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Showing top 50 of 55 labels; narrow project_id or filters to see more.") {
		t.Fatalf("limit=50 summary hint:\n%s", out)
	}
	out, err = callLabels(t, sf.app(), `{"limit":49}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Showing top 49 of 55 labels; raise limit to see more.") {
		t.Fatalf("limit=49 summary hint:\n%s", out)
	}

	out, err = callLabels(t, lf.app(), `{"label":"safe","limit":50}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Showing first 50 of 55 matched tasks; narrow project_id or filters to see more.") {
		t.Fatalf("limit=50 label hint:\n%s", out)
	}
	out, err = callLabels(t, lf.app(), `{"label":"safe","limit":49}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Showing first 49 of 55 matched tasks; raise limit to see more.") {
		t.Fatalf("limit=49 label hint:\n%s", out)
	}
}
