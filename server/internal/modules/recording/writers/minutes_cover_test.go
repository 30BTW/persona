package writers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	ai "github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// longMeeting is a synthetic meeting of about 75 minutes: 460 caption lines spread evenly over it (as a meeting
// platform's captions are: start == end, no speakers), a new topic every 5 minutes, and in its last section a decision
// with a figure and an owner, and an action. Long enough to be noted in two parts and merged.
func longMeeting(start time.Time) RecordingUpload {
	const lines, seconds = 460, 75 * 60
	topics := []string{"storage migration", "alert routing", "on-call rota", "cache rollout", "index rebuild",
		"build pipeline", "test flakiness", "dashboards", "quota review", "compaction", "release train", "docs refresh",
		"capacity plan", "load tests", "default index"}
	var segs []RecordingSegment
	for i := range lines {
		at := float64(i) * seconds / lines
		topic := topics[min(int(at/300), len(topics)-1)]
		text := fmt.Sprintf("%s step %d ok.", topic, i%7+1)
		switch i {
		case 440:
			text = "Decision: the default index switches to the new format on Monday, p99 stays under 12 ms."
		case 450:
			text = "Cleo owns the capacity report end to end and sends it by Thursday."
		}
		segs = append(segs, RecordingSegment{Start: at, End: at, Text: text})
	}
	ended := start.Add(seconds * time.Second)
	return RecordingUpload{Revision: 1, StartedAt: start, EndedAt: &ended, Duration: seconds, Language: "en",
		Device: recordingwire.DeviceLark, Title: "Weekly storage sync", Segments: segs, Complete: true,
		Kind: recordingwire.RecordingMeeting}
}

var noteLineRe = regexp.MustCompile(`(?m)^- \[(\d+)\](?:〈([^〉]*)〉)? (.*)$`)

// partReply is a part's answer to its input user: a topic for each topic its lines name, two points each, and for the
// lines that carry one the decision and the action. upTo cuts the answer at that line (0: all of it).
func partReply(user string, upTo int) string {
	type topic struct {
		Title     string           `json:"title"`
		Points    []map[string]any `json:"points"`
		Decisions []map[string]any `json:"decisions,omitempty"`
		lines     []int
	}
	var topics []*topic
	var decisions, actions []map[string]any
	for _, m := range lineNumRe.FindAllStringSubmatchIndex(user, -1) {
		n, _ := strconv.Atoi(user[m[2]:m[3]])
		if upTo > 0 && n > upTo {
			break
		}
		rest := user[m[1]:]
		text := strings.TrimSpace(rest[:strings.IndexByte(rest+"\n", '\n')])
		switch {
		case strings.HasPrefix(text, "Decision:"):
			decisions = append(decisions, map[string]any{"text": "Default index switches on Monday, p99 under **12 ms**", "line": n})
			continue
		case strings.HasPrefix(text, "Cleo owns"):
			actions = append(actions, map[string]any{"who": "Cleo", "what": "Send the capacity report", "by": "Thursday", "line": n})
			continue
		}
		name := strings.SplitN(text, " step ", 2)[0]
		if len(topics) == 0 || topics[len(topics)-1].Title != name {
			topics = append(topics, &topic{Title: name})
		}
		t := topics[len(topics)-1]
		t.lines = append(t.lines, n)
	}
	for _, t := range topics {
		for _, n := range []int{t.lines[0], t.lines[len(t.lines)-1]} {
			t.Points = append(t.Points, map[string]any{"text": fmt.Sprintf("%s: line %d", t.Title, n), "line": n})
		}
	}
	if len(topics) > 0 {
		topics[len(topics)-1].Decisions = decisions
	}
	raw, _ := json.Marshal(map[string]any{"title": "Weekly storage sync", "topics": topics, "actions": actions})
	return string(raw)
}

// tokensModel is m keeping the longest answer each call may give.
type tokensModel struct {
	*funcModel
	max []int
}

func (m *tokensModel) JSONMax(ctx context.Context, system, user string, maxTokens int, out any) error {
	m.max = append(m.max, maxTokens)
	return m.funcModel.JSONMax(ctx, system, user, maxTokens, out)
}

