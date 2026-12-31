package proto

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// reflectSession is a Session encoded the reflect way, as it was before appendSession: the reference.
type reflectSession Session

func (s reflectSession) MarshalJSON() ([]byte, error) {
	return json.Marshal(wireOf((*sessionJSON)(&s)))
}

func (s *reflectSession) MarshalJSONTo(enc *jsontext.Encoder) error {
	return jsonv2.MarshalEncode(enc, wireOf((*sessionJSON)(s)), json.DefaultOptionsV1())
}

// wireStrings are the strings every string field is tried with: escapes, HTML, unicode, line separators, bad UTF-8.
var wireStrings = []string{"plain", `say "hi" \ back/slash`, "<a href='x'>&amp;</a>", "\x00\x01\b\f\n\r\t\x1f\x7f end",
	"é 你好 😀 \u2028\u2029 \ufffd", "bad \xff \xed\xa0\x80 \xc3 \xe4\xbd", strings.Repeat("x", 600)}

// wireTimes are the times every time field is tried with; from the year 10000 on, ones the reflect encoder refuses.
var wireTimes = []time.Time{{}, time.Date(2026, 11, 9, 1, 2, 3, 0, time.UTC), time.Date(2026, 11, 9, 1, 2, 3, 4500, time.UTC),
	time.Date(2026, 1, 2, 3, 4, 5, 600, time.FixedZone("", 5*3600+30*60+7)), time.Unix(1700000000, 1).In(time.FixedZone("PST", -8*3600)),
	time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("", 24*3600-1)), time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC),
	time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(-1, 1, 1, 0, 0, 0, 0, time.UTC),
	time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("", 24*3600)), time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("", -25*3600))}

var timeType = reflect.TypeFor[time.Time]()

// wireSamples are the values a field of type t is tried with, besides its zero value.
func wireSamples(t *testing.T, ty reflect.Type) []reflect.Value {
	var out []reflect.Value
	add := func(v any) { out = append(out, reflect.ValueOf(v).Convert(ty)) }
	switch {
	case ty == reflect.TypeFor[OptionalBool]():
		add(BoolFalse)
		add(BoolTrue)
	case ty == reflect.TypeFor[TitleSource]():
		for _, source := range []TitleSource{TitleSourceUnknown, TitleSourceManual, TitleSourceAuto, TitleSourcePrompt, TitleSourceRuntime, 255} {
			add(source)
		}
	case ty == reflect.TypeFor[SessionSpaceRole]():
		for _, role := range []SessionSpaceRole{SessionSpaceOrdinary, SessionSpaceHome, 255} {
			add(role)
		}
	case ty == reflect.TypeFor[PermissionModeSet]():
		for _, set := range []PermissionModeSet{PermissionModeSetOf("default", "bypassPermissions"), PermissionModeSetOf("default"), 255} {
			add(set)
		}
	case ty == timeType:
		for _, tm := range wireTimes {
			add(tm)
		}
		return out
	case ty.Kind() == reflect.String:
		for _, s := range append([]string{""}, wireStrings...) {
			add(s)
		}
	case ty.Kind() == reflect.Bool:
		add(true)
	case ty.Kind() == reflect.Int || ty.Kind() == reflect.Int64:
		for _, n := range []int64{-7, 1 << 40, math.MaxInt64, math.MinInt64} {
			add(n)
		}
	case ty.Kind() == reflect.Int32:
		for _, n := range []int32{-7, 1 << 20, math.MaxInt32, math.MinInt32} {
			add(n)
		}
	case ty == reflect.TypeFor[UnixTime32]():
		for _, n := range []UnixTime32{1, 1700000000, math.MaxUint32} {
			add(n)
		}
	case ty.Kind() == reflect.Uint16:
		for _, n := range []uint16{1, 7, math.MaxUint16} {
			add(n)
		}
	case ty.Kind() == reflect.Pointer:
		for _, v := range append([]reflect.Value{reflect.Zero(ty.Elem())}, wireSamples(t, ty.Elem())...) {
			p := reflect.New(ty.Elem())
			p.Elem().Set(v)
			out = append(out, p)
		}
	case ty.Kind() == reflect.Slice:
		out = append(out, reflect.MakeSlice(ty, 0, 0))
		for _, v := range wireSamples(t, ty.Elem()) {
			out = append(out, reflect.Append(reflect.MakeSlice(ty, 0, 2), reflect.Zero(ty.Elem()), v))
		}
	case ty.Kind() == reflect.Map:
		out = append(out, reflect.MakeMap(ty))
		m := reflect.MakeMap(ty)
		for i, k := range []string{"b", "a", "é", "<k>", "", "A"} {
			m.SetMapIndex(reflect.ValueOf(k), reflect.ValueOf(wireStrings[i%len(wireStrings)]))
		}
		out = append(out, m)
	case ty.Kind() == reflect.Struct:
		out = append(out, wireFilled(t, ty))
	default:
		t.Fatalf("no samples for %s: add them here", ty)
	}
	return out
}

