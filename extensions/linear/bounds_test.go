package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestListFilteredCountLongKeysAndDedup(t *testing.T) {
	longID := strings.Repeat("x", 126) // "issue-" + 126 = 132 > 128 wire key limit
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"issues": map[string]any{
					"nodes": []map[string]any{
						{"id": longID, "identifier": "ENG-1", "title": "Match one", "state": map[string]any{"id": "s1", "name": "In Progress", "type": "started"}, "team": map[string]any{"id": "t1", "key": "ENG", "name": "Engineering"}},
						{"id": longID, "identifier": "ENG-1", "title": "Match duplicate", "state": map[string]any{"id": "s1", "name": "In Progress", "type": "started"}, "team": map[string]any{"id": "t1", "key": "ENG", "name": "Engineering"}},
						{"id": "other-1", "identifier": "ENG-2", "title": "Unrelated", "state": map[string]any{"id": "s1", "name": "In Progress", "type": "started"}, "team": map[string]any{"id": "t1", "key": "ENG", "name": "Engineering"}},
					},
					"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""},
				},
			},
		})
	}))
	defer srv.Close()

	a := &app{client: newClient(srv.URL, testKey), receipts: newWriteStore("")}
	v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale:    "en",
		UIVersion: 6,
		State:     ext.EncodeState(pageState{Query: "Match"}),
	}})
	if err != nil {
		t.Fatalf("render list: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("CheckView(list): %v", err)
	}
	// The legacy query moved into the server-side filter; duplicates collapse; the long key is bounded.
	if v.Search == nil || v.Search.Value != "Match" || v.Tabs == nil || v.Tabs.Items[0].Badge != "2" {
		t.Fatalf("search %+v tabs %+v", v.Search, v.Tabs)
	}
	if got := v.Sections[1].Title; got != "In Progress · 2" {
		t.Fatalf("section title = %q, want the deduplicated count", got)
	}
	for _, it := range v.Sections[1].Items {
		if len(it.Key) > 128 {
			t.Fatalf("key %d bytes", len(it.Key))
		}
	}

	// 120-rune CJK query accepted; >200-rune query rejected.
	cjk := strings.Repeat("项", 120)
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Query: cjk})}}); err != nil {
		t.Fatalf("readState rejected 120-rune CJK query: %v", err)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Query: strings.Repeat("a", 201)})}}); err == nil {
		t.Fatal("readState accepted >200-rune query")
	}
}

func TestDetailViewBoundsEmptyDescBadURLAndComments(t *testing.T) {
	req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}

	// Bad URL + newline-only description + empty identifier + huge title.
	var item issue
	item.ID = "i1"
	item.Identifier = ""
	item.Title = strings.Repeat("t", 2500)
	item.Description = "\n\n"
	item.URL = "http://linear.app/not-https"
	item.Team.Name = strings.Repeat("team", 600)
	item.State.Name = "Started"
	item.State.Type = "started"
	item.Assignee = &user{DisplayName: strings.Repeat("u", 2500)}
	v := detailView(req, pageState{IssueID: "i1", Mode: "detail"}, item, nil, workspace{})
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("detailView bad URL / empty desc / long fields: %v", err)
	}

	// Huge multiline description + many comments including empty author/timestamp.
	item2 := issue{
		ID:          "i2",
		Identifier:  "ENG-2",
		Title:       "Large issue",
		Description: strings.Repeat("desc line\n", 320),
		URL:         "",
	}
	for range 80 {
		item2.Comments.Nodes = append(item2.Comments.Nodes, comment{
			ID:   "c",
			Body: "line 1\nline 2\nline 3",
		})
	}
	v2 := detailView(req, pageState{IssueID: "i2", Mode: "detail"}, item2, nil, workspace{})
	if err := wire.CheckView(v2); err != nil {
		t.Fatalf("detailView 320-line desc + 80 comments: %v", err)
	}
}