// cappedMerge is how a model that keeps to the card's limits merges a long meeting (#28751): the first 10 topics
// discussed, at most 5 items each, and nothing from where the 11th starts on, actions and open questions included.
func cappedMerge(user string) string {
	type item struct {
		Text string `json:"text"`
		Line int    `json:"line"`
	}
	type note struct {
		section, title, text string
		line                 int
	}
	var notes []note
	section := ""
	for _, l := range strings.Split(user, "\n") {
		if i := strings.Index(l, "："); i > 0 && !strings.HasPrefix(l, "- ") {
			section = l[:i]
			continue
		}
		if m := noteLineRe.FindStringSubmatch(l); m != nil {
			n, _ := strconv.Atoi(m[1])
			notes = append(notes, note{section, m[2], m[3], n})
		}
	}
	// The topics in the order first discussed; the 11th and later are left out, and so is anything after the 11th
	// starts.
	first := map[string]int{}
	for _, n := range notes {
		if n.section == "要点" || n.section == "决定" {
			if f, ok := first[n.title]; !ok || n.line < f {
				first[n.title] = n.line
			}
		}
	}
	var order []string
	for title := range first {
		order = append(order, title)
	}
	slices.SortFunc(order, func(a, b string) int { return first[a] - first[b] })
	stop := math.MaxInt
	if len(order) > 10 {
		stop, order = first[order[10]], order[:10]
	}
	type topic struct {
		Title     string `json:"title"`
		Points    []item `json:"points"`
		Decisions []item `json:"decisions"`
	}
	var topics []*topic
	for _, title := range order {
		topics = append(topics, &topic{Title: cmpOr(title, "general")})
	}
	var actions, open []item
	for _, n := range notes {
		if n.line >= stop {
			continue
		}
		switch n.section {
		case "要点", "决定":
			x := topics[slices.Index(order, n.title)]
			if len(x.Points)+len(x.Decisions) == 5 {
				continue
			}
			if n.section == "决定" {
				x.Decisions = append(x.Decisions, item{n.text, n.line})
			} else {
				x.Points = append(x.Points, item{n.text, n.line})
			}
		case "待办":
			actions = append(actions, item{n.text, n.line})
		case "未决":
			open = append(open, item{n.text, n.line})
		}
	}
	var acts []map[string]any
	for _, a := range actions {
		acts = append(acts, map[string]any{"what": a.Text, "line": a.Line})
	}
	raw, _ := json.Marshal(map[string]any{"title": "Weekly storage sync", "headline": "The storage work moved on",
		"topics": topics, "actions": acts, "open": open})
	return string(raw)
}

func cmpOr(s, or string) string {
	if s == "" {
		return or
	}
	return s
}

// The minutes of a long meeting cover all of it (#28751): a merging call that keeps to the card's limits fills its
// topics with the first part and ends normally; the stretches it cites nothing of keep the parts' own items, the last
// section's decision (its figure bold) and action (with its owner and deadline) among them, under their part's topics
// on the summary card, and the log says which stretches. The merged minutes may be longer than a part's answer.
func TestMinutesLongMeetingKeepsItsEnd(t *testing.T) {
	var mu sync.Mutex
	model := &funcModel{f: func(n int, system, user string) (string, error) {
		if strings.Contains(system, "已经分段整理过") {
			return cappedMerge(user), nil
		}
		return partReply(user, 0), nil
	}}
	tokens := &tokensModel{funcModel: model}
	e := goldenEngine(t, tokens)
	var logs []string
	e.Logf = func(format string, args ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		mu.Unlock()
	}
	start := time.Date(2026, 11, 10, 19, 30, 0, 0, goldenZone)
	u := longMeeting(start)
	putRecording(t, e, recID, u, start.Add(2*time.Hour))
	if n := e.WriteMinutes(context.Background(), 1); n != 1 {
		t.Fatalf("wrote %d", n)
	}
	if len(model.calls) != 3 || !slices.Equal(tokens.max, []int{minutesTokens, minutesTokens, minutesMergeTokens}) {
		t.Fatalf("%d calls, want two parts and the merge; answers up to %v tokens", len(model.calls), tokens.max)
	}
	m, err := e.Store.ReadMinutes(recID)
	if err != nil {
		t.Fatal(err)
	}
	last := 0.0
	for _, p := range m.Points {
		last = max(last, p.At)
	}
	if end := u.Segments[len(u.Segments)-1].Start; last < end-5*60 {
		t.Errorf("the last point is at %.0f s of %.0f", last, end)
	}
	// Every 5 minutes of the meeting has a point.
	slots := map[int]bool{}
	for _, p := range m.Points {
		slots[coverSlot(p.At)] = true
	}
	for s := range coverSlot(u.Duration) {
		if !slots[s] {
			t.Errorf("no point between minute %d and %d", s*5, s*5+5)
		}
	}
	at := func(line int) float64 { return u.Segments[line-1].Start }
	if !slices.ContainsFunc(m.Decisions, func(d MinutesItem) bool { return d.At == at(441) && strings.Contains(d.Text, "12 ms") }) {
		t.Errorf("decisions %+v", m.Decisions)
	}
	if !slices.ContainsFunc(m.Actions, func(a MinutesAction) bool {
		return a.At == at(451) && a.Who == "Cleo" && a.By == "Thursday"
	}) {
		t.Errorf("actions %+v", m.Actions)
	}
	o := m.Overview
	if o == nil {
		t.Fatal("no summary card")
	}
	var bullets int
	var strong bool
	for _, g := range o.Groups {
		for _, tp := range g.Topics {
			for _, b := range tp.Bullets {
				bullets++
				if b.Decision && b.At == at(441) && slices.Contains(b.Strong, "12 ms") {
					strong = true
				}
			}
		}
	}
	if bullets != len(m.Points)+len(m.Decisions) || !strong {
		t.Errorf("card: %d bullets for %d points and %d decisions; the tail decision bold: %v", bullets, len(m.Points), len(m.Decisions), strong)
	}
	if !slices.ContainsFunc(logs, func(l string) bool {
		return strings.Contains(l, "left out what the parts noted at") && strings.Contains(l, "20:4")
	}) {
		t.Errorf("logs %q", logs)
	}
	checkOverview(t, m)
}

