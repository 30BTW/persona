package projection

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const (
	otherID    = "todo_00000000000000aa"
	otherTitle = "Quarterly blood results"
	shownID    = "todo_00000000000000bb"
	goneID     = "todo_00000000000000cc"
)

func namesForTest() Names {
	return NamesWithout(map[string]string{otherID: otherTitle}, []string{goneID, "todo_handoff"}, nil, nil, "Related to-do")
}

// told is what the reader gets of answer, its keys sorted, with single quotes for double ones on both sides.
func told(t *testing.T, n Names, answer string) string {
	t.Helper()
	raw, err := n.Answer([]byte(strings.ReplaceAll(answer, "'", `"`)))
	if err != nil {
		t.Fatalf("%s: %v", answer, err)
	}
	var v any
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	sorted, _ := json.Marshal(v)
	return strings.ReplaceAll(string(sorted), `"`, "'")
}

// What is left of an answer reads as it was built: its keys in their order, its numbers and its last line as they were.
func TestAnswerKeepsTheRestAsItWas(t *testing.T) {
	const answer = `{"z":1.50,"todo":{"b":"<x>","part_of":"` + otherID + `","after":["` + otherID + `"],"a":[],"n":12345678901234567890},"c":null}` + "\n"
	const want = `{"z":1.50,"todo":{"b":"\u003cx\u003e","a":[],"n":12345678901234567890},"c":null}` + "\n"
	if raw, err := namesForTest().Answer([]byte(answer)); err != nil || string(raw) != want {
		t.Errorf("got %s, %v, want %s", raw, err, want)
	}
}

// A row that names no such to-do keeps its bytes, whatever another gives up.
func TestAnswerTouchesOnlyTheRowsThatNameOne(t *testing.T) {
	const kept = `{"id":"` + shownID + `",  "title" : "Kept <as it is>","n":1.0}`
	raw, err := namesForTest().Answer([]byte(`{"todos":[` + kept + `,{"id":"todo_00000000000000dd","part_of":"` + otherID + `","z":1,"a":2}],"counts":{"open":2}}` + "\n"))
	if want := `{"todos":[` + kept + `,{"id":"todo_00000000000000dd","z":1,"a":2}],"counts":{"open":2}}` + "\n"; err != nil || string(raw) != want {
		t.Errorf("got %s, %v, want %s", raw, err, want)
	}
}