// wireFilled is a struct of type ty with every field set to a sample (the second, the first being an empty one where
// there is one).
func wireFilled(t *testing.T, ty reflect.Type) reflect.Value {
	v := reflect.New(ty).Elem()
	for i := range ty.NumField() {
		if ty.Field(i).IsExported() {
			s := wireSamples(t, ty.Field(i).Type)
			v.Field(i).Set(s[min(1, len(s)-1)])
		}
	}
	return v
}

// wireEncodings are the ways sessions are encoded: on their own (MarshalJSONTo), in a list (the legacy list), one at a
// time by an Encoder (the hub's push rows), in an interface (MarshalJSON); with encoding/json and json/v2, indented and
// not, escaping HTML and not.
var wireEncodings = []struct {
	name string
	enc  func(any) ([]byte, error)
}{
	{"json.Marshal", json.Marshal},
	{"json.MarshalIndent", func(v any) ([]byte, error) { return json.MarshalIndent(v, ">", "\t") }},
	{"Encoder", func(v any) ([]byte, error) {
		var b bytes.Buffer
		err := json.NewEncoder(&b).Encode(v)
		return b.Bytes(), err
	}},
	{"Encoder without HTML escaping, indented", func(v any) ([]byte, error) {
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		e.SetIndent("", "  ")
		err := e.Encode(v)
		return b.Bytes(), err
	}},
	{"json/v2", func(v any) ([]byte, error) { return jsonv2.Marshal(v) }},
	{"json/v2 multiline", func(v any) ([]byte, error) { return jsonv2.Marshal(v, jsontext.Multiline(true)) }},
	{"json/v2 keeping escapes", func(v any) ([]byte, error) { return jsonv2.Marshal(v, jsontext.PreserveRawStrings(true)) }},
	{"json/v2 keeping escapes, not escaping HTML, multiline", func(v any) ([]byte, error) {
		return jsonv2.Marshal(v, jsontext.PreserveRawStrings(true), jsontext.EscapeForHTML(false), jsontext.Multiline(true))
	}},
	{"json/v2 with encoding/json's options", func(v any) ([]byte, error) { return jsonv2.Marshal(v, json.DefaultOptionsV1()) }},
	{"json/v2 keeping escapes, spaced", func(v any) ([]byte, error) {
		return jsonv2.Marshal(v, jsontext.PreserveRawStrings(true), jsontext.SpaceAfterColon(true), jsontext.SpaceAfterComma(true))
	}},
	{"json/v2 keeping escapes, canonical numbers", func(v any) ([]byte, error) {
		return jsonv2.Marshal(v, jsontext.PreserveRawStrings(true), jsontext.CanonicalizeRawInts(true), jsontext.CanonicalizeRawFloats(true))
	}},
	{"json/v2 keeping escapes, reordering objects", func(v any) ([]byte, error) {
		return jsonv2.Marshal(v, jsontext.PreserveRawStrings(true), jsontext.ReorderRawObjects(true))
	}},
	{"json/v2 keeping escapes, with a marshaler", func(v any) ([]byte, error) {
		quoted := jsonv2.MarshalFunc(func(s string) ([]byte, error) { return []byte(`"~"`), nil })
		return jsonv2.Marshal(v, jsontext.PreserveRawStrings(true), jsonv2.WithMarshalers(quoted))
	}},
}

// checkWire encodes s and the same session the reflect way in each encoding and shape, and fails on any byte that
// differs, or an error one has and the other has not.
func checkWire(t *testing.T, what string, s Session) {
	t.Helper()
	r := reflectSession(s)
	want, wantErr := json.Marshal(&r)
	if got, ok := appendSession(nil, &s); ok != (wantErr == nil) || ok && !bytes.Equal(got, want) {
		t.Fatalf("%s, appendSession (each field of Session needs its line in session_wire.go):\n got %s (%v)\nwant %s (%v)",
			what, got, ok, want, wantErr)
	}
	shapes := []struct {
		name      string
		got, want any
	}{
		{"pointer", &s, &r},
		{"value", s, r},
		{"list", []Session{s, s}, []reflectSession{r, r}},
		{"in a map", map[string]any{"s": s}, map[string]any{"s": r}},
	}
	for _, e := range wireEncodings {
		for _, sh := range shapes {
			got, gotErr := e.enc(sh.got)
			want, wantErr := e.enc(sh.want)
			if (gotErr != nil) != (wantErr != nil) || !bytes.Equal(got, want) {
				t.Fatalf("%s, %s, %s:\n got %s (%v)\nwant %s (%v)", what, e.name, sh.name, got, gotErr, want, wantErr)
			}
		}
	}
}