// A part's answer that stops well before the part's end is asked again for the rest of the part, as the same part,
// and both answers are merged (#28751); one that covers its part is not.
func TestMinutesPartStoppedEarly(t *testing.T) {
	var parts []string
	model := &funcModel{f: func(n int, system, user string) (string, error) {
		if strings.Contains(system, "已经分段整理过") {
			return mergeAll(user), nil
		}
		parts = append(parts, user)
		if n == 2 {
			return partReply(user, 360), nil // the second part (from line 302) stops at line 360, about minute 59 of 75
		}
		return partReply(user, 0), nil
	}}
	e := goldenEngine(t, model)
	start := time.Date(2026, 11, 10, 19, 30, 0, 0, goldenZone)
	u := longMeeting(start)
	putRecording(t, e, recID, u, start.Add(2*time.Hour))
	if n := e.WriteMinutes(context.Background(), 1); n != 1 {
		t.Fatalf("wrote %d", n)
	}
	if len(parts) != 3 {
		t.Fatalf("%d part calls, want 3", len(parts))
	}
	first := lineNumRe.FindStringSubmatch(parts[2])
	if first == nil || first[1] != "361" || !strings.Contains(parts[2], "这是第 2 / 2 段") {
		t.Errorf("asked again for:\n%.300s", parts[2])
	}
	m, err := e.Store.ReadMinutes(recID)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Decisions) != 1 || len(m.Actions) != 1 || m.Actions[0].Who != "Cleo" {
		t.Errorf("decisions %+v actions %+v", m.Decisions, m.Actions)
	}
}

// mergeAll is a merging call that keeps every note, each in its part's topic.
func mergeAll(user string) string {
	type item struct {
		Text string `json:"text"`
		Line int    `json:"line"`
	}
	topics := map[string]*struct {
		Title     string `json:"title"`
		Points    []item `json:"points"`
		Decisions []item `json:"decisions"`
	}{}
	var order []string
	var actions []map[string]any
	section := ""
	for _, l := range strings.Split(user, "\n") {
		if i := strings.Index(l, "："); i > 0 && !strings.HasPrefix(l, "- ") {
			section = l[:i]
			continue
		}
		m := noteLineRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		if section == "待办" {
			actions = append(actions, map[string]any{"who": "Cleo", "what": strings.TrimPrefix(m[3], "Cleo："), "by": "Thursday", "line": n})
			continue
		}
		title := cmpOr(m[2], "general")
		if topics[title] == nil {
			topics[title] = &struct {
				Title     string `json:"title"`
				Points    []item `json:"points"`
				Decisions []item `json:"decisions"`
			}{Title: title}
			order = append(order, title)
		}
		if section == "决定" {
			topics[title].Decisions = append(topics[title].Decisions, item{m[3], n})
		} else {
			topics[title].Points = append(topics[title].Points, item{m[3], n})
		}
	}
	var list []any
	for _, title := range order {
		list = append(list, topics[title])
	}
	raw, _ := json.Marshal(map[string]any{"title": "Weekly storage sync", "topics": list, "actions": actions})
	return string(raw)
}

