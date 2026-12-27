package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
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

	t.Run("detailView with oversized label_ids JSON omits truncated multichoice and passes CheckView", func(t *testing.T) {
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
		if _, has := formValuesFromView(v, "props")["label_ids"]; has {
			t.Fatal("detailView emitted truncated label_ids multichoice field")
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

func formValuesFromView(v *wire.View, sectionKey string) map[string]string {
	values := map[string]string{}
	for _, sec := range v.Sections {
		if sec.Key != sectionKey {
			continue
		}
		for _, item := range sec.Items {
			if item.Type == wire.ComponentField && item.Name != "" {
				values[item.Name] = item.Value
			}
		}
	}
	return values
}

func parseIssueLabelsQuery(doc string) (limit int, wantsHasNextPage bool, err error) {
	toks := graphToken.FindAllString(doc, -1)
	start := -1
	for i, tok := range toks {
		if tok == "{" {
			start = i
			break
		}
	}
	if start < 0 {
		return 0, false, fmt.Errorf("no selection set in query")
	}
	fields, _, err := parseSelection(toks, start+1)
	if err != nil {
		return 0, false, err
	}
	for _, f := range fields {
		if f.name != "issue" {
			continue
		}
		for _, child := range f.children {
			if child.name != "labels" {
				continue
			}
			limit = 50
			if m := firstArg.FindStringSubmatch(child.args); m != nil {
				n, err := strconv.Atoi(m[1])
				if err != nil || n <= 0 {
					return 0, false, fmt.Errorf("invalid labels first argument: %q", child.args)
				}
				limit = n
			}
			for _, lf := range child.children {
				if lf.name != "pageInfo" {
					continue
				}
				for _, pf := range lf.children {
					if pf.name == "hasNextPage" {
						wantsHasNextPage = true
					}
				}
			}
			return limit, wantsHasNextPage, nil
		}
	}
	return 0, false, fmt.Errorf("issue.labels selection not found")
}

type paginatedIssueFixture struct {
	srv      *httptest.Server
	mu       sync.Mutex
	title    string
	labels   []label
	byID     map[string]label
	updates  []map[string]any
	teamID   string
	issueID  string
	ident    string
	stateObj state
}

func newPaginatedIssueFixture(t *testing.T, base issue, allLabels []label, workspaceLabels []label) *paginatedIssueFixture {
	t.Helper()
	byID := make(map[string]label, len(allLabels)+len(workspaceLabels))
	for _, l := range workspaceLabels {
		byID[l.ID] = l
	}
	for _, l := range allLabels {
		byID[l.ID] = l
	}
	fx := &paginatedIssueFixture{
		title:    base.Title,
		labels:   append([]label(nil), allLabels...),
		byID:     byID,
		teamID:   base.Team.ID,
		issueID:  base.ID,
		ident:    base.Identifier,
		stateObj: base.State,
	}
	fx.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req graphRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if cost, err := queryComplexity(req.Query); err != nil || cost > maxQueryComplexity {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"errors":[{"message":"Query too complex"}]}`))
			return
		}
		switch {
		case strings.Contains(req.Query, "query Issue("):
			limit, wantsHasNextPage, err := parseIssueLabelsQuery(req.Query)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"message": err.Error()}}})
				return
			}
			fx.mu.Lock()
			title := fx.title
			total := len(fx.labels)
			page := append([]label(nil), fx.labels[:min(total, limit)]...)
			fx.mu.Unlock()
			labelsPayload := map[string]any{"nodes": page}
			if wantsHasNextPage {
				labelsPayload["pageInfo"] = map[string]any{"hasNextPage": total > limit}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"issue": map[string]any{
						"id":         fx.issueID,
						"identifier": fx.ident,
						"title":      title,
						"state":      fx.stateObj,
						"team":       map[string]any{"id": fx.teamID, "key": "ENG", "name": "Engineering"},
						"labels":     labelsPayload,
					},
				},
			})
		case strings.Contains(req.Query, "mutation Update"):
			input, _ := req.Variables["input"].(map[string]any)
			copied := make(map[string]any, len(input))
			for k, v := range input {
				copied[k] = v
			}
			fx.mu.Lock()
			fx.updates = append(fx.updates, copied)
			if title, ok := input["title"].(string); ok {
				fx.title = title
			}
			if rawIDs, ok := input["labelIds"].([]any); ok {
				next := make([]label, 0, len(rawIDs))
				for _, raw := range rawIDs {
					id, _ := raw.(string)
					if lbl, found := fx.byID[id]; found {
						next = append(next, lbl)
					} else {
						next = append(next, label{ID: id, Name: id})
					}
				}
				fx.labels = next
			}
			fx.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"issueUpdate": map[string]any{"success": true}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
		}
	}))
	t.Cleanup(fx.srv.Close)
	return fx
}

func (fx *paginatedIssueFixture) labelIDs() []string {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	out := make([]string, len(fx.labels))
	for i, l := range fx.labels {
		out[i] = l.ID
	}
	return out
}

func (fx *paginatedIssueFixture) lastUpdate() map[string]any {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	if len(fx.updates) == 0 {
		return nil
	}
	return fx.updates[len(fx.updates)-1]
}

func TestDetailSavePreservesOverflowLabels(t *testing.T) {
	makeIssue := func(count int, idPrefix string) (issue, workspace) {
		ws := workspace{Viewer: user{ID: "u1", DisplayName: "Me"}}
		it := issue{
			ID:         "issue-overflow",
			Identifier: "ENG-99",
			Title:      "Original title",
			State:      state{ID: "st-1", Name: "Todo", Type: "unstarted"},
			Team:       struct{ ID, Key, Name string }{"team-1", "ENG", "Engineering"},
		}
		for i := range count {
			lbl := label{ID: fmt.Sprintf("%s%03d", idPrefix, i), Name: fmt.Sprintf("Label %d", i)}
			ws.Labels = append(ws.Labels, lbl)
			it.Labels.Nodes = append(it.Labels.Nodes, lbl)
		}
		return it, ws
	}

	tm := []team{{ID: "team-1", Key: "ENG", Name: "Engineering", States: connection[state]{Nodes: []state{{ID: "st-1", Name: "Todo", Type: "unstarted"}}}}}

	newFixtureApp := func(url string, ws workspace) *app {
		a := newApp()
		a.mu.Lock()
		a.client = newClient(url, testKey)
		a.teams, a.teamsAt = tm, time.Now()
		a.ws, a.wsAt = ws, time.Now()
		a.mu.Unlock()
		return a
	}

	t.Run("paginated issue with 25 labels omits multichoice and preserves unseen labels", func(t *testing.T) {
		limit, wantsHasNextPage, err := parseIssueLabelsQuery(issueQuery)
		if err != nil || !wantsHasNextPage || limit != 20 {
			t.Fatalf("issueQuery labels selection = (limit=%d, hasNextPage=%v, err=%v), want (20, true, nil)", limit, wantsHasNextPage, err)
		}
		it, ws := makeIssue(25, "lbl-")
		for i := 25; i < 30; i++ {
			ws.Labels = append(ws.Labels, label{ID: fmt.Sprintf("lbl-%03d", i), Name: fmt.Sprintf("Label %d", i)})
		}
		wantAll := make([]string, len(it.Labels.Nodes))
		for i, l := range it.Labels.Nodes {
			wantAll[i] = l.ID
		}
		fx := newPaginatedIssueFixture(t, it, it.Labels.Nodes, ws.Labels)
		a := newFixtureApp(fx.srv.URL, ws)
		st := pageState{Mode: modeIssue, IssueID: it.ID}

		v, err := a.render(t.Context(), uiReq("en", 18, st))
		if err != nil {
			t.Fatalf("render detail: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("detail CheckView: %v", err)
		}
		vals := formValuesFromView(v, "props")
		if _, has := vals["label_ids"]; has {
			t.Errorf("detail view rendered truncated label_ids multichoice despite unseen label page: %s", vals["label_ids"])
		}

		// Saving an unrelated property must update only that property and keep all 25 labels.
		vals["id"] = it.ID
		vals["title"] = "Updated title"
		saveReq := uiReq("en", 18, st)
		saveReq.Action = "save-issue"
		saveReq.Values = vals
		if _, err := a.action(t.Context(), saveReq); err != nil {
			t.Fatalf("save-issue title update: %v", err)
		}
		if in := fx.lastUpdate(); in == nil || in["title"] != "Updated title" {
			t.Fatalf("expected title update, got %+v", in)
		} else if _, sent := in["labelIds"]; sent {
			t.Fatalf("title save sent labelIds on paginated issue: %+v", in)
		}
		if !sameSet(fx.labelIDs(), wantAll) {
			t.Fatalf("server labels changed after title save: got %d want %d", len(fx.labelIDs()), len(wantAll))
		}

		// Even if a stale or crafted request submits edited visible labels (dropping lbl-000
		// and adding lbl-025), save-issue must fail closed so unseen labels lbl-020..lbl-024 are never dropped.
		editedVisible := make([]string, 0, 20)
		for i := 1; i < 20; i++ {
			editedVisible = append(editedVisible, it.Labels.Nodes[i].ID)
		}
		editedVisible = append(editedVisible, "lbl-025")
		rawEdited, _ := json.Marshal(editedVisible)
		editReq := uiReq("en", 18, st)
		editReq.Action = "save-issue"
		editReq.Values = map[string]string{
			"id":        it.ID,
			"title":     "Updated title again",
			"label_ids": string(rawEdited),
		}
		if _, err := a.action(t.Context(), editReq); err != nil {
			t.Fatalf("save-issue stale label edit: %v", err)
		}
		if in := fx.lastUpdate(); in == nil || in["title"] != "Updated title again" {
			t.Fatalf("expected title update on stale label edit, got %+v", in)
		} else if _, sent := in["labelIds"]; sent {
			t.Fatalf("save-issue sent labelIds replacement and dropped unseen paginated labels: %+v", in)
		}
		if !sameSet(fx.labelIDs(), wantAll) {
			t.Fatalf("unseen paginated labels were detached: got %v, want all %d labels", fx.labelIDs(), len(wantAll))
		}

		// A label-only stale submission with no other property change must send no mutation Update at all.
		fx.mu.Lock()
		updatesBefore := len(fx.updates)
		fx.mu.Unlock()
		labelOnlyReq := uiReq("en", 18, st)
		labelOnlyReq.Action = "save-issue"
		labelOnlyReq.Values = map[string]string{
			"id":        it.ID,
			"title":     "Updated title again",
			"label_ids": string(rawEdited),
		}
		if _, err := a.action(t.Context(), labelOnlyReq); err != nil {
			t.Fatalf("save-issue label-only stale edit: %v", err)
		}
		fx.mu.Lock()
		updatesAfter := len(fx.updates)
		fx.mu.Unlock()
		if updatesAfter != updatesBefore {
			t.Fatalf("label-only stale submission on paginated issue sent unexpected mutation Update (%d -> %d)", updatesBefore, updatesAfter)
		}
		if !sameSet(fx.labelIDs(), wantAll) {
			t.Fatalf("unseen paginated labels changed after label-only stale edit: got %d want %d", len(fx.labelIDs()), len(wantAll))
		}
	})

	t.Run("single-page issue whose label IDs JSON exceeds 2000 runes preserves all labels", func(t *testing.T) {
		// 18 labels fit within labels(first: 20) so hasNextPage=false, while 18 x 120-byte IDs
		// serialize to >2200 runes and exceed wire.StringMost (2000).
		prefix := "label-" + strings.Repeat("a", 110) + "-"
		it, ws := makeIssue(18, prefix)
		wantAll := make([]string, len(it.Labels.Nodes))
		for i, l := range it.Labels.Nodes {
			wantAll[i] = l.ID
		}
		fx := newPaginatedIssueFixture(t, it, it.Labels.Nodes, ws.Labels)
		a := newFixtureApp(fx.srv.URL, ws)
		st := pageState{Mode: modeIssue, IssueID: it.ID}

		v, err := a.render(t.Context(), uiReq("en", 18, st))
		if err != nil {
			t.Fatalf("render detail: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("detail CheckView: %v", err)
		}
		vals := formValuesFromView(v, "props")
		if _, has := vals["label_ids"]; has {
			t.Fatalf("detail view emitted label_ids despite >2000-rune serialized JSON")
		}

		vals["id"] = it.ID
		vals["title"] = "Updated title"
		saveReq := uiReq("en", 18, st)
		saveReq.Action = "save-issue"
		saveReq.Values = vals
		if _, err := a.action(t.Context(), saveReq); err != nil {
			t.Fatalf("save-issue: %v", err)
		}
		if in := fx.lastUpdate(); in == nil || in["title"] != "Updated title" {
			t.Fatalf("expected title update, got %+v", in)
		} else if _, sent := in["labelIds"]; sent {
			t.Fatalf("save-issue sent labelIds on >2000-rune label set: %+v", in)
		}

		// Defense-in-depth against stale truncated label_ids submission.
		rawTrunc, _ := json.Marshal(wantAll[:10])
		staleReq := uiReq("en", 18, st)
		staleReq.Action = "save-issue"
		staleReq.Values = map[string]string{
			"id":        it.ID,
			"title":     "Updated title 2",
			"label_ids": string(rawTrunc),
		}
		if _, err := a.action(t.Context(), staleReq); err != nil {
			t.Fatalf("stale save-issue: %v", err)
		}
		if in := fx.lastUpdate(); in == nil || in["title"] != "Updated title 2" {
			t.Fatalf("expected title update, got %+v", in)
		} else if _, sent := in["labelIds"]; sent {
			t.Fatalf("stale truncated label_ids overwrote >2000-rune labels: %+v", in)
		}
		if !sameSet(fx.labelIDs(), wantAll) {
			t.Fatalf("labels changed: got %d want %d", len(fx.labelIDs()), len(wantAll))
		}
	})

	t.Run("more than 50 labels fails closed both end-to-end and without pagination", func(t *testing.T) {
		it, ws := makeIssue(55, "lbl-")
		wantAll := make([]string, len(it.Labels.Nodes))
		for i, l := range it.Labels.Nodes {
			wantAll[i] = l.ID
		}
		st := pageState{Mode: modeIssue, IssueID: it.ID}

		// Direct detailView / issueChanges with all 55 labels present (hasNextPage=false).
		v := detailView(uiReq("en", 18, st), st, it, tm, ws)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("detailView CheckView: %v", err)
		}
		if _, has := formValuesFromView(v, "props")["label_ids"]; has {
			t.Fatal("detailView emitted label_ids for 55 labels")
		}
		raw50, _ := json.Marshal(wantAll[:50])
		staleReq := uiReq("en", 18, st)
		staleReq.Values = map[string]string{"title": "Updated title", "label_ids": string(raw50)}
		if changes := issueChanges(it, staleReq); changes["label_ids"] != nil {
			t.Fatalf("issueChanges overwrote 55 labels with truncated 50: %+v", changes)
		}

		// End-to-end through paginated GraphQL fixture.
		fx := newPaginatedIssueFixture(t, it, it.Labels.Nodes, ws.Labels)
		a := newFixtureApp(fx.srv.URL, ws)
		rv, err := a.render(t.Context(), uiReq("en", 18, st))
		if err != nil {
			t.Fatalf("render 55-label issue: %v", err)
		}
		if _, has := formValuesFromView(rv, "props")["label_ids"]; has {
			t.Fatal("render emitted label_ids for 55-label issue")
		}
		saveReq := uiReq("en", 18, st)
		saveReq.Action = "save-issue"
		saveReq.Values = map[string]string{"id": it.ID, "title": "Updated title", "label_ids": string(raw50)}
		if _, err := a.action(t.Context(), saveReq); err != nil {
			t.Fatalf("save-issue 55-label: %v", err)
		}
		if !sameSet(fx.labelIDs(), wantAll) {
			t.Fatalf("55-label issue lost labels: got %d want 55", len(fx.labelIDs()))
		}
	})

	t.Run("short page with hasNextPage=true fails closed", func(t *testing.T) {
		it, ws := makeIssue(5, "short-")
		it.Labels.PageInfo.HasNextPage = true
		st := pageState{Mode: modeIssue, IssueID: it.ID}
		v := detailView(uiReq("en", 18, st), st, it, tm, ws)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("detailView CheckView: %v", err)
		}
		if _, has := formValuesFromView(v, "props")["label_ids"]; has {
			t.Fatal("detailView emitted label_ids when pageInfo.hasNextPage was true")
		}
		r := uiReq("en", 18, st)
		r.Values = map[string]string{"title": "Updated", "label_ids": `["short-000"]`}
		if changes := issueChanges(it, r); changes["label_ids"] != nil {
			t.Fatalf("issueChanges emitted label_ids despite hasNextPage=true: %+v", changes)
		}
	})

	t.Run("label with empty ID fails closed", func(t *testing.T) {
		it, ws := makeIssue(2, "lbl-")
		it.Labels.Nodes = append(it.Labels.Nodes, label{ID: "", Name: "Nameless"})
		st := pageState{Mode: modeIssue, IssueID: it.ID}
		v := detailView(uiReq("en", 18, st), st, it, tm, ws)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("detailView CheckView: %v", err)
		}
		if _, has := formValuesFromView(v, "props")["label_ids"]; has {
			t.Fatal("detailView emitted label_ids when an issue label had empty ID")
		}
		r := uiReq("en", 18, st)
		r.Values = map[string]string{"title": "New", "label_ids": `["lbl-000"]`}
		if changes := issueChanges(it, r); changes["label_ids"] != nil {
			t.Fatalf("issueChanges emitted label_ids despite empty-ID label: %+v", changes)
		}
	})

	t.Run("normal <=20 labels with hasNextPage=false render and edit end-to-end", func(t *testing.T) {
		ws := workspace{Viewer: user{ID: "u1", DisplayName: "Me"}}
		for i := range 75 {
			ws.Labels = append(ws.Labels, label{ID: fmt.Sprintf("lbl-%03d", i), Name: fmt.Sprintf("Label %d", i)})
		}
		it := issue{
			ID: "issue-normal", Identifier: "ENG-100", Title: "Normal labels",
			State: tm[0].States.Nodes[0],
			Team:  struct{ ID, Key, Name string }{"team-1", "ENG", "Engineering"},
		}
		initial := []label{ws.Labels[70], ws.Labels[74]}
		fx := newPaginatedIssueFixture(t, it, initial, ws.Labels)
		a := newFixtureApp(fx.srv.URL, ws)
		st := pageState{Mode: modeIssue, IssueID: it.ID}

		v, err := a.render(t.Context(), uiReq("en", 18, st))
		if err != nil {
			t.Fatalf("render detail: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("detailView CheckView: %v", err)
		}
		vals := formValuesFromView(v, "props")
		raw, ok := vals["label_ids"]
		if !ok {
			t.Fatal("expected editable label_ids field for normal issue")
		}
		var shown []string
		if err := json.Unmarshal([]byte(raw), &shown); err != nil {
			t.Fatalf("unmarshal label_ids: %v", err)
		}
		if !sameSet(shown, []string{"lbl-070", "lbl-074"}) {
			t.Fatalf("shown labels = %v, want [lbl-070 lbl-074]", shown)
		}

		// Saving only title keeps labels untouched and omits labelIds.
		titleReq := uiReq("en", 18, st)
		titleReq.Action = "save-issue"
		titleReq.Values = map[string]string{"id": it.ID, "title": "New title", "label_ids": raw}
		if _, err := a.action(t.Context(), titleReq); err != nil {
			t.Fatalf("title-only save: %v", err)
		}
		if in := fx.lastUpdate(); len(in) != 1 || in["title"] != "New title" {
			t.Fatalf("title-only save sent %+v, want only title", in)
		}

		// Adding and removing labels sends the new labelIds and updates the server.
		editReq := uiReq("en", 18, st)
		editReq.Action = "save-issue"
		editReq.Values = map[string]string{"id": it.ID, "title": "New title", "label_ids": `["lbl-070","lbl-000"]`}
		if _, err := a.action(t.Context(), editReq); err != nil {
			t.Fatalf("label edit save: %v", err)
		}
		if !sameSet(fx.labelIDs(), []string{"lbl-070", "lbl-000"}) {
			t.Fatalf("server labels = %v, want [lbl-070 lbl-000]", fx.labelIDs())
		}

		// Clearing all labels sends an empty slice.
		clearReq := uiReq("en", 18, st)
		clearReq.Action = "save-issue"
		clearReq.Values = map[string]string{"id": it.ID, "title": "New title", "label_ids": `[]`}
		if _, err := a.action(t.Context(), clearReq); err != nil {
			t.Fatalf("label clear save: %v", err)
		}
		if len(fx.labelIDs()) != 0 {
			t.Fatalf("server labels after clear = %v, want empty", fx.labelIDs())
		}

		// Exact 20-label page boundary supports editing, and crossing to 21 hides label_ids
		// on the re-rendered view so subsequent saves preserve the 21st label.
		it20, ws20 := makeIssue(20, "p-")
		ws20.Labels = append(ws20.Labels, label{ID: "p-020", Name: "Label 20"}, label{ID: "p-021", Name: "Label 21"})
		fx20 := newPaginatedIssueFixture(t, it20, it20.Labels.Nodes, ws20.Labels)
		a20 := newFixtureApp(fx20.srv.URL, ws20)
		st20 := pageState{Mode: modeIssue, IssueID: it20.ID}

		v20, err := a20.render(t.Context(), uiReq("en", 18, st20))
		if err != nil {
			t.Fatalf("render 20-label issue: %v", err)
		}
		if err := wire.CheckView(v20); err != nil {
			t.Fatalf("20-label CheckView: %v", err)
		}
		if _, ok := formValuesFromView(v20, "props")["label_ids"]; !ok {
			t.Fatal("expected editable label_ids field at exact 20-label page boundary")
		}
		ids21 := make([]string, 0, 21)
		for i := range 20 {
			ids21 = append(ids21, it20.Labels.Nodes[i].ID)
		}
		ids21 = append(ids21, "p-020")
		raw21, _ := json.Marshal(ids21)
		growReq := uiReq("en", 18, st20)
		growReq.Action = "save-issue"
		growReq.Values = map[string]string{"id": it20.ID, "title": it20.Title, "label_ids": string(raw21)}
		res, err := a20.action(t.Context(), growReq)
		if err != nil {
			t.Fatalf("grow 20->21 labels: %v", err)
		}
		if !sameSet(fx20.labelIDs(), ids21) {
			t.Fatalf("20->21 server labels = %d, want 21", len(fx20.labelIDs()))
		}
		nextVals := formValuesFromView(res.View, "props")
		if _, has := nextVals["label_ids"]; has {
			t.Fatal("re-rendered view after crossing to 21 labels still emitted label_ids")
		}
		nextVals["id"] = it20.ID
		nextVals["title"] = "Title after crossing page boundary"
		afterCrossReq := uiReq("en", 18, st20)
		afterCrossReq.Action = "save-issue"
		afterCrossReq.Values = nextVals
		if _, err := a20.action(t.Context(), afterCrossReq); err != nil {
			t.Fatalf("save after crossing to 21 labels: %v", err)
		}
		if in := fx20.lastUpdate(); in == nil || in["title"] != "Title after crossing page boundary" {
			t.Fatalf("post-crossing save sent %+v, want title update", in)
		} else if _, sent := in["labelIds"]; sent {
			t.Fatalf("post-crossing save sent labelIds: %+v", in)
		}
		if !sameSet(fx20.labelIDs(), ids21) {
			t.Fatalf("post-crossing save lost labels: got %d want 21", len(fx20.labelIDs()))
		}

		// Exact 50-label direct multichoice boundary with hasNextPage=false still supports editing.
		it50, ws50 := makeIssue(50, "l-")
		v50 := detailView(uiReq("en", 18, st), st, it50, tm, ws50)
		if err := wire.CheckView(v50); err != nil {
			t.Fatalf("50-label detailView CheckView: %v", err)
		}
		if _, ok := formValuesFromView(v50, "props")["label_ids"]; !ok {
			t.Fatal("expected editable label_ids field at exact 50-label boundary")
		}
		keep49 := make([]string, 0, 49)
		for i := range 49 {
			keep49 = append(keep49, it50.Labels.Nodes[i].ID)
		}
		raw49, _ := json.Marshal(keep49)
		r50 := uiReq("en", 18, st)
		r50.Values = map[string]string{"title": it50.Title, "label_ids": string(raw49)}
		changes50 := issueChanges(it50, r50)
		got49, _ := changes50["label_ids"].([]string)
		if len(got49) != 49 {
			t.Fatalf("50->49 label removal changes = %+v, want 49 labels", changes50)
		}
	})

	t.Run("sameSet distinguishes duplicates of equal slice length", func(t *testing.T) {
		if sameSet([]string{"a", "b"}, []string{"a", "a"}) {
			t.Fatal("sameSet treated [a b] and [a a] as equal")
		}
		if sameSet([]string{"a", "a"}, []string{"a", "b"}) {
			t.Fatal("sameSet treated [a a] and [a b] as equal")
		}
		if !sameSet([]string{"a", "b"}, []string{"b", "a"}) {
			t.Fatal("sameSet rejected equal sets in different order")
		}
	})
}