// The hand-written encoder writes the reflect encoder's bytes: for every field of Session on its own, with each kind
// of value it can hold (empty, nil, escapes, unicode, bad UTF-8, times in other zones and out of range), for all of
// them at once, and for a busy machine's list. A field added to Session without its line in appendSession fails here.
func TestSessionWireMatchesReflect(t *testing.T) {
	if got := sessionLayout(); got != sessionWireLayout {
		t.Fatalf("Session's fields changed: give each new one its line in appendSession, then set sessionWireLayout to %#x", got)
	}
	if got := hierarchyLayout(); got != hierarchyWireLayout {
		t.Fatalf("SessionHierarchy's or SessionChildren's fields changed: give each new one its line in appendSession, "+
			"then set hierarchyWireLayout to %#x", got)
	}
	checkWire(t, "an empty session", Session{})
	ty := reflect.TypeFor[Session]()
	for i := range ty.NumField() {
		f := ty.Field(i)
		for n, v := range wireSamples(t, f.Type) {
			var s Session
			reflect.ValueOf(&s).Elem().Field(i).Set(v)
			checkWire(t, f.Name+" sample "+strconv.Itoa(n), s)
		}
	}
	// The nested values written by hand: every field of each, with each kind of value, in a list of them.
	for _, c := range []struct {
		name   string
		ty     reflect.Type
		layout uint64
		set    func(*Session, reflect.Value)
	}{
		{"backgroundWireLayout", reflect.TypeFor[BackgroundTask](), backgroundWireLayout, func(s *Session, v reflect.Value) {
			s.Background = []BackgroundTask{{}, v.Interface().(BackgroundTask)}
		}},
		{"subagentWireLayout", reflect.TypeFor[Subagent](), subagentWireLayout, func(s *Session, v reflect.Value) {
			s.Subagents = []Subagent{v.Interface().(Subagent), {}}
		}},
		{"workflowToolWireLayout", reflect.TypeFor[WorkflowTool](), workflowToolWireLayout, func(s *Session, v reflect.Value) {
			tool := v.Interface().(WorkflowTool)
			s.Subagents = []Subagent{{LastTool: &tool}}
		}},
	} {
		if got := typeLayout(c.ty); got != c.layout {
			t.Fatalf("%s's fields changed: give each new one its line in session_wire.go, then set %s to %#x", c.ty, c.name, got)
		}
		for i := range c.ty.NumField() {
			for n, v := range append([]reflect.Value{reflect.Zero(c.ty.Field(i).Type)}, wireSamples(t, c.ty.Field(i).Type)...) {
				x := reflect.New(c.ty).Elem()
				x.Field(i).Set(v)
				var s Session
				c.set(&s, x)
				checkWire(t, c.ty.Name()+"."+c.ty.Field(i).Name+" sample "+strconv.Itoa(n), s)
			}
		}
	}
	all := wireFilled(t, ty).Interface().(Session)
	all.UpdatedAt = wireTimes[3]
	checkWire(t, "every field set", all)
	var p struct {
		Sessions []Session `json:"sessions"`
	}
	if err := json.Unmarshal(sessionListJSON(t), &p); err != nil {
		t.Fatal(err)
	}
	for _, s := range p.Sessions {
		checkWire(t, "the listed "+s.SessionID, s)
	}
}

// A subagent's model and tokens (#5030) go out after its latest tool, each only when set, as the reflect encoder writes
// them (TestSessionWireMatchesReflect tries every value).
func TestSubagentWireModelAndTokens(t *testing.T) {
	s := Session{SessionID: "s1", Subagents: []Subagent{
		{ID: "a1", SessionID: "s1@a1", Steps: 12, LastTool: &WorkflowTool{Name: "Read", Summary: "Reading a.go"},
			Model: "claude-haiku-4-5", Tokens: 23456},
		{ID: "a2", SessionID: "s1@a2"},
	}}
	checkWire(t, "a subagent with its model and tokens", s)
	b, ok := appendSession(nil, &s)
	if !ok {
		t.Fatal("not written by hand")
	}
	for _, want := range []string{
		`"last_tool":{"name":"Read","summary":"Reading a.go"},"model":"claude-haiku-4-5","tokens":23456}`,
		`{"id":"a2","session_id":"s1@a2","running":false,"started_at":"0001-01-01T00:00:00Z","updated_at":"0001-01-01T00:00:00Z"}]`,
	} {
		if !bytes.Contains(b, []byte(want)) {
			t.Fatalf("%s\nhas no %s", b, want)
		}
	}
}