func TestAnswerLeavesOutTheTodosItsReaderIsNotShown(t *testing.T) {
	for _, tc := range []struct{ what, answer, want string }{
		{"an id a field holds", `{'part_of':'` + otherID + `','split_from':'` + shownID + `'}`, `{'split_from':'` + shownID + `'}`},
		{"an id no to-do is kept under", `{'covered_by':'` + goneID + `','after':['` + goneID + `']}`, `{'after':[]}`},
		{"a field added later", `{'x':{'new_field':'` + otherID + `','new_line':'after ` + otherTitle + `'}}`, `{'x':{'new_line':'after Related to-do'}}`},
		{"a list of ids", `{'after':['` + otherID + `','` + shownID + `']}`, `{'after':['` + shownID + `']}`},
		{"a list that counts", `{'prerequisite_blockers':['` + otherID + `','` + shownID + `']}`, `{'prerequisite_blockers':['','` + shownID + `']}`},
		{"a gate that was passed", `{'a':'` + otherID + `','prerequisite_blockers':[]}`, `{'prerequisite_blockers':[]}`},
		{"a queue with a pull request in it", `{'queue':{'blockers':['` + otherID + `','https://example.com/pull/1']}}`, `{'queue':{'blockers':['','https://example.com/pull/1']}}`},
		{"a prerequisite", `{'prerequisites':[{'todo_id':'` + otherID + `','title':'` + otherTitle + `','done':false}]}`, `{'prerequisites':[{'done':false,'title':'Related to-do','todo_id':''}]}`},
		{"a blocker", `{'active_blockers':[{'id':'b1','target_ref':'` + otherID + `','target_title':'Renamed','target_status':'open'}]}`,
			`{'active_blockers':[{'id':'b1','target_ref':'','target_status':'','target_title':'Related to-do'}]}`},
		{"work that may overlap", `{'overlaps':[{'task_index':0,'todo_id':'` + otherID + `','todo_title':'Renamed','todo_url':'https://hub.example/#/todos/` + otherID + `'}]}`,
			`{'overlaps':[{'task_index':0,'todo_id':'','todo_title':'Related to-do','todo_url':''}]}`},
		{"an entry about it", `{'log':[{'todo_id':'` + otherID + `','title_from':'Old name','change':'Words of its own'},{'todo_id':'` + shownID + `'}]}`, `{'log':[{'todo_id':'` + shownID + `'}]}`},
		{"a to-do no longer kept, elsewhere", `{'log':[{'todo_id':'` + goneID + `','title_from':'Old name'}],'placement':{'task_id':'` + goneID + `'}}`, `{'log':[{'title_from':'Old name','todo_id':'` + goneID + `'}],'placement':{'task_id':'` + goneID + `'}}`},
		{"a hand-off to a to-do no longer kept", `{'todo':{'parked':{'handoff':{'todo_id':'` + goneID + `','title':'Old name'},'reason':'Waiting for Old name to check it'}}}`,
			`{'todo':{'parked':{'handoff':{'title':'Related to-do','todo_id':''},'reason':'Waiting for Old name to check it'}}}`},
		{"a title it had before", `{'todo':{'parked':{'handoff':{'todo_id':'` + otherID + `','title':'Old name'},'reason':'Waiting for Old name to check it'}}}`,
			`{'todo':{'parked':{'handoff':{'title':'Related to-do','todo_id':''},'reason':'Waiting for Related to-do to check it'}}}`},
		{"what a wait was reported for", `{'todo':{'wait_state':{'wait_target':{'ref':'` + otherID + `','summary':'The old ledger'},'reason':'The old ledger is not done'}}}`,
			`{'todo':{'wait_state':{'reason':'Related to-do is not done','wait_target':{'ref':'','summary':'Related to-do'}}}}`},
		{"a word a wait was reported for", `{'todo':{'wait_state':{'wait_target':{'ref':'` + otherID + `','summary':'Review'},'reason':'Review the draft'}}}`,
			`{'todo':{'wait_state':{'reason':'Review the draft','wait_target':{'ref':'','summary':'Related to-do'}}}}`},
		{"a question of its own about it", `{'todo':{'question':{'id':'dec_1','todo_id':'` + otherID + `','title':'Which form?','background':'Which form? It is due'}}}`,
			`{'todo':{'question':{'background':'Which form? It is due','id':'dec_1','title':'Which form?','todo_id':''}}}`},
		{"a card about it", `{'interactions':[{'id':'ix_1','todo_id':'` + otherID + `','task_title':'` + otherTitle + `','summary':'Which form?'}]}`, `{'interactions':[{'id':'ix_1','summary':'Which form?','task_title':'Related to-do','todo_id':''}]}`},
		{"how it ended", `{'brief':{'goal':'x','result':{'todo_id':'` + otherID + `','verdict':'accepted'}}}`, `{'brief':{'goal':'x'}}`},
		{"a map by to-do", `{'by_todo':{'` + otherID + `':{'choice':'Yes'},'` + shownID + `':1}}`, `{'by_todo':{'` + shownID + `':1}}`},
		{"a wait's target", `{'wait_state':{'target':{'ref':'` + otherID + `','summary':'Anything it says'}}}`, `{'wait_state':{'target':{'ref':'','summary':'Related to-do'}}}`},
		{"who keeps a workspace", `{'workspace_wait':{'owner_id':'` + otherID + `','owner_title':'Renamed','path':'/work/` + otherID + `'}}`, `{'workspace_wait':{'owner_title':'Related to-do','path':'/work/Related to-do'}}`},
		{"a line's words", `{'line':{'key':'superseded','args':{'todo_id':'` + otherID + `','todo_title':'` + otherTitle + `'}}}`, `{'line':{'args':{'todo_id':'','todo_title':'Related to-do'},'key':'superseded'}}`},
		{"a sentence", `{'reason':'Waiting for ` + otherTitle + ` (` + otherID + `) to check it'}`, `{'reason':'Waiting for Related to-do (Related to-do) to check it'}`},
		{"a sentence that cuts the title short", `{'part_of':'` + otherID + `','reason':'Waiting for Quarterly blo…, then the rest'}`, `{'reason':'Waiting for Related to-do…, then the rest'}`},
		{"a longer word", `{'part_of':'` + otherID + `','reason':'Quarterly blood resultset'}`, `{'reason':'Quarterly blood resultset'}`},
		{"what the owner wrote of the row", `{'a':'` + otherID + `','title':'After ` + otherTitle + `','notes':'See ` + otherID + `'}`, `{'notes':'See ` + otherID + `','title':'After ` + otherTitle + `'}`},
		{"the title of a plan's task", `{'continues':'` + otherID + `','prompt':'Go on','title':'` + otherTitle + `'}`, `{'prompt':'Go on','title':'` + otherTitle + `'}`},
		{"the title of something else", `{'todo':{'part_of':'` + otherID + `','links':[{'title':'` + otherTitle + `','url':'https://example.com'}]}}`, `{'todo':{'links':[{'title':'Related to-do','url':'https://example.com'}]}}`},
		{"a report with a link in it", `{'text':'See https://example.com for ` + otherID + ` now'}`, `{'text':'See https://example.com for Related to-do now'}`},
		{"the to-do a plan is to make", `{'placement':{'task_id':'` + goneID + `'},'reserved_todo_id':'` + goneID + `','x':'` + otherID + `'}`, `{'placement':{'task_id':'` + goneID + `'},'reserved_todo_id':'` + goneID + `'}`},
		{"the to-do a plan takes up again", `{'reserved_todo_id':'` + otherID + `'}`, `{}`},
		{"a kind that starts as an id does", `{'a':'` + otherID + `','kind':'todo_handoff'}`, `{'kind':'todo_handoff'}`},
		{"numbers", `{'a':'` + otherID + `','n':12345678901234567890}`, `{'n':12345678901234567890}`},
	} {
		if got := told(t, namesForTest(), tc.answer); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.what, got, tc.want)
		}
	}
}