// coverParts on its own: a merged answer that cites every stretch the parts cite, and read every note, is kept as it is; a bare stretch
// gains the parts' items there, joining the merged topic of the same title, else a topic of their own while the card
// has room (in the closest topic's group), else the closest topic; a decision, action or open question the merged
// answer words about the same way stays out; a merged item citing a line no note cites covers nothing; and read gains
// only the kept items' lines.
func TestCoverParts(t *testing.T) {
	lines := func(from, to int) []minutesLine {
		var out []minutesLine
		for n := from; n <= to; n++ {
			out = append(out, minutesLine{N: n, At: float64(n) * 60, Text: "line"})
		}
		return out
	}
	parse := func(s string) minutesAnswer {
		var a minutesAnswer
		if err := json.Unmarshal([]byte(s), &a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	parts := []partAnswer{
		{lines: lines(1, 20), ans: parse(`{"topics":[{"title":"Alpha","points":[{"text":"a1","line":1},{"text":"a2","line":12}]}],
		  "decisions":[{"text":"Ship **alpha** on Monday","line":13}]}`)},
		{lines: lines(21, 40), ans: parse(`{"topics":[{"title":"Beta","icon":"release","points":[{"text":"b1","line":26}],"decisions":[{"text":"keep beta","line":27}]},
		  {"title":"Alpha","points":[{"text":"a3","line":33}]}],
		  "actions":[{"who":"Cleo","what":"Send the report","line":38}],"open":[{"text":"Who reviews it?","line":39}]}`)},
	}
	merged := parse(`{"topics":[{"title":"Alpha","group":"Work","points":[{"text":"a","line":1}]},
	  {"title":"Gamma","group":"Other","points":[{"text":"g","line":24}]}],
	  "decisions":[{"text":"Ship alpha on Monday","line":2}],"open":[{"text":"x","line":40}]}`)
	read := []minutesLine{parts[0].lines[0], parts[1].lines[3]} // lines 1 and 24: what the notes cite (2 and 40 are not)
	got, gotRead, gaps := coverParts(merged, read, parts)
	// Minutes 10-14 (a2; the decision "Ship alpha" has the same words as a merged one) and 25-39 (b1, keep beta, a3, the
	// action, the open question) are bare; 0-4 and 20-24 are not; 40 is cited by nothing read.
	if len(gaps) != 2 || gaps[0].items != 1 || gaps[1].items != 5 {
		t.Errorf("gaps %+v", gaps)
	}
	titles := func() (out []string) {
		for _, tp := range got.Topics {
			var items []string
			for _, p := range tp.Points {
				items = append(items, p.Text)
			}
			for _, d := range tp.Decisions {
				items = append(items, "d:"+d.Text)
			}
			out = append(out, fmt.Sprintf("%s/%s/%s: %s", tp.Title, tp.Group, tp.Icon, strings.Join(items, ",")))
		}
		return out
	}
	want := []string{"Alpha/Work/: a,a2,a3", "Gamma/Other/: g", "Beta/Other/release: b1,d:keep beta"}
	if got := titles(); !slices.Equal(got, want) {
		t.Errorf("topics %q", got)
	}
	if len(got.Decisions) != 1 || len(got.Actions) != 1 || len(got.Open) != 2 {
		t.Errorf("decisions %+v actions %+v open %+v", got.Decisions, got.Actions, got.Open)
	}
	var ns []int
	for _, l := range gotRead {
		ns = append(ns, l.N)
	}
	if !slices.Equal(ns, []int{1, 12, 24, 26, 27, 33, 38, 39}) {
		t.Errorf("read %v", ns)
	}
	// Covered all over: nothing changes.
	full := parse(`{"topics":[{"title":"All","points":[{"text":"x","line":1},{"text":"y","line":12},{"text":"z","line":26},
	  {"text":"w","line":33},{"text":"v","line":38}]}]}`)
	var all []minutesLine
	for _, p := range parts {
		all = append(all, p.lines...)
	}
	if _, _, gaps := coverParts(full, all, parts); len(gaps) != 0 {
		t.Errorf("covered: gaps %+v", gaps)
	}
	// A note the merging call never read (the per-part cap left it out) comes back even where the merged answer cites
	// something, unless the merged answer has it in about the same words.
	unseen := []partAnswer{{lines: lines(1, 20), ans: parse(`{"topics":[{"title":"Alpha","points":[{"text":"a1","line":1},
	  {"text":"Read latency stays around **2.5 ms**","line":3},{"text":"The alpha rollout is on track.","line":4}]}]}`)}}
	got, gotRead, _ = coverParts(parse(`{"topics":[{"title":"Alpha","points":[{"text":"The alpha rollout is on track","line":1}]}]}`),
		read[:1], unseen)
	if pts := got.Topics[0].Points; len(pts) != 2 || pts[1].Text != "Read latency stays around **2.5 ms**" || len(gotRead) != 2 {
		t.Errorf("unseen notes: %+v, read %d lines", pts, len(gotRead))
	}
	// The same task for two people is two actions; for the same person (any case), or with nobody named, one.
	owners := []partAnswer{{lines: lines(1, 40), ans: parse(`{"actions":[{"who":"Bob","what":"Update the dashboard","line":31},
	  {"who":"alice","what":"Update the dashboard.","line":32},{"who":"","what":"update the dashboard","line":33}]}`)}}
	got, _, _ = coverParts(parse(`{"actions":[{"who":"Alice","what":"Update the dashboard","line":1}]}`), read, owners)
	var who []string
	for _, a := range got.Actions {
		who = append(who, a.Who)
	}
	if !slices.Equal(who, []string{"Alice", "Bob"}) {
		t.Errorf("actions for %q", who)
	}
	// A merged topic that keeps nothing (it cites a line no note carries) takes no room on the card until a kept item
	// joins it, and once the card is full a new title joins the closest topic (#28751).
	withBeta := minutesAnswer{}
	for i := range minutesTopics - 1 {
		withBeta.Topics = append(withBeta.Topics, answerTopic{Title: modelText(fmt.Sprint("T", i)), Points: []answerPoint{{Text: "x", Line: 1}}})
	}
	withBeta.Topics = append(withBeta.Topics, answerTopic{Title: "Beta", Points: []answerPoint{{Text: "y", Line: 2}}})
	betaGamma := []partAnswer{{lines: lines(1, 40), ans: parse(`{"topics":[{"title":"Beta","points":[{"text":"b","line":26}]},
	  {"title":"Gamma","points":[{"text":"c","line":33}]}]}`)}}
	got, gotRead, _ = coverParts(withBeta, read, betaGamma)
	titled := map[string]bool{}
	for _, tp := range got.Topics {
		for _, p := range tp.Points {
			if slices.ContainsFunc(gotRead, func(l minutesLine) bool { return l.N == int(p.Line) }) {
				titled[strings.ToLower(string(tp.Title))] = true
			}
		}
	}
	if len(titled) > minutesTopics || !titled["beta"] || len(got.Topics) != minutesTopics {
		t.Errorf("%d topics keep items, %d topics: %v", len(titled), len(got.Topics), titled)
	}
	// No room for another topic: the kept items join the closest one.
	crowded := minutesAnswer{}
	for i := range minutesTopics {
		crowded.Topics = append(crowded.Topics, answerTopic{Title: modelText(fmt.Sprint("T", i)), Points: []answerPoint{{Text: "x", Line: 1}}})
	}
	crowded.Topics[minutesTopics-1].Points = []answerPoint{{Text: "x", Line: 24}}
	got, _, _ = coverParts(crowded, read, parts)
	if len(got.Topics) != minutesTopics || len(got.Topics[minutesTopics-1].Points) != 3 || len(got.Topics[minutesTopics-1].Decisions) != 1 {
		t.Errorf("crowded: %d topics, the last %+v", len(got.Topics), got.Topics[minutesTopics-1])
	}
}

// partTail: the lines after the last one an answer cites, when they last 10 minutes or more and hold a quarter of the
// part's text.
func TestPartTail(t *testing.T) {
	var lines []minutesLine
	for n := 1; n <= 40; n++ {
		lines = append(lines, minutesLine{N: n, At: float64(n) * 60, Text: "some words said"})
	}
	answer := func(line int) minutesAnswer {
		return minutesAnswer{Topics: answerTopics{{Title: "t", Points: []answerPoint{{Text: "x", Line: modelLine(line)}}}}}
	}
	if tail := partTail(lines, answer(25)); len(tail) != 15 || tail[0].N != 26 {
		t.Errorf("stopped at 25: %d lines", len(tail))
	}
	for _, n := range []int{32, 40} { // 8 minutes left, or none
		if tail := partTail(lines, answer(n)); tail != nil {
			t.Errorf("stopped at %d: %d lines", n, len(tail))
		}
	}
	if tail := partTail(lines, minutesAnswer{}); tail != nil {
		t.Errorf("nothing cited: %d lines", len(tail))
	}
	// An action counts as much as a point; a debate's position too.
	a := minutesAnswer{Actions: []answerAction{{What: "x", Line: 38}}}
	if tail := partTail(lines, a); tail != nil {
		t.Errorf("action at 38: %d lines", len(tail))
	}
}

// spreadN keeps the first and the last and spreads the rest; sameText sees the same words in other marks and spaces,
// and never the same item in other figures.
func TestSpreadNAndSameText(t *testing.T) {
	s := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	for n, want := range map[int][]int{1: {1}, 2: {1, 10}, 3: {1, 5, 10}, 4: {1, 4, 7, 10}, 10: s, 12: s} {
		if got := spreadN(s, n); !slices.Equal(got, want) {
			t.Errorf("spreadN %d: %v", n, got)
		}
	}
	if spreadN(s, 0) != nil {
		t.Error("spreadN 0")
	}
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"Ship **alpha** on Monday", "ship alpha on Monday.", true},
		{"默认索引周一切换到新格式", "默认索引 **周一** 切换到新格式", true},
		{"Send the capacity report", "Review the on-call rota", false},
		{"Latency target **12 ms**", "Latency target 20 ms", false},
		{"decision 418", "decision 378", false},
		{"", "", false},
	} {
		if got := sameText(c.a, c.b) >= minutesSameText; got != c.same {
			t.Errorf("sameText(%q, %q) = %.2f", c.a, c.b, sameText(c.a, c.b))
		}
	}
}