// appendWireString quotes every rune, and every byte that is not UTF-8, as encoding/json does.
func TestWireStringMatchesEncodingJSON(t *testing.T) {
	check := func(s string) {
		want, _ := json.Marshal(s)
		if got := appendWireString(nil, s); !bytes.Equal(got, want) {
			t.Fatalf("%q: %s, want %s", s, got, want)
		}
	}
	for r := rune(0); r <= utf8.MaxRune; r++ {
		check("a" + string(r) + "b")
	}
	for c := 0x80; c <= 0xff; c++ {
		check("a" + string([]byte{byte(c)}) + "b")
		check(string([]byte{0xe4, byte(c)}))
		check(string([]byte{0xf0, 0x9f, byte(c)}))
		check(string([]byte{0xed, byte(c), 0x80}))
	}
	for _, s := range wireStrings {
		check(s)
	}
}

// LogicalPlaceholder is manager-internal provenance and has json:"-": neither the hand-written nor reflect encoder emits it.
func TestLogicalPlaceholderStaysOffTheWire(t *testing.T) {
	b, ok := AppendSession(nil, &Session{SessionID: "s1", LogicalPlaceholder: true})
	if !ok || bytes.Contains(b, []byte("LogicalPlaceholder")) || bytes.Contains(b, []byte("logical_placeholder")) {
		t.Fatalf("internal placeholder escaped to the wire: %s", b)
	}
}

// background_stalled_since (#13744) goes out as RFC 3339, only when set, and reads back to the same second.
func TestBackgroundStalledSinceWire(t *testing.T) {
	at := time.Date(2026, 11, 23, 1, 2, 3, 0, time.UTC)
	s := Session{SessionID: "s1", BackgroundStalledSince: UnixTime32Of(at)}
	b, err := json.Marshal(&s)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"background_stalled_since":"2026-11-23T01:02:03Z"`)) {
		t.Fatalf("not on the wire: %s", b)
	}
	var back Session
	if err := json.Unmarshal(b, &back); err != nil || !back.BackgroundStalledSince.Time().Equal(at) {
		t.Fatalf("round trip: %v, %v", back.BackgroundStalledSince.Time(), err)
	}
	b, _ = json.Marshal(&Session{SessionID: "s1"})
	if bytes.Contains(b, []byte("background_stalled_since")) {
		t.Fatalf("an unset one is omitted: %s", b)
	}
}

func TestForegroundStalledSinceWire(t *testing.T) {
	const stamp = "2026-11-23T01:02:03Z"
	at := UnixTime32Of(time.Date(2026, 11, 23, 1, 2, 3, 0, time.UTC))
	s := Session{SessionID: "s1", Status: StatusWorking, ForegroundStalledSince: at}
	b, err := json.Marshal(&s)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"foreground_stalled_since":"`+stamp+`"`)) {
		t.Fatalf("wrong timestamp on the wire: %s", b)
	}
	var old struct {
		SessionID string `json:"session_id"`
		Status    string `json:"status"`
	}
	if err := json.Unmarshal(b, &old); err != nil || old.SessionID != s.SessionID || old.Status != s.Status {
		t.Fatalf("an older reader lost session fields: %+v, %v", old, err)
	}
	var decoded Session
	if err := json.Unmarshal(b, &decoded); err != nil || decoded.ForegroundStalledSince != at {
		t.Fatalf("round trip: %v, %v", decoded.ForegroundStalledSince, err)
	}
	var legacy Session
	if err := json.Unmarshal([]byte(`{"session_id":"s1","status":"working"}`), &legacy); err != nil || legacy.ForegroundStalledSince != 0 {
		t.Fatalf("new reader lost an older row: %v, %v", legacy.ForegroundStalledSince, err)
	}
	b, err = json.Marshal(&Session{SessionID: "s1", Status: StatusWorking})
	if err != nil || bytes.Contains(b, []byte("foreground_stalled_since")) {
		t.Fatalf("unset timestamp must be omitted: %s, %v", b, err)
	}
}