// A title that gives way in one row is an ordinary word in another; a feed's task cards repeat what its plans say.
func TestAnswerTakesEachRowByItself(t *testing.T) {
	n := NamesWithout(map[string]string{otherID: "Review"}, nil, nil, nil, "Related to-do")
	if got, want := told(t, n, `{'todos':[{'after':['`+otherID+`'],'line':'After Review'},{'line':'Review the draft'}]}`),
		`{'todos':[{'line':'After Related to-do'},{'line':'Review the draft'}]}`; got != want {
		t.Errorf("rows = %s, want %s", got, want)
	}
	if got, want := told(t, n, `{'plans':{'p':{'owner_id':'`+otherID+`'}},'task_cards':[{'reason':'Review has it'}]}`),
		`{'plans':{'p':{}},'task_cards':[{'reason':'Related to-do has it'}]}`; got != want {
		t.Errorf("cards = %s, want %s", got, want)
	}
	if got, want := told(t, n.Quoting(), `{'items':[{'id':'m1','preview':'Review this','agent':{'todo_id':'`+otherID+`'},'chain':[{'text':'Started a sub-session: Review'}]}],'messages':[{'text':'Review `+otherID+`'}]}`),
		`{'items':[{'agent':{'todo_id':''},'chain':[{'text':'Started a sub-session: Related to-do'}],'id':'m1','preview':'Review this'}],'messages':[{'text':'Review `+otherID+`'}]}`; got != want {
		t.Errorf("a message and what the manager says of it = %s, want %s", got, want)
	}
	if got, want := told(t, n.Quoting(), `{'items':[{'id':'m1','preview':'','body':'Review this please, it is `+otherID+`','task_id':'`+otherID+`','task_title':'Review','link':'https://hub.example/`+otherID+`'}]}`),
		`{'items':[{'body':'Review this please, it is `+otherID+`','id':'m1','link':'','preview':'','task_title':'Related to-do'}]}`; got != want {
		t.Errorf("messages = %s, want %s", got, want)
	}
}