func TestReviewCreateValidatesDescriptionStateAndCapsView(t *testing.T) {
	f := newFakeLinear(t)
	a := f.app()

	// Control character in description must be rejected at review-create.
	r := &ext.UIRequest{UIParams: wire.UIParams{
		Locale:    "en",
		UIVersion: 6,
		State:     ext.EncodeState(pageState{Mode: "create", DraftID: "d1"}),
		Action:    "review-create",
		Values:    map[string]string{"team_id": "team-eng", "title": "Fix bug", "description": "bad\x01ctrl"},
	}}
	if _, err := a.action(t.Context(), r); err == nil {
		t.Fatal("review-create accepted control character in description")
	}

	// Huge description exceeding wire.StateMost must fail cleanly.
	r.Values["description"] = strings.Repeat("x", 20000)
	if res, err := a.action(t.Context(), r); err == nil {
		if checkErr := wire.CheckView(res.View); checkErr != nil {
			t.Fatalf("review-create returned View violating CheckView: %v", checkErr)
		}
		t.Fatal("review-create should reject draft exceeding wire.StateMost")
	}

	// 350 short lines (< 16KB state) must be capped within wire.ItemsMost.
	r.Values["description"] = strings.Repeat("a\n", 350)
	res, err := a.action(t.Context(), r)
	if err != nil {
		t.Fatalf("review-create 350 short lines: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatalf("CheckView(review-create 350 lines): %v", err)
	}
}

func TestDescribeLinearCreateValidatesOptionalFields(t *testing.T) {
	for _, raw := range []string{
		`{"team_id":"team-eng","title":"Valid","priority":9}`,
		`{"team_id":"team-eng","title":"Valid","assignee_id":"bad\nid"}`,
		`{"team_id":"team-eng","title":"Valid","state_id":"bad\nid"}`,
	} {
		if _, err := describeAction("linear_create", json.RawMessage(raw)); err == nil {
			t.Fatalf("describeAction accepted invalid linear_create args: %s", raw)
		}
	}
}

func TestConcurrentRoadmapRenderNoRace(t *testing.T) {
	a := newFakeLinear(t).app()
	req := uiReq("en", 18, pageState{Tab: tabRoadmap})
	key, _ := json.Marshal(projectFilter{})
	unsorted := make([]project, 20)
	for i := range unsorted {
		st := "backlog"
		if i%2 == 1 {
			st = "started"
		}
		unsorted[i] = project{
			ID: fmt.Sprintf("p-%02d", i), Name: fmt.Sprintf("Project %d", i),
			Status: &projectStatus{ID: "ps-" + st, Name: st, Type: st},
		}
	}
	a.mu.Lock()
	a.cache = map[string]cached{"projects:" + string(key): {at: time.Now(), val: connection[project]{Nodes: unsorted}}}
	a.mu.Unlock()
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			<-start
			v, err := a.render(t.Context(), req)
			if err != nil {
				t.Errorf("render roadmap: %v", err)
				return
			}
			if err := wire.CheckView(v); err != nil {
				t.Errorf("CheckView(roadmap): %v", err)
			}
		})
	}
	close(start)
	wg.Wait()
}