func TestSessionBackgroundUnreadRoundTrip(t *testing.T) {
	for _, decision := range []OptionalBool{BoolUnset, BoolFalse, BoolTrue} {
		s := Session{State: StateUnread, SessionID: "sample"}
		s.SetAgentIntroduced(true)
		s.ProjectBackgroundUnread(decision != BoolUnset, decision == BoolTrue)
		data, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		var decoded Session
		if err := json.Unmarshal(data, &decoded); err != nil || !decoded.AgentIntroduced() ||
			decoded.Hierarchy.BackgroundUnread != decision || bytes.Contains(data, []byte("background_unread")) != (decision != BoolUnset) {
			t.Fatalf("decision %v lost in %s: %v", decision, data, err)
		}
	}
}

func TestSessionAgentIntroducedRoundTrip(t *testing.T) {
	base := Session{SessionID: "s1"}
	copyRow := base
	copyRow.SetAgentIntroduced(true)
	if base.AgentIntroduced() || base.IsAgentIntroduced() || !copyRow.AgentIntroduced() || !copyRow.IsAgentIntroduced() {
		t.Fatal("copy-on-write SetAgentIntroduced failed")
	}
	checkWire(t, "agent_introduced session", copyRow)
	b, err := json.Marshal(copyRow)
	var decoded Session
	if err != nil || json.Unmarshal(b, &decoded) != nil || !decoded.AgentIntroduced() {
		t.Fatalf("round-trip failed: err=%v body=%s", err, b)
	}
	decoded.SetAgentIntroduced(false)
	if decoded.Hierarchy != nil || !(&Session{IsSubagent: true}).IsAgentIntroduced() || !(&Session{ParentSessionID: "p1"}).IsAgentIntroduced() {
		t.Fatal("clear/ancestry check failed")
	}
}

func TestSessionTopicSummaryRoundTrip(t *testing.T) {
	base := Session{SessionID: "conv-1", Assistant: true}
	if b, err := json.Marshal(base); err != nil || bytes.Contains(b, []byte("topic_summary")) {
		t.Fatalf("empty session must omit topic_summary: err=%v body=%s", err, b)
	}
	copyRow := base
	want := &ConversationTopicSummary{
		NeedsAction: 2,
		HandedOff:   1,
		Resolved:    3,
		Total:       6,
		Freshness:   "fresh",
		Version:     4,
	}
	copyRow.SetTopicSummary(want)
	want.NeedsAction = 99 // caller mutation must not affect the stored copy
	if base.TopicSummary() != nil {
		t.Fatal("copy-on-write SetTopicSummary mutated base row")
	}
	if got := copyRow.TopicSummary(); got == nil || got.NeedsAction != 2 || got.Total != 6 || got.Freshness != "fresh" || got.Version != 4 {
		t.Fatalf("unexpected topic summary on copyRow: %+v", got)
	}
	checkWire(t, "topic_summary session", copyRow)
	b, err := json.Marshal(copyRow)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Session
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.TopicSummary().Equal(&ConversationTopicSummary{
		NeedsAction: 2, HandedOff: 1, Resolved: 3, Total: 6, Freshness: "fresh", Version: 4,
	}) {
		t.Fatalf("decoded topic_summary = %+v", decoded.TopicSummary())
	}
	// Explicit zero needs_action on an existing board must still serialize "needs_action":0 (not omitted).
	zeroRow := Session{SessionID: "conv-2", Assistant: true}
	zeroRow.SetTopicSummary(&ConversationTopicSummary{NeedsAction: 0, Resolved: 2, Total: 2, Freshness: "fresh", Version: 2})
	zb, err := json.Marshal(zeroRow)
	if err != nil || !bytes.Contains(zb, []byte(`"needs_action":0`)) {
		t.Fatalf("existing board with 0 needs_action must serialize explicit zero: err=%v body=%s", err, zb)
	}
	decoded.SetTopicSummary(nil)
	if decoded.Hierarchy != nil {
		t.Fatalf("clearing TopicSummary should release empty Hierarchy: %+v", decoded.Hierarchy)
	}
}