// The minutes' attendees are who the meeting platform says joined, when it says (#28751): not the invite's rooms or
// people who never came, and not someone the model only heard named; the prompt gives the model the same people.
// Without that list the calendar's attendees and the people the transcript names are as before.
func TestMinutesAttendeesAreWhoJoined(t *testing.T) {
	m := &captureModel{reply: minutesReply}
	e := goldenEngine(t, m)
	now := time.Date(2026, 11, 10, 16, 0, 0, 0, goldenZone)
	start := time.Date(2026, 11, 10, 14, 0, 0, 0, goldenZone)
	texts := []string{"大家好，今天评审导出", "Ada 说导出超过 4 MB 的条目会被丢掉", "那这一版先保留上限", "Bo 你周五前补上回归测试", "上限按条还是按录音算还没定"} // i18n-ignore: transcript fixture
	joined := meetingUpload(1, start, texts...)
	joined.Device = recordingwire.DeviceLark
	joined.Calendar = &recordingwire.RecordingCalendar{Title: "Export review", Attendees: []string{"Ada", "Room 4F-12", "Cy"}}
	joined.Capture = &recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark, MeetingID: "70001", Participants: []string{" Ada ", "Dana", "Ada", ""}}
	putRecording(t, e, recID, joined, now)
	if n := e.WriteMinutes(context.Background(), 1); n != 1 {
		t.Fatalf("wrote %d", n)
	}
	user := m.calls[0][1]
	if !strings.Contains(user, "实际参会的人（会议记录）：Ada、Dana\n") || strings.Contains(user, "日历上的参会人") { // i18n-ignore: the prompt's words
		t.Errorf("prompt:\n%s", user)
	}
	got, err := e.Store.ReadMinutes(recID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Attendees, []string{"Ada", "Dana"}) {
		t.Errorf("attendees %q", got.Attendees)
	}
	// The action's owner is still named from the transcript.
	if len(got.Actions) == 0 || got.Actions[0].Who != "Bo" {
		t.Errorf("actions %+v", got.Actions)
	}
	m.calls = nil
	invited := meetingUpload(1, start.Add(3*time.Hour), texts...)
	invited.Calendar = &recordingwire.RecordingCalendar{Title: "Export review", Attendees: []string{"Ada", "Cy"}}
	putRecording(t, e, recID2, invited, now.Add(4*time.Hour))
	if n := e.WriteMinutes(context.Background(), 1); n != 1 {
		t.Fatalf("wrote %d", n)
	}
	if got, _ := e.Store.ReadMinutes(recID2); got == nil || !slices.Equal(got.Attendees, []string{"Ada", "Cy", "Bo"}) {
		t.Errorf("calendar attendees %+v", got)
	}
}