func TestCheckViewProtocolBounds(t *testing.T) {
	t.Run("long workflow state name in RowAction title", func(t *testing.T) {
		longStates := []team{{
			ID: "team-1", Key: "ENG", Name: "Engineering",
			States: connection[state]{Nodes: []state{
				{ID: "s1", Name: "Backlog", Type: "backlog", Position: 0},
				{ID: "s2", Name: "Ready for Technical Review", Type: "started", Position: 1},
				{ID: "s3", Name: "Completed and Deployed", Type: "completed", Position: 2},
			}},
		}}
		items := []issue{{
			ID: "i1", Identifier: "ENG-1", Title: "Check row action length",
			State: longStates[0].States.Nodes[0],
			Team:  struct{ ID, Key, Name string }{"team-1", "ENG", "Engineering"},
		}}
		budget := maxViewItems - 20
		actions := wire.RowsWithActionsMost
		v := &wire.View{Title: "Linear", Sections: listSections(textsFor("en"), pageState{Tab: tabList}, "state", items, stateMoves(longStates), &budget, &actions)}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("CheckView failed on long workflow state names: %v", err)
		}
	})

	t.Run("more than 100 issues on Load more stays within RowsWithActionsMost", func(t *testing.T) {
		tm := team{ID: "team-1", Key: "ENG", Name: "Engineering", States: connection[state]{Nodes: []state{
			{ID: "s1", Name: "Todo", Type: "unstarted", Position: 1},
			{ID: "s2", Name: "Done", Type: "completed", Position: 2},
		}}}
		items := make([]issue, 140)
		for i := range items {
			items[i] = issue{
				ID: fmt.Sprintf("i-%03d", i), Identifier: fmt.Sprintf("ENG-%d", i+1), Title: fmt.Sprintf("Issue %d", i+1),
				State: tm.States.Nodes[0], Team: struct{ ID, Key, Name string }{"team-1", "ENG", "Engineering"},
			}
		}
		budget := maxViewItems - 20
		actions := wire.RowsWithActionsMost
		v := &wire.View{Title: "Linear", Sections: listSections(textsFor("en"), pageState{Tab: tabList}, "state", items, stateMoves([]team{tm}), &budget, &actions)}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("CheckView failed with 140 issues: %v", err)
		}
	})

	t.Run("more than 50 labels in detailView", func(t *testing.T) {
		ws := workspace{Viewer: user{ID: "u1", DisplayName: "Me"}}
		for i := range 75 {
			ws.Labels = append(ws.Labels, label{ID: fmt.Sprintf("lbl-%03d", i), Name: fmt.Sprintf("Label %d", i)})
		}
		tm := []team{{ID: "team-1", Key: "ENG", Name: "Engineering", States: connection[state]{Nodes: []state{{ID: "s1", Name: "Todo", Type: "unstarted"}}}}}
		it := issue{ID: "i1", Identifier: "ENG-1", Title: "Many labels", State: tm[0].States.Nodes[0], Team: struct{ ID, Key, Name string }{"team-1", "ENG", "Engineering"}}
		it.Labels.Nodes = []label{ws.Labels[70], ws.Labels[74]}
		v := detailView(uiReq("en", 18, pageState{Mode: modeIssue, IssueID: "i1"}), pageState{Mode: modeIssue, IssueID: "i1"}, it, tm, ws)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("detailView with 75 labels failed CheckView: %v", err)
		}
	})

	t.Run("roadmap timeline with 50 projects stays within 200 cell_styles", func(t *testing.T) {
		now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
		projects := make([]project, 50)
		for i := range projects {
			projects[i] = project{
				ID: fmt.Sprintf("p-%02d", i), Name: fmt.Sprintf("Project %d", i),
				StartDate: "2026-10-01", TargetDate: "2027-06-01",
				Status: &projectStatus{ID: "ps1", Name: "Started", Type: "started"},
			}
		}
		tl, ok := timeline(textsFor("en"), projects, now)
		if !ok {
			t.Fatal("expected timeline")
		}
		v := &wire.View{Title: "Roadmap", Sections: []wire.Section{{Items: []wire.Component{tl}}}}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("timeline with 50 projects failed CheckView: %v", err)
		}
	})

	t.Run("teamFilter with 100 teams stays within Filter.choices maxItems 100", func(t *testing.T) {
		teams := make([]team, 100)
		for i := range teams {
			teams[i] = team{ID: fmt.Sprintf("t-%03d", i), Key: fmt.Sprintf("T%03d", i), Name: fmt.Sprintf("Team %d", i)}
		}
		v := &wire.View{
			Title:    "Linear",
			Filter:   teamFilter(textsFor("en"), teams, "CUSTOM"),
			Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentText, Text: "ok"}}}},
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("teamFilter with 100 teams failed CheckView: %v", err)
		}
	})

	t.Run("syncView with 50 bindings and 60 linked items stays within RowsWithActionsMost", func(t *testing.T) {
		w := newSyncWorld(t)
		w.on(syncAuto, false, false)
		w.press(func(st *syncState) {
			st.Bindings = map[string]syncBinding{}
			for i := range bindMost {
				pid := fmt.Sprintf("proj-%02d", i)
				st.Bindings[pid] = syncBinding{ProjectID: pid, DirectionID: fmt.Sprintf("dir-%02d", i), Project: "P", Direction: "D", ProjectNow: "P", DirectionNow: "D", On: true, CreatedAt: w.now}
			}
			for i := range 60 {
				iid := fmt.Sprintf("issue-%02d", i)
				st.Links[iid] = syncLink{IssueID: iid, TodoID: fmt.Sprintf("todo_%02d", i), Identifier: fmt.Sprintf("ENG-%d", i+1), From: fromPersona, Persona: syncSide{Title: "T", Status: statusOpen}, Linear: syncSide{Title: "T", Status: statusOpen}, CreatedAt: w.now}
			}
		})
		v, err := w.a.render(t.Context(), uiReq("en", 18, pageState{Tab: tabSync}))
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("syncView with 50 bindings + 60 links failed CheckView: %v", err)
		}
	})

	t.Run("malformed date and whitespace badge fail-safe in detailView", func(t *testing.T) {
		tm := []team{{ID: "team-1", Key: "ENG", Name: "Engineering"}}
		it := issue{
			ID: "i1", Identifier: "ENG-1", Title: "Bad date", DueDate: "2026-12-01T00:00:00Z",
			State: state{ID: "s1", Name: "   ", Type: "started"},
			Team:  struct{ ID, Key, Name string }{"team-1", "ENG", "Engineering"},
		}
		v := detailView(uiReq("en", 18, pageState{Mode: modeIssue, IssueID: "i1"}), pageState{Mode: modeIssue, IssueID: "i1"}, it, tm, workspace{})
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("detailView with malformed date / whitespace badge failed CheckView: %v", err)
		}
	})

	t.Run("boardSections with 320 workflow states stays within ItemsMost", func(t *testing.T) {
		var states []state
		for i := range 320 {
			states = append(states, state{ID: fmt.Sprintf("st-%03d", i), Name: fmt.Sprintf("State %d", i), Type: "started", Position: float64(i)})
		}
		teams := []team{{ID: "team-1", Key: "ENG", Name: "Engineering", States: connection[state]{Nodes: states}}}
		budget := maxViewItems - 20
		actions := wire.RowsWithActionsMost
		secs := boardSections(textsFor("en"), pageState{Tab: tabBoard, F: issueFilter{Team: "ENG"}}, teams, nil, stateMoves(teams), &budget, &actions)
		v := &wire.View{Title: "Board", Layout: wire.LayoutColumns, Sections: secs}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("boardSections with 320 states failed CheckView: %v", err)
		}
	})

	t.Run("createView with 75 labels and projectCreateView with 75 teams pass CheckView", func(t *testing.T) {
		a := newApp()
		var teams []team
		for i := range 75 {
			teams = append(teams, team{ID: fmt.Sprintf("team-%02d", i), Key: fmt.Sprintf("T%02d", i), Name: fmt.Sprintf("Team %d", i)})
		}
		var labels []label
		for i := range 75 {
			labels = append(labels, label{ID: fmt.Sprintf("lbl-%02d", i), Name: fmt.Sprintf("Label %d", i)})
		}
		a.mu.Lock()
		a.client = newClient("https://api.linear.app/graphql", testKey)
		a.teams, a.teamsAt = teams, time.Now()
		a.ws, a.wsAt = workspace{Viewer: user{ID: "u1", DisplayName: "Me"}, Labels: labels}, time.Now()
		a.mu.Unlock()

		for _, st := range []pageState{{Mode: modeCreate, DraftID: "d1"}, {Mode: modeProjectCreate, DraftID: "d2"}} {
			v, err := a.render(t.Context(), uiReq("en", 18, st))
			if err != nil {
				t.Fatalf("%+v: %v", st, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%+v CheckView: %v", st, err)
			}
		}
	})

	t.Run("detailView with oversized label_ids JSON stays valid multichoice", func(t *testing.T) {
		var ws workspace
		var it issue
		it.ID, it.Identifier, it.Title = "i1", "ENG-1", "Oversized labels"
		it.Team.ID = "team-1"
		for i := range 30 {
			id := fmt.Sprintf("label-%02d-%s", i, strings.Repeat("a", 80))
			lbl := label{ID: id, Name: fmt.Sprintf("L%d", i)}
			ws.Labels = append(ws.Labels, lbl)
			it.Labels.Nodes = append(it.Labels.Nodes, lbl)
		}
		v := detailView(uiReq("en", 18, pageState{Mode: modeIssue, IssueID: "i1"}), pageState{Mode: modeIssue, IssueID: "i1"}, it, nil, ws)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("detailView oversized label_ids JSON failed CheckView: %v", err)
		}
	})

	t.Run("UTF-8 safe distinct and dateOnly truncation", func(t *testing.T) {
		gotDistinct := distinct(map[string]int{"项目": 2}, "项目", "方向标识符")
		if !strings.HasSuffix(gotDistinct, "向标识符") {
			t.Fatalf("distinct sliced mid-rune: %q", gotDistinct)
		}
		gotDate := dateOnly("二零二六年十二月二十七日")
		if gotDate != "二零二六年十二月二十" {
			t.Fatalf("dateOnly sliced mid-rune: %q", gotDate)
		}
	})

	t.Run("assign-me fails cleanly when viewer ID is empty", func(t *testing.T) {
		a := newApp()
		a.mu.Lock()
		a.client = newClient("https://api.linear.app/graphql", testKey)
		a.ws, a.wsAt = workspace{}, time.Now()
		a.mu.Unlock()
		r := uiReq("en", 18, pageState{Mode: modeIssue, IssueID: "issue-1"})
		r.Action, r.Values = "assign-me", map[string]string{"id": "issue-1"}
		if _, err := a.action(t.Context(), r); err == nil {
			t.Fatal("assign-me succeeded with empty viewer ID (would unassign issue)")
		}
	})
}