func TestSessionLineageWireRoundTrip(t *testing.T) {
	plain := Session{SessionID: "plain-1", Title: "Own title"}
	pb, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	for _, omitted := range []string{`"origin"`, `"origin_ref"`, `"opened_by"`, `"parent_session_id"`, `"parent_machine_id"`, `"spawn_from"`} {
		if bytes.Contains(pb, []byte(omitted)) {
			t.Fatalf("plain session unexpectedly emitted %s: %s", omitted, pb)
		}
	}

	row := Session{
		SessionID:       "worker-1",
		Title:           "Own title",
		Origin:          "task",
		OriginRef:       "sched-42",
		OpenedBy:        "ext-alpha",
		ParentSessionID: "lead-1",
	}
	row.SetParentMachineID("box")
	checkWire(t, "non-assistant lineage session", row)
	b, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"origin":"task"`,
		`"origin_ref":"sched-42"`,
		`"opened_by":"ext-alpha"`,
		`"parent_session_id":"lead-1"`,
		`"parent_machine_id":"box"`,
	} {
		if !bytes.Contains(b, []byte(want)) {
			t.Fatalf("marshaled lineage session missing %s: %s", want, b)
		}
	}
	if bytes.Contains(b, []byte(`"assistant":true`)) || bytes.Contains(b, []byte(`"spawn_from"`)) {
		t.Fatalf("marshaled non-assistant lineage session had unexpected keys: %s", b)
	}
	var decoded Session
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Assistant || decoded.Title != "Own title" || decoded.Origin != "task" || decoded.OriginRef != "sched-42" || decoded.OpenedBy != "ext-alpha" || decoded.ParentSessionID != "lead-1" || decoded.ParentMachineID() != "box" || decoded.SpawnFrom != "" {
		t.Fatalf("decoded lineage session = %+v (pm=%q)", decoded, decoded.ParentMachineID())
	}
}

func TestSessionListedInAgentsWireRoundTrip(t *testing.T) {
	plain := Session{SessionID: "conv-plain", Assistant: true}
	pb, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(pb, []byte(`"listed_in_agents"`)) {
		t.Fatalf("plain assistant session unexpectedly emitted listed_in_agents: %s", pb)
	}

	moved := Session{SessionID: "conv-lark", Assistant: true, Origin: "lark_agent"}
	moved.SetListedInAgents(true)
	checkWire(t, "listed_in_agents session", moved)
	b, err := json.Marshal(moved)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"listed_in_agents":true`)) {
		t.Fatalf("marshaled moved session missing listed_in_agents: %s", b)
	}
	var decoded Session
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.IsListedInAgents() || !decoded.Assistant || decoded.Origin != "lark_agent" {
		t.Fatalf("decoded moved session = %+v (listed=%v)", decoded, decoded.IsListedInAgents())
	}
	decoded.SetListedInAgents(false)
	if decoded.IsListedInAgents() || decoded.Hierarchy != nil {
		t.Fatalf("clearing listed_in_agents should release empty hierarchy: %+v", decoded.Hierarchy)
	}
}

func TestSessionHiddenInAgentsWireRoundTrip(t *testing.T) {
	plain := Session{SessionID: "agent-plain"}
	pb, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(pb, []byte(`"hidden_in_agents"`)) {
		t.Fatalf("plain session unexpectedly emitted hidden_in_agents: %s", pb)
	}

	hidden := Session{SessionID: "agent-dispatched", StartedByPersona: true}
	hidden.SetHiddenInAgents(true)
	checkWire(t, "hidden_in_agents session", hidden)
	b, err := json.Marshal(hidden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"hidden_in_agents":true`)) {
		t.Fatalf("marshaled dispatched session missing hidden_in_agents: %s", b)
	}
	var decoded Session
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.IsHiddenInAgents() || !decoded.StartedByPersona {
		t.Fatalf("decoded dispatched session = %+v (hidden=%v)", decoded, decoded.IsHiddenInAgents())
	}
	decoded.SetHiddenInAgents(false)
	if decoded.IsHiddenInAgents() || decoded.Hierarchy != nil {
		t.Fatalf("clearing hidden_in_agents should release empty hierarchy: %+v", decoded.Hierarchy)
	}
}

func TestSessionRestartGoneWireRoundTrip(t *testing.T) {
	plain := Session{SessionID: "s1", Status: StatusInterrupted}
	pb, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(pb, []byte(`"restart_gone"`)) {
		t.Fatalf("plain interrupted session unexpectedly emitted restart_gone: %s", pb)
	}

	settled := plain
	settled.SetRestartGone(true)
	if plain.RestartGone() || !settled.RestartGone() {
		t.Fatal("copy-on-write SetRestartGone mutated base row or failed to set")
	}
	checkWire(t, "restart_gone session", settled)
	b, err := json.Marshal(settled)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"restart_gone":true`)) {
		t.Fatalf("marshaled session missing restart_gone: %s", b)
	}
	var decoded Session
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.RestartGone() || decoded.Status != StatusInterrupted {
		t.Fatalf("decoded session = %+v (restart_gone=%v)", decoded, decoded.RestartGone())
	}
	decoded.SetRestartGone(false)
	if decoded.RestartGone() || decoded.Hierarchy != nil {
		t.Fatalf("clearing restart_gone should release empty hierarchy: %+v", decoded.Hierarchy)
	}
}