// A meeting read in one call whose answer stops well before its end has the rest asked for as part 2 of 2, then both
// merged (#28751). A rest whose answer can't be used (refused) leaves the first answer as the minutes; a rest or a
// merge that can't be had now (the gateway overloaded) leaves the minutes pending for a later round, as any part does,
// rather than storing them without their end.
func TestMinutesOneCallStoppedEarly(t *testing.T) {
	overloaded := errors.New("ai: HTTP 503: overloaded")
	for _, c := range []struct {
		name            string
		restErr, mrgErr error
		calls           int
		wrote           bool
		tail            bool
	}{
		{"merged", nil, nil, 3, true, true},
		{"rest refused", ai.ErrRefused, nil, 2, true, false},
		{"rest unreachable", overloaded, nil, 2, false, false},
		{"merge unreachable", nil, overloaded, 3, false, false},
	} {
		var users []string
		model := &funcModel{f: func(n int, system, user string) (string, error) {
			users = append(users, user)
			switch {
			case strings.Contains(system, "已经分段整理过"): // i18n-ignore: the merging prompt's words
				if c.mrgErr != nil {
					return "", c.mrgErr
				}
				return mergeAll(user), nil
			case n == 1:
				return partReply(user, 40), nil // stops at minute 6 of 20
			case c.restErr != nil:
				return "", c.restErr
			}
			return partReply(user, 0), nil
		}}
		e := goldenEngine(t, model)
		start := time.Date(2026, 11, 10, 19, 30, 0, 0, goldenZone)
		u := longMeeting(start)
		u.Segments = u.Segments[:120] // 20 minutes at 10 s a line: one call
		for i := range u.Segments {
			u.Segments[i].Start, u.Segments[i].End = float64(i*10), float64(i*10)
		}
		u.Segments[110].Text = "Cleo owns the capacity report end to end and sends it by Thursday."
		u.Duration = 1200
		putRecording(t, e, recID, u, start.Add(2*time.Hour))
		if n := e.WriteMinutes(context.Background(), 1); (n == 1) != c.wrote {
			t.Fatalf("%s: wrote %d", c.name, n)
		}
		if len(users) != c.calls || !strings.Contains(users[1], "这是第 2 / 2 段") || lineNumRe.FindStringSubmatch(users[1])[1] != "41" { // i18n-ignore: the prompt's words
			t.Fatalf("%s: %d calls", c.name, len(users))
		}
		if !c.wrote {
			if r := recordingNow(t, e, recID); r.MinutesState != MinutesPending || r.MinutesFails != 0 {
				t.Errorf("%s: %q after %d unusable answers", c.name, r.MinutesState, r.MinutesFails)
			}
			continue
		}
		m, err := e.Store.ReadMinutes(recID)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(m.Actions) == 1 && m.Actions[0].Who == "Cleo"; got != c.tail {
			t.Errorf("%s: actions %+v", c.name, m.Actions)
		}
	}
}

