package shaping

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// pageCase is one call and its answer in testdata/pages.json, with what the code before this package (#44694) made of
// it: the arguments, the items with their ids and hashes, the snapshot and the next page. An id that changed would
// bring every held item in again, so what is wanted only changes with a plan for the items already kept.
type pageCase struct {
	Name    string          `json:"name"`
	Recipe  Recipe          `json:"recipe"`
	Schema  json.RawMessage `json:"schema"`
	Current *Continuation   `json:"current"`
	Answer  string          `json:"answer"`
	Want    any             `json:"want"`
}

func TestPagesAreShapedAsBefore(t *testing.T) {
	raw, err := os.ReadFile("testdata/pages.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []pageCase
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("%d cases: %v", len(cases), err)
	}
	zone := time.FixedZone("UTC+8", 8*3600)
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			since, until := time.Date(2026, 11, 9, 20, 0, 0, 0, time.UTC), time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
			if c.Current != nil {
				since, until = c.Current.WindowSince, c.Current.WindowEnd
			}
			call, problem := Prepare(c.Recipe, since, zone, c.Current, c.Schema)
			p := Page{Problem: problem}
			if problem == nil {
				p = call.Read(c.Answer, until, "Example label")
			}
			items := []any{}
			for _, m := range p.Items {
				items = append(items, map[string]any{"item": m.Item, "hash": m.Hash, "id_found": m.IDFound, "time_bad": m.TimeBad, "due_bad": m.DueBad,
					"raw_time": m.RawTime, "raw_due": m.RawDue, "raw_seen": m.RawSeen, "has_title": m.HasTitle})
			}
			raw, err := json.Marshal(map[string]any{"args": call.Args(), "items_path": p.ItemsPath, "shape": p.Shape, "first": p.First, "items": items,
				"snapshot": p.Snapshot, "snap_hash": p.SnapHash, "weak": p.Weak, "time_bad": p.TimeBad, "no_title": p.NoTitle, "problem": p.Problem,
				"continuation": p.Continuation, "uids": UIDs(p.Items), "new": UIDs(NewOnes(p.Items, map[string]bool{"a1": true})),
				"answer": AnswerOf(p.Items), "paths": Leaves(p.First), "page_limit": call.PageLimit()})
			if err != nil {
				t.Fatal(err)
			}
			var got any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, c.Want) {
				want, _ := json.Marshal(c.Want)
				t.Errorf("got  %s\nwant %s", raw, want)
			}
		})
	}
}

// What is kept of an item is cut by characters, not bytes, and a cut id is still its item's own.
func TestALongItemIsCut(t *testing.T) {
	answer, _ := json.Marshal([]any{map[string]string{"id": strings.Repeat("é", 600), "title": strings.Repeat("長い ", 300), "text": strings.Repeat("字", 9000)}})
	r := Recipe{Mode: "items", ItemsPath: "$", Kind: "sub_notice", GroupBy: "thread"}
	if err := json.Unmarshal([]byte(`{"id":"$.id","title":"$.title","body":"$.text"}`), &r.Fields); err != nil {
		t.Fatal(err)
	}
	call, problem := Prepare(r, time.Now(), time.UTC, nil, nil)
	if problem != nil {
		t.Fatal(problem)
	}
	items := call.Read(string(answer), time.Now(), "").Items
	if len(items) != 1 {
		t.Fatalf("%d items", len(items))
	}
	it := items[0].Item
	if id, title, body := utf8.RuneCountInString(it.UID), utf8.RuneCountInString(it.Title), utf8.RuneCountInString(it.Body); id != idMax || title != TitleMax || body != BodyMax {
		t.Errorf("kept %d of the id, %d of the title, %d of the body", id, title, body)
	}
}