func TestSessionNativeSuggestionPendingWireRoundTrip(t *testing.T) {
	plain := Session{SessionID: "s1", Status: StatusDone}
	pending := plain
	pending.SetNativeSuggestionPending(true)
	if plain.NativeSuggestionPending() || !pending.NativeSuggestionPending() {
		t.Fatal("copy-on-write SetNativeSuggestionPending mutated base row or failed to set")
	}
	checkWire(t, "native_suggestion_pending session", pending)
	b, err := json.Marshal(pending)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"native_suggestion_pending":true`)) {
		t.Fatalf("marshaled session missing native_suggestion_pending: %s", b)
	}
	var decoded Session
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.NativeSuggestionPending() {
		t.Fatalf("decoded session lost native_suggestion_pending: %+v", decoded)
	}
	decoded.SetNativeSuggestionPending(false)
	if decoded.NativeSuggestionPending() || decoded.Hierarchy != nil {
		t.Fatalf("clearing native_suggestion_pending should release empty hierarchy: %+v", decoded.Hierarchy)
	}
}

func TestProjectUnreadQuietMatrix(t *testing.T) {
	mk := func(intro bool) Session {
		s := Session{SessionID: "s1", State: StateUnread, Status: StatusDone}
		s.Hierarchy = &SessionHierarchy{AgentIntroduced: intro, ScheduledRun: true, RuntimeFollowup: true}
		return s
	}
	for _, tc := range []struct {
		name      string
		intro     bool
		selective bool
		quiet     bool
		promoted  bool
		want      OptionalBool
	}{
		{"quiet folds ordinary", false, false, true, false, BoolTrue},
		{"quiet folds introduced", true, false, true, false, BoolTrue},
		{"selective keeps handoff visible", true, true, false, false, BoolFalse},
		{"non-selective preserves broad mode", true, false, false, false, BoolUnset},
		{"promoted clears quiet on ordinary", false, true, true, true, BoolUnset},
		{"promoted overrides broad on introduced", true, false, true, true, BoolFalse},
	} {
		s := mk(tc.intro)
		s.ProjectUnreadQuiet(tc.selective, tc.quiet, tc.promoted)
		got := BoolUnset
		if s.Hierarchy != nil {
			if s.Hierarchy.ScheduledRun || s.Hierarchy.RuntimeFollowup {
				t.Errorf("%s: runtime hints not cleared", tc.name)
			}
			got = s.Hierarchy.BackgroundUnread
		}
		if got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSessionBotWireRoundTrip(t *testing.T) {
	plain := Session{SessionID: "plain-1"}
	pb, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(pb, []byte(`"bot"`)) {
		t.Fatalf("non-bot session unexpectedly emitted bot: %s", pb)
	}
	if plain.IsBot() || plain.Bot() != nil {
		t.Fatalf("non-bot session reported bot: %+v", plain.Bot())
	}

	home := plain
	in := &BotRef{ID: "bot-1", Name: "Helper", Home: true}
	home.SetBot(in)
	in.Name = "mutated" // caller mutation must not affect the stored copy
	if plain.IsBot() || plain.Bot() != nil {
		t.Fatal("copy-on-write SetBot mutated base row")
	}
	if !home.IsBot() || !home.Bot().Equal(&BotRef{ID: "bot-1", Name: "Helper", Home: true}) {
		t.Fatalf("unexpected bot on home row: %+v", home.Bot())
	}
	checkWire(t, "bot home session", home)
	hb, err := json.Marshal(home)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(hb, []byte(`"bot":{"id":"bot-1","name":"Helper","home":true}`)) {
		t.Fatalf("home bot wire mismatch: %s", hb)
	}
	var decoded Session
	if err := json.Unmarshal(hb, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.IsBot() || !decoded.Bot().Equal(&BotRef{ID: "bot-1", Name: "Helper", Home: true}) {
		t.Fatalf("decoded home bot = %+v", decoded.Bot())
	}

	side := Session{SessionID: "side-1"}
	side.SetBot(&BotRef{ID: "bot-1", Name: "Helper", Home: false})
	checkWire(t, "bot side session", side)
	sb, err := json.Marshal(side)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(sb, []byte(`"bot":{"id":"bot-1","name":"Helper","home":false}`)) {
		t.Fatalf("side bot wire mismatch: %s", sb)
	}
	side.SetBot(&BotRef{ID: "bot-1", Name: "Helper", Untitled: true, Blocked: true})
	checkWire(t, "bot chat nobody named", side)
	if ub, err := json.Marshal(side); err != nil || !bytes.Contains(ub, []byte(`"bot":{"id":"bot-1","name":"Helper","home":false,"untitled":true,"blocked":true}`)) {
		t.Fatalf("untitled bot chat: %s, %v", ub, err)
	}

	// Older clients ignore "bot" cleanly.
	var legacy struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(hb, &legacy); err != nil || legacy.SessionID != "plain-1" {
		t.Fatalf("older reader failed on bot row: %+v, %v", legacy, err)
	}

	// Malformed empty bot object must not classify an ordinary session as a bot.
	var emptyBot Session
	if err := json.Unmarshal([]byte(`{"session_id":"s2","bot":{"id":"","name":"","home":true}}`), &emptyBot); err != nil {
		t.Fatal(err)
	}
	if emptyBot.IsBot() || emptyBot.Bot() != nil {
		t.Fatalf("empty bot object must not mark session as bot: %+v", emptyBot.Bot())
	}

	decoded.SetBot(nil)
	if decoded.IsBot() || decoded.Hierarchy != nil {
		t.Fatalf("clearing bot should release empty Hierarchy: %+v", decoded.Hierarchy)
	}
}

// TestBotSessionsWireFixtures replays spec/fixtures/bot-sessions/cases.json through appendSession and the reflect
// reference encoder (checkWire), ensuring every bot and non-bot session row encodes bot, state, awaits_reply,
// unseen_result, and asks identically on the wire.
func TestBotSessionsWireFixtures(t *testing.T) {
	path := filepath.Join("..", "..", "..", "spec", "fixtures", "bot-sessions", "cases.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc struct {
		Version int `json:"version"`
		Cases   []struct {
			Name  string `json:"name"`
			Input struct {
				Row    json.RawMessage `json:"row"`
				SeenAt string          `json:"seen_at"`
			} `json:"input"`
			Expected struct {
				State        string  `json:"state"`
				AwaitsReply  bool    `json:"awaits_reply"`
				UnseenResult bool    `json:"unseen_result"`
				Asks         string  `json:"asks"`
				Bot          *BotRef `json:"bot"`
			} `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	if doc.Version != 1 || len(doc.Cases) == 0 {
		t.Fatalf("unexpected fixture header: version=%d cases=%d", doc.Version, len(doc.Cases))
	}
	for _, tc := range doc.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			var s Session
			if err := json.Unmarshal(tc.Input.Row, &s); err != nil {
				t.Fatalf("unmarshal input.row: %v", err)
			}
			if tc.Input.SeenAt != "" {
				seenAt, err := time.Parse(time.RFC3339Nano, tc.Input.SeenAt)
				if err != nil {
					t.Fatalf("parse seen_at: %v", err)
				}
				s.SeenAt = seenAt
			}
			s.State = tc.Expected.State
			s.AwaitsReply = tc.Expected.AwaitsReply
			s.UnseenResult = tc.Expected.UnseenResult
			s.Asks = tc.Expected.Asks
			if tc.Expected.Bot != nil {
				s.AsksRead = true
			}
			checkWire(t, tc.Name, s)

			wireBytes, ok := appendSession(nil, &s)
			if !ok {
				t.Fatalf("appendSession fell back to reflect encoder")
			}
			var wire map[string]any
			if err := json.Unmarshal(wireBytes, &wire); err != nil {
				t.Fatalf("unmarshal wire: %v", err)
			}
			if wire["state"] != tc.Expected.State {
				t.Errorf("wire state = %#v, want %q", wire["state"], tc.Expected.State)
			}
			if got, has := wire["awaits_reply"]; has != tc.Expected.AwaitsReply || (has && got != true) {
				t.Errorf("wire awaits_reply = (%#v, %v), want %v", got, has, tc.Expected.AwaitsReply)
			}
			if got, has := wire["unseen_result"]; has != tc.Expected.UnseenResult || (has && got != true) {
				t.Errorf("wire unseen_result = (%#v, %v), want %v", got, has, tc.Expected.UnseenResult)
			}
			if got, has := wire["asks"]; has != (tc.Expected.Asks != "") || (has && got != tc.Expected.Asks) {
				t.Errorf("wire asks = (%#v, %v), want %q", got, has, tc.Expected.Asks)
			}
			rawBot, hasBot := wire["bot"]
			if tc.Expected.Bot == nil {
				if hasBot {
					t.Errorf("wire emitted bot = %#v, want omitted", rawBot)
				}
			} else {
				botObj, ok := rawBot.(map[string]any)
				if !ok || len(botObj) != 3 ||
					botObj["id"] != string(tc.Expected.Bot.ID) ||
					botObj["name"] != tc.Expected.Bot.Name ||
					botObj["home"] != tc.Expected.Bot.Home {
					t.Errorf("wire bot = %#v, want %+v", rawBot, tc.Expected.Bot)
				}
			}
		})
	}
}