// A merging call whose answer can't be used even with fewer notes (cut off at its output limit) leaves the minutes
// to the parts' own answers instead of none (#28751), their topics on the card when they fit; another unusable answer
// (refused) does so only at the last try, the earlier ones counted as before; a merge that can't be reached (an HTTP
// error) still leaves the minutes pending.
func TestMinutesMergeUnusableKeepsTheParts(t *testing.T) {
	for _, mergeErr := range []error{fmt.Errorf("%w (max_tokens 6000)", ai.ErrTruncated), ai.ErrRefused, errors.New("ai: HTTP 503: overloaded")} {
		var merges int
		model := &funcModel{f: func(n int, system, user string) (string, error) {
			if strings.Contains(system, "已经分段整理过") { // i18n-ignore: the merging prompt's words
				merges++
				return "", mergeErr
			}
			return partReply(user, 0), nil
		}}
		e := goldenEngine(t, model)
		var logs []string
		e.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
		start := time.Date(2026, 11, 10, 19, 30, 0, 0, goldenZone)
		u := longMeeting(start)
		putRecording(t, e, recID, u, start.Add(2*time.Hour))
		wrote := e.WriteMinutes(context.Background(), 1)
		switch {
		case errors.Is(mergeErr, ai.ErrRefused):
			for try := 2; try <= minutesTries && wrote == 0; try++ {
				if r := recordingNow(t, e, recID); r.MinutesState != MinutesPending || r.MinutesFails != try-1 {
					t.Fatalf("refused, try %d: %q after %d unusable answers", try, r.MinutesState, r.MinutesFails)
				}
				wrote = e.WriteMinutes(context.Background(), 1)
			}
			if wrote != 1 || merges != minutesTries {
				t.Fatalf("refused: wrote %d after %d merges", wrote, merges)
			}
		case !errors.Is(mergeErr, ai.ErrTruncated):
			if wrote != 0 || recordingNow(t, e, recID).MinutesState != MinutesPending {
				t.Errorf("%v: wrote %d", mergeErr, wrote)
			}
			continue
		case wrote != 1 || merges != 2:
			t.Fatalf("wrote %d after %d merges", wrote, merges)
		}
		m, err := e.Store.ReadMinutes(recID)
		if err != nil {
			t.Fatal(err)
		}
		last := 0.0
		for _, p := range m.Points {
			last = max(last, p.At)
		}
		// 15 topics are more than the card takes: the minutes are the lists, as before the card (#6563).
		if last < u.Segments[len(u.Segments)-1].Start-5*60 || len(m.Decisions) != 1 || len(m.Actions) != 1 || m.Overview != nil {
			t.Errorf("last point at %.0f s, decisions %+v, actions %+v, card %v", last, m.Decisions, m.Actions, m.Overview != nil)
		}
		if !slices.ContainsFunc(logs, func(l string) bool { return strings.Contains(l, "the parts' own notes are the minutes") }) {
			t.Errorf("logs %q", logs)
		}
	}
}