// A sentence may give a title away where the id is not said: what the row's record names, or the to-do's the answer is about.
func TestAnswerKnowsWhatTheRecordsName(t *testing.T) {
	titles := map[string]string{otherID: "Review"}
	n := NamesWithout(titles, nil, map[string][]byte{shownID: []byte(`{"after":["` + otherID + `"]}`)}, nil, "Related to-do")
	if got, want := told(t, n, `{'tasks':[{'id':'`+shownID+`','reason':'Waiting for Review'},{'id':'todo_00000000000000dd','reason':'Review it'}]}`),
		`{'tasks':[{'id':'`+shownID+`','reason':'Waiting for Related to-do'},{'id':'todo_00000000000000dd','reason':'Review it'}]}`; got != want {
		t.Errorf("rows = %s, want %s", got, want)
	}
	n = NamesWithout(titles, nil, map[string][]byte{shownID: []byte(`{"after":["` + otherID + `"]}`)}, []string{shownID}, "Related to-do")
	if got, want := told(t, n, `{'rounds':[{'reason':'Waiting for Review'}]}`), `{'rounds':[{'reason':'Waiting for Related to-do'}]}`; got != want {
		t.Errorf("history = %s, want %s", got, want)
	}
}

// A list cuts its lines at a length: the start of a title may be the last thing a line says. A few letters any line may end
// with are no title.
func TestAnswerFindsATitleCutShort(t *testing.T) {
	long, dense := strings.Repeat("x ", 60)+"waits for ", strings.Repeat("先看结果，", 24)+"等"
	for _, tc := range []struct{ what, title, line, want string }{
		{"the start of a title at the end of a long line", otherTitle, long + "Quarterly bl", long + "Related to-do"},
		{"the shortest start that counts", otherTitle, long + "Quarterl", long + "Related to-do"},
		{"a shorter one", otherTitle, long + "Quarter", long + "Quarter"},
		{"a word that starts the same way", "Planning the trip", long + "a plan", long + "a plan"},
		{"the start inside a longer word", "Quarterly blood results", long + "unQuarterly", long + "unQuarterly"},
		{"the end of a line nothing cut", otherTitle, "Paid Quarterly bl", "Paid Quarterly bl"},
		{"before an ellipsis, in a line of any length", otherTitle, "Paid Quarterly bl… yesterday", "Paid Related to-do… yesterday"},
		{"too little before an ellipsis", otherTitle, "Paid Quar… yesterday", "Paid Quar… yesterday"},
		{"four characters of a script without spaces", "季度体检报告", dense + "季度体检", dense + "Related to-do"},
		{"three of them", "季度体检报告", dense + "季度体", dense + "季度体"},
	} {
		n := NamesWithout(map[string]string{otherID: tc.title}, nil, nil, nil, "Related to-do")
		if got, want := told(t, n, `{'todo':{'after':['`+otherID+`'],'reason':'`+tc.line+`'}}`), `{'todo':{'reason':'`+tc.want+`'}}`; got != want {
			t.Errorf("%s:\n got %s\nwant %s", tc.what, got, want)
		}
	}
}

// The route judged the to-do its answer is about: a second reading that cannot tell takes nothing of its own away.
func TestAnswerKeepsTheTodoItIsAbout(t *testing.T) {
	for _, answer := range []string{
		`{'todo':{'id':'` + otherID + `','title':'` + otherTitle + `'}}`, `{'id':'` + otherID + `','title':'` + otherTitle + `'}`,
		`{'id':'lrep_1','text':'` + otherTitle + ` is stuck','todo':'` + otherID + `'}`,
	} {
		if got := told(t, namesForTest(), answer); got != answer {
			t.Errorf("got %s, want %s", got, answer)
		}
	}
}

