package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestInvalidSheetNeverCachesAPartialPreview(t *testing.T) {
	a := sheetLearner(t, "")
	for _, table := range []string{
		"front,back", "Front,FRONT\nprivate,word", "front,topic\nprivate,test", "front,source,back\nprivate,x,y",
		"front,back\nready,ok\nprivate,\"broken", "front,back\n" + strings.Repeat("private,a\n", maxSheetRows+1),
		"front,back\nprivate," + strings.Repeat("a", maxSheetBytes),
	} {
		raw := sheetJSON(t, map[string]any{"title": "Practice", "format": "csv", "table": table})
		text, err := a.callTool(t.Context(), sheetPreviewTool, raw)
		if text != "" || err == nil || strings.Contains(err.Error(), "private") {
			t.Fatalf("invalid input accepted or leaked: %v %s", err, text)
		}
	}
	for _, raw := range []string{
		`{}`, `null`, `{"title":"","format":"csv","table":"front,back\na,b"}`,
		`{"title":"x","format":"csv","table":"front,back\na,b","language":"xx"}`,
		`{"title":"x","format":"csv","table":"front,back\na,b","Title":"y"}`,
		`{"title":"x","format":"csv","format":"csv","table":"front,back\na,b"}`,
		`{"title":"x","format":"csv","language":null,"table":"front,back\na,b"}`,
		`{"title":"x","format":"csv","table":"front,back\na,b","path":"private"}`,
		`{"title":"x","format":"csv","table":"front,back\na,b"} {}`,
		`{"title":"bad\u202elabel","format":"csv","table":"front,back\na,b"}`,
	} {
		if _, err := a.callTool(t.Context(), sheetPreviewTool, json.RawMessage(raw)); err == nil {
			t.Fatal(raw)
		}
	}
	if len(a.sheets) > 0 || len(a.st.Drafts) != 0 {
		t.Fatal("invalid data created a preview or draft")
	}
}

func TestSheetFieldLimitsAndConflictsNeverClipAnAnswer(t *testing.T) {
	a := sheetLearner(t, "")
	r := sheetPreviewFor(t, a, "csv", "front,back,topic\n"+
		",answer,\n"+
		strings.Repeat("é", maxFront+1)+",answer,\n"+
		"long,"+strings.Repeat("é", maxBack+1)+",\n"+
		"topic,answer,"+strings.Repeat("é", maxTopic+1)+"\n"+
		"question,an\x00swer,\n"+
		"same,one,first\nSAME,one,second\nsame,one,first\n"+
		"valid,"+strings.Repeat("é", maxBack)+",\n")
	want := []string{"missing_front", "front_too_long", "back_too_long", "topic_too_long", "unsupported_control", "conflict", "conflict", "conflict", "ready"}
	if len(r.Rows) != len(want) || r.Ready != 1 {
		t.Fatal(r)
	}
	for i, status := range want {
		if r.Rows[i].Status != status {
			t.Fatal(i, r.Rows[i])
		}
	}
	if _, err := a.doAction(t.Context(), "keep", sheetSaveAction, selectSheet(t, r.Preview, 9)); err != nil ||
		a.st.Drafts[0].Back != strings.Repeat("é", maxBack) {
		t.Fatal("full length answer changed", err)
	}
}

func TestSheetSelectionChecksBothKeysAndKeepsThePreviewAfterRejection(t *testing.T) {
	a := sheetLearner(t, "")
	r := sheetPreviewFor(t, a, "csv", "front,back\none,answer\ntwo,other")
	for _, bad := range []string{`"Rows":[1]`, `"rows":null`, `"rows":[null]`, `"rows":[]`, `"rows":[1.0]`,
		`"rows":[1],"rows":[2]`, `"rows":[1,1]`, `"rows":[1,2],"table":"private"`, `"rows":[101]`} {
		raw := json.RawMessage(fmt.Sprintf(`{"preview":%q,%s}`, r.Preview, bad))
		if _, err := a.describeAction(sheetSaveAction, raw); err == nil {
			t.Fatal(bad)
		}
		if _, err := a.doAction(t.Context(), "one", sheetSaveAction, raw); err == nil {
			t.Fatal(bad)
		}
	}
	// Only a row that was actually selected needs to remain eligible.
	a.st.addCard("two", "different", "", Source{Kind: srcManual}, t0)
	if _, err := a.doAction(t.Context(), "one", sheetSaveAction, selectSheet(t, r.Preview, 1)); err != nil ||
		len(a.st.Drafts) != 1 || a.st.Drafts[0].Front != "one" {
		t.Fatal("unrelated edit blocked save", err)
	}
}

func TestSheetRangeSummaryAndExactCapacity(t *testing.T) {
	a := sheetLearner(t, "")
	for i := 0; i < maxDrafts-5; i++ {
		a.st.Drafts = append(a.st.Drafts, Draft{Front: fmt.Sprint(i), Back: "old"})
	}
	r := sheetPreviewFor(t, a, "csv", "front,back\na,z\nb,z\nc,z\nd,z\ne,z\nf,z\ng,z\n")
	args := selectSheet(t, r.Preview, 7, 3, 1, 6, 2)
	d, err := a.describeAction(sheetSaveAction, args)
	if err != nil || !strings.Contains(d["summary"].(string), "1–3, 6–7") {
		t.Fatal(d, err)
	}
	if _, err := a.doAction(t.Context(), "batch", sheetSaveAction, args); err != nil || len(a.st.Drafts) != maxDrafts {
		t.Fatal(err)
	}
	full := sheetPreviewFor(t, a, "csv", "front,back\nother,z")
	if full.Available != 0 || full.Preview != "" || full.Ready != 1 || !full.Expires.IsZero() {
		t.Fatal(full)
	}
}