// A merging call whose answer cites none of the notes (an unrelated or made-up one) is unusable, not a frame to fill
// in from the parts: the first two tries count as before, and the last leaves the minutes to the parts' own answers,
// without the made-up headline or title (#28751).
func TestMinutesMergeCitesNothing(t *testing.T) {
	model := &funcModel{f: func(n int, system, user string) (string, error) {
		if strings.Contains(system, "已经分段整理过") { // i18n-ignore: the merging prompt's words
			return `{"title":"Made up","headline":"A made-up headline","topics":[{"title":"Bogus","points":[{"text":"fake","line":9999}]}]}`, nil
		}
		return partReply(user, 0), nil
	}}
	e := goldenEngine(t, model)
	start := time.Date(2026, 11, 10, 19, 30, 0, 0, goldenZone)
	u := longMeeting(start)
	u.Title = ""
	putRecording(t, e, recID, u, start.Add(2*time.Hour))
	for try := 1; try < minutesTries; try++ {
		if n := e.WriteMinutes(context.Background(), 1); n != 0 {
			t.Fatalf("try %d: wrote %d", try, n)
		}
		if r := recordingNow(t, e, recID); r.MinutesState != MinutesPending || r.MinutesFails != try {
			t.Fatalf("try %d: %q after %d unusable answers", try, r.MinutesState, r.MinutesFails)
		}
	}
	if n := e.WriteMinutes(context.Background(), 1); n != 1 {
		t.Fatalf("last try: wrote %d", n)
	}
	m, err := e.Store.ReadMinutes(recID)
	if err != nil {
		t.Fatal(err)
	}
	if m.ModelTitle == "Made up" || m.Overview != nil && m.Overview.Headline != "" || len(m.Decisions) != 1 || len(m.Actions) != 1 {
		t.Errorf("title %q model title %q card %+v decisions %+v actions %+v", m.Title, m.ModelTitle, m.Overview, m.Decisions, m.Actions)
	}
	for _, p := range m.Points {
		if p.Text == "fake" {
			t.Errorf("a made-up point: %+v", p)
		}
	}
}

// Each capture upload says who joined as the capture knows it then: a room named before it was known as one is gone
// from the stored participants once a later upload leaves it out, even when nobody else is left (#28751).
func TestCaptureParticipantsAreReplaced(t *testing.T) {
	e := goldenEngine(t, &funcModel{f: func(int, string, string) (string, error) { return "{}", nil }})
	start := time.Date(2026, 11, 10, 19, 30, 0, 0, goldenZone)
	for rev, participants := range [][]string{{"Room 4F-12"}, nil} {
		u := meetingUpload(int64(rev+1), start, "first line")
		u.Complete, u.EndedAt = false, nil
		u.Device = recordingwire.DeviceLark
		u.Capture = &recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark, MeetingID: "70001", Participants: participants}
		putRecording(t, e, recID, u, start.Add(time.Minute))
		m, _, err := e.MeetingRead(recID)
		if err != nil {
			t.Fatal(err)
		}
		if m.Capture == nil || !slices.Equal(m.Capture.Participants, participants) {
			t.Errorf("revision %d: capture %+v", rev+1, m.Capture)
		}
	}
}

// An empty merged topic without a group, taken up by an item kept from a part, joins the group of the merged topic
// closest in time, so a grouped summary card keeps its named groups (#28751).
func TestCoverPartsGroupsARevivedTopic(t *testing.T) {
	var lines []minutesLine
	for n := 1; n <= 40; n++ {
		lines = append(lines, minutesLine{N: n, At: float64(n) * 60, Text: "line"})
	}
	var merged, part minutesAnswer
	if err := json.Unmarshal([]byte(`{"title":"t","topics":[
	  {"title":"A1","group":"Work","points":[{"text":"a1","line":1}]},{"title":"A2","group":"Work","points":[{"text":"a2","line":5}]},
	  {"title":"B1","group":"Other","points":[{"text":"b1","line":24}]},{"title":"B2","group":"Other","points":[{"text":"b2","line":28}]},
	  {"title":"Beta","points":[{"text":"no note says this","line":99}]}]}`), &merged); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"topics":[{"title":"Beta","points":[{"text":"beta","line":33}]}]}`), &part); err != nil {
		t.Fatal(err)
	}
	read := []minutesLine{lines[0], lines[4], lines[23], lines[27]} // what the notes cite
	got, gotRead, _ := coverParts(merged, read, []partAnswer{{lines: lines, ans: part}})
	if g := string(got.Topics[4].Group); g != "Other" {
		t.Errorf("Beta's group %q", g)
	}
	e := goldenEngine(t, &funcModel{})
	r := &Recording{ID: recID, StartedAt: time.Date(2026, 11, 10, 14, 0, 0, 0, goldenZone), Duration: 2400}
	m, err := e.eng().buildMinutes(r, got, gotRead, goldenZone, i18n.En)
	if err != nil {
		t.Fatal(err)
	}
	if gs := groupsOf(m.Overview); !slices.Equal(gs, []string{"Work: A1, A2", "Other: B1, B2, Beta"}) {
		t.Errorf("groups %q", gs)
	}
}