// One row answered alone is told as it is in a list: what the manager wrote on it gives a title away, its id is beside.
func TestAnswerTellsOneRowAsItDoesInAList(t *testing.T) {
	const row, want = `{'id':'m1','preview':'Quarterly blood results are in','recap':'` + otherTitle + ` goes on','agent':{'todo_id':'` + otherID + `'},'chain':[{'text':'Started a sub-session: ` + otherTitle + `'}],'messages':[{'text':'` + otherTitle + `'}]}`,
		`{'agent':{'todo_id':''},'chain':[{'text':'Started a sub-session: Related to-do'}],'id':'m1','messages':[{'text':'` + otherTitle + `'}],'preview':'Quarterly blood results are in','recap':'Related to-do goes on'}`
	if got := told(t, namesForTest().Quoting(), row); got != want {
		t.Errorf("alone:\n got %s\nwant %s", got, want)
	}
	if got := told(t, namesForTest().Quoting(), `{'items':[`+row+`]}`); got != `{'items':[`+want+`]}` {
		t.Errorf("in a list:\n got %s\nwant %s", got, want)
	}
}

// The reader named the to-do of the route itself: the answer keeps that id, as it does for one that does not exist.
func TestAnswerKeepsTheIDTheReaderAskedFor(t *testing.T) {
	n := NamesWithout(map[string]string{otherID: otherTitle}, nil, nil, []string{otherID}, "Related to-do")
	if got, want := told(t, n, `{'node':{'kind':'todo','id':'`+otherID+`'},'note':'`+otherTitle+`'}`), `{'node':{'id':'`+otherID+`','kind':'todo'},'note':'Related to-do'}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestSaidFindsTheTodosALineTellsOf(t *testing.T) {
	todos := map[string]string{otherID: "Renew the passport", shownID: "Plan", goneID: "体检"}
	got := Said([]string{"• Renew the pass… — which form", "Planning is done", "先等体检结果", "", "feed_1_" + shownID + "\nThe name it had"}, maps.All(todos))
	if want := [][]string{{otherID}, nil, {goneID}, nil, {shownID}}; !reflect.DeepEqual(got, want) {
		t.Errorf("said %v, want %v", got, want)
	}
}

// A title is one however it is written: with other white space, or with its letters encoded another way. What is beside it stays as it is.
func TestATitleIsFoundHoweverItIsWritten(t *testing.T) {
	const pass, visit, cafe, cafeInTwo = "Renew the passport", "季度 体检", "Café Zoë visit", "Cafe\u0301 Zoe\u0308 visit"
	for _, tc := range []struct{ title, note, want string }{
		{"Renew  the passport", "After  Renew  the passport,\nthen  rest", "After  Related to-do,\nthen  rest"},
		{"Renew\nthe\tpassport", "After " + pass + " is done", "After Related to-do is done"},
		{pass, "After Renew\u00a0the\npassport is done", "After Related to-do is done"},
		{"季度\u3000体检", "等季度\u3000体检回传", "等Related to-do回传"},
		{visit, "等季度\u3000 体检回传", "等Related to-do回传"},
		{cafe, "After " + cafeInTwo + " is done", "After Related to-do is done"},
		{cafeInTwo, "e\u0301 and " + cafe + " and e\u0301", "e\u0301 and Related to-do and e\u0301"},
		{pass, "Renew \u3000the pass… — e\u0301", "Related to-do… — e\u0301"},
		{pass, strings.Repeat("e\u0301 ", 60) + "Renew  the pass", strings.Repeat("e\u0301 ", 60) + "Related to-do"},
		{pass, "Renew the\npassports and  Renew  the passport and Renew\tthe passport", "Renew the\npassports and  Related to-do and Related to-do"},
		{"Renew the cafe\u0301 card", "After Renew the cafe…", "After Related to-do…"}, // cut between the letter and its mark
		{"Renew the cafe\u0301", "After Renew the cafe…", "After Related to-do…"},
		{"\u110b\u1167\u1100\u116f\u11ab \u1100\u1162\u11bc\u1109\u1175\u11ab \u1109\u1165\u1105\u1172 \u110c\u116e\u11ab\u1107\u1175", // 여권 갱신 서류 준비, its syllables in parts
			"여권 갱신  서류 준비 전에", "Related to-do 전에"},
		{"여권 갱신 서류 준비", "여권 갱신 서류 \u110c\u116e…", "Related to-do…"}, // cut inside the syllable 준
		{"Fix a" + strings.Repeat("\u0300", 31) + " now", "Fix a" + strings.Repeat("\u0300", 31) + "  now", "Related to-do"},
		{pass, "Renew the\npassports", "Renew the\npassports"},
		{"\u0110i kh\u00e1m b\u00ea\u0323nh cho m\u1eb9", "After \u0110i kh\u00e1m b\u00ea…", "After Related to-do…"}, // cut between ê and the dot under it
		{"\u0301b to", "Cafe\u0301, x\u0301b to", "Cafe\u0301, x\u0301b to"},
		{"\u0301b to the sea side", "Cafe\u0301, x\u0301b to the sea…", "Cafe\u0301, x\u0301b to the sea…"},
		{"Call Max", "Cafe\u0301: Call Max\u0301 today", "Cafe\u0301: Call Max\u0301 today"},
		{cafe, "Cafe\u0301  Zoe visit", "Cafe\u0301  Zoe visit"},
	} {
		n := NamesWithout(map[string]string{otherID: tc.title}, nil, nil, nil, "Related to-do")
		raw, _ := json.Marshal(map[string]string{"part_of": otherID, "note": tc.note})
		var got struct{ Note string }
		if out, err := n.Answer(raw); err != nil || json.Unmarshal(out, &got) != nil || got.Note != tc.want {
			t.Errorf("%q in %q:\n got %q (%v)\nwant %q", tc.title, tc.note, got.Note, err, tc.want)
		}
		want := []string{otherID}
		if tc.note == tc.want {
			want = nil
		}
		if got := Said([]string{tc.note}, maps.All(map[string]string{otherID: tc.title})); !slices.Equal(got[0], want) {
			t.Errorf("%q in %q: said %v, want %v", tc.title, tc.note, got[0], want)
		}
	}
}

// Of two titles in one text the longer goes first, and what is left is read again.
func TestTitlesInOneTextAreFoundHoweverTheyAreWritten(t *testing.T) {
	const third = "todo_00000000000000dd"
	n := NamesWithout(map[string]string{otherID: "Plan  a trip", third: "Plan a trip to the sea"}, nil, nil, nil, "Related  to-do")
	raw, _ := json.Marshal(map[string]any{"part_of": otherID, "after": third, "note": "Plan a  trip\nto the sea,  then Plan\ta trip,  then rest"})
	var got struct{ Note string }
	if out, err := n.Answer(raw); err != nil || json.Unmarshal(out, &got) != nil || got.Note != "Related  to-do,  then Related  to-do,  then rest" {
		t.Errorf("got %q (%v)", got.Note, err)
	}
	if got := Said([]string{"\xff\xff\xff\xff\xff Renew  th…", "\xffRenew the pass…"}, maps.All(map[string]string{otherID: "Renew the passport"})); !reflect.DeepEqual(got, [][]string{{otherID}, {otherID}}) {
		t.Errorf("in texts that are no UTF-8: said %v", got)
	}
}

func TestAnswerTellsATitleOfOneWordFromACode(t *testing.T) {
	n := NamesWithout(map[string]string{otherID: "done"}, nil, nil, nil, "Related to-do")
	if got, want := told(t, n, `{'todo':{'after':['`+otherID+`'],'waiting_on':'done','state':'done','cwd':'/work/done','line':{'key':'done','args':{'reason':'done'}}}}`),
		`{'todo':{'cwd':'/work/done','line':{'args':{'reason':'Related to-do'},'key':'done'},'state':'done','waiting_on':'Related to-do'}}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestAnswerFindsATitleInAScriptWithoutSpaces(t *testing.T) {
	n := NamesWithout(map[string]string{otherID: "季度体检"}, nil, nil, nil, "关联待办")
	if got, want := told(t, n, `{'part_of':'`+otherID+`','reason':'等「季度体检」回传结果，季度体检完成后继续'}`), `{'reason':'等「关联待办」回传结果，关联待办完成后继续'}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestAnswerOfAReaderShownEveryTodoIsAsItWas(t *testing.T) {
	const answer = `{"b":1, "a":"` + shownID + `"}`
	if raw, err := NamesWithout(nil, nil, nil, nil, "Related to-do").Answer([]byte(answer)); err != nil || string(raw) != answer {
		t.Errorf("got %s, %v", raw, err)
	}
	const spaced = `{"b":1, "a":"` + shownID + `"}` + "\n"
	if raw, err := namesForTest().Answer([]byte(spaced)); err != nil || string(raw) != spaced {
		t.Errorf("an answer with nothing to leave out = %q, %v, want it byte for byte", raw, err)
	}
	for _, broken := range []string{`{"a":`, `{} {}`} {
		if raw, err := namesForTest().Answer([]byte(broken)); err == nil {
			t.Errorf("%s: told %s, want an error", broken, raw)
		}
	}
}

// A refusal of a request that sent an id says of a to-do the reader is not shown what it says of none.
func TestAnswerRefusesAnUnshownTodoAsAMissingOne(t *testing.T) {
	n := namesForTest().Refusing([]string{otherID})
	const refusal = `{"error": "no to-do ` + otherID + `", "todo_id": "` + otherID + `"}` + "\n"
	if raw, err := n.Answer([]byte(refusal)); err != nil || string(raw) != refusal {
		t.Errorf("got %q, %v, want it byte for byte", raw, err)
	}
	if got, want := told(t, namesForTest().Refusing(nil), `{'error':'`+otherTitle+` keeps it','todo_id':'`+otherID+`'}`), `{'error':'Related to-do keeps it','todo_id':''}`; got != want {
		t.Errorf("a to-do the request did not send = %s, want %s", got, want)
	}
	about := NamesWithout(map[string]string{otherID: "to-do"}, nil, nil, []string{otherID}, "Related to-do").Refusing(nil)
	const missing = `{"error":"This to-do no longer exists","todo_id":"` + otherID + `"}`
	if raw, err := about.Answer([]byte(missing)); err != nil || string(raw) != missing {
		t.Errorf("the refusal of a route of it = %s, %v, want it as for one that does not exist", raw, err)
	}
}

func TestToldIsAnEventAsItWasUnlessItNamesAnother(t *testing.T) {
	type event struct {
		ID     string `json:"id"`
		Choice string `json:"choice"`
	}
	names := func([]string) Names { return namesForTest() }
	if own := (event{ID: shownID, Choice: "Yes"}); Told(own, names) != any(own) {
		t.Errorf("an event that names no other to-do = %v", Told(own, names))
	}
	raw, _ := Told(event{ID: shownID, Choice: "After " + otherID}, names).(json.RawMessage)
	if want := `{"id":"` + shownID + `","choice":"After Related to-do"}`; string(raw) != want {
		t.Errorf("an event that names another = %s, want %s", raw, want)
	}
}

// What a to-do the request sent is linked to is no more looked for in the refusal than what a missing one would be.
func TestAnswerRefusesWithoutTheLinksOfWhatWasSent(t *testing.T) {
	const next = "todo_00000000000000ee"
	n := NamesWithout(map[string]string{otherID: otherTitle, next: "to-do"}, nil, map[string][]byte{otherID: []byte(`{"after":["` + next + `"]}`)}, []string{shownID}, "Related to-do")
	const refusal = `{"error":"part_of: no to-do \"` + otherID + `\""}`
	if raw, err := n.Refusing([]string{shownID, otherID}).Answer([]byte(refusal)); err != nil || string(raw) != refusal {
		t.Errorf("got %s, %v, want it as for one that does not exist", raw, err)
	}
}

func TestTodoTokens(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"a": otherID + " and <" + shownID + ">", "b": otherID, "kind": "todo_handoff"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(TodoTokens(raw), " "); got != otherID+" "+shownID+" todo_handoff" {
		t.Errorf("tokens = %s", got)
	}
}
