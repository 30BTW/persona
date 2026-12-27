package convorganize

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

var now = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

// host answers a fixed snapshot and a model that records what it was sent and answers reply (or fails).
type host struct {
	*platformtest.FakeBase
	snapshot map[string]any
	unread   error // the groups and their members could not be read
	noModel  bool
	reply    string
	fail     error
	sent     []ai.Request
}

func (h *host) Snapshot(context.Context) ([]byte, []string, error) {
	if h.unread != nil {
		return nil, nil, h.unread
	}
	raw, err := json.Marshal(h.snapshot)
	return raw, []string{"lead"}, err
}

func (h *host) Model(context.Context) (*ai.Client, error) {
	if h.noModel {
		return nil, errors.New("no provider for inbox.triage")
	}
	return ai.NewRun(ai.Config{}, func(_ context.Context, r ai.Request) (ai.Reply, error) {
		h.sent = append(h.sent, r)
		return ai.Reply{Text: h.reply}, h.fail
	}), nil
}

func row(id, title string, ago time.Duration, extra map[string]any) map[string]any {
	r := map[string]any{"session_id": id, "title": title, "updated_at": now.Add(-ago)}
	for k, v := range extra {
		r[k] = v
	}
	return r
}

// newHost is a snapshot whose Recent has five ungrouped chats in the last 12 hours and every kind Recent leaves out.
func newHost(t *testing.T, locale string) *host {
	b := platformtest.NewBase(t)
	b.SetHello(assistantwire.Hello{Locale: locale})
	return &host{FakeBase: b, snapshot: map[string]any{
		"main":                  "main",
		"background_supervisor": "bg",
		"pinned_conversations":  []map[string]string{{"conversation_id": "pin", "machine_id": "mac"}},
		"conversation_groups":   []assistantwire.ConversationGroup{{Tag: "Reading", Color: "teal"}},
		"conversations": []map[string]any{
			row("c1", "Weekend in  Hangzhou: trains", time.Hour, nil),
			row("c2", "Compare two air purifiers", 2*time.Hour, nil),
			row("c3", "Vegetarian places near West Lake", 3*time.Hour, nil),
			row("c4", "Reading notes: Deep Work", 4*time.Hour, nil),
			row("c5", "Move kids' class to Saturday", 5*time.Hour, nil),
			row("old", "Home router keeps dropping", 13*time.Hour, nil),
			row("main", "Persona", time.Minute, nil),
			row("bg", "Supervisor", time.Minute, nil),
			row("lead", "Launch prep", time.Minute, nil),
			row("pin", "Goals", time.Minute, nil),
			row("grouped", "Book list", time.Minute, map[string]any{"tags": []string{"Reading"}}),
			row("arch", "Archived", time.Minute, map[string]any{"archived": true}),
			row("task", "Daily briefing", time.Minute, map[string]any{"origin": "task"}),
			row("aside", "Side chat", time.Minute, map[string]any{"origin": "aside"}),
			row("health", "Sleep", time.Minute, map[string]any{"space": "health"}),
			row("blank", "  ", time.Minute, nil),
		},
	}}
}

func TestProposeSendsOnlyRecentTitlesAndKeepsValidGroups(t *testing.T) {
	h := newHost(t, "en")
	// Chat 9 does not exist, 1 comes twice, "Home" has one chat only, "reading" is the existing group in other case.
	h.reply = `{"groups":[{"name":" Hangzhou   weekend ","chats":[1,3,9,1]},{"name":"Home","chats":[2]},{"name":"reading","chats":[4]},{"name":"Family","chats":[2,5]}]}`
	got, err := Propose(context.Background(), h, 12, now)
	if err != nil {
		t.Fatal(err)
	}
	want := assistantwire.ConversationOrganizeProposal{Hours: 12, Considered: 5, Groups: []assistantwire.ConversationOrganizeGroup{
		{Tag: "Hangzhou weekend", Color: "blue", Conversations: []wireids.ConversationID{"c1", "c3"}},
		{Tag: "Reading", Color: "teal", Existing: true, Conversations: []wireids.ConversationID{"c4"}},
		{Tag: "Family", Color: "green", Conversations: []wireids.ConversationID{"c2", "c5"}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("proposal\n got %+v\nwant %+v", got, want)
	}
	if len(h.sent) != 1 {
		t.Fatalf("model calls = %d", len(h.sent))
	}
	golden(t, "testdata/organize_request.golden", "# system\n"+h.sent[0].System+"\n# user\n"+h.sent[0].Messages[0].Content)
}

func TestProposeAsksTheModelNothingForTooFewChats(t *testing.T) {
	h := newHost(t, "zh-Hans")
	got, err := Propose(context.Background(), h, 6, now.Add(4*time.Hour)) // only c1 and c2 were active in the last 6 hours
	if err != nil || got.Considered != 2 || len(got.Groups) != 0 || got.Groups == nil || len(h.sent) != 0 {
		t.Fatalf("got %+v, %v; model calls %d", got, err, len(h.sent))
	}
}

func TestProposeLimitsNewGroups(t *testing.T) {
	h := newHost(t, "en")
	var rows []map[string]any
	var groups []string
	for i := range 16 {
		rows = append(rows, row("n"+string(rune('a'+i)), "Chat "+string(rune('a'+i)), time.Duration(i+1)*time.Minute, nil))
		if i%2 == 1 {
			groups = append(groups, `{"name":"G`+string(rune('a'+i))+`","chats":[`+itoa(i)+`,`+itoa(i+1)+`]}`)
		}
	}
	h.snapshot["conversations"] = rows
	h.reply = `{"groups":[` + strings.Join(groups, ",") + `]}`
	got, err := Propose(context.Background(), h, 24, now)
	if err != nil || len(got.Groups) != maxNewGroups {
		t.Fatalf("groups %d, %v; want %d", len(got.Groups), err, maxNewGroups)
	}
}

func TestProposeFailsWithoutChangingAnything(t *testing.T) {
	for name, h := range map[string]*host{
		"no model":      {noModel: true},
		"model failure": {fail: errors.New("upstream 500")},
		"not json":      {reply: "Sure! Here are groups."},
	} {
		base := newHost(t, "en")
		h.FakeBase, h.snapshot = base.FakeBase, base.snapshot
		_, err := Propose(context.Background(), h, 12, now)
		want := errFailed
		if h.noModel {
			want = errNoModel
		}
		if !errors.Is(err, want) {
			t.Errorf("%s: err %v, want %v", name, err, want)
		}
	}
}

func TestRouteChecksHoursAndMapsFailures(t *testing.T) {
	serve := func(h *host, role, body string) *httptest.ResponseRecorder {
		mux := http.NewServeMux()
		Routes(func(p string, fn http.HandlerFunc) { mux.HandleFunc(p, fn) }, h)
		r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/organize", strings.NewReader(body))
		r.Header.Set(assistantwire.RoleHeader, role)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	h := newHost(t, "en")
	h.reply = `{"groups":[]}`
	for _, c := range h.snapshot["conversations"].([]map[string]any) { // the route reads the real clock, not now
		c["updated_at"] = c["updated_at"].(time.Time).Add(time.Since(now))
	}
	for _, tc := range []struct {
		role, body string
		status     int
		code       string
	}{
		{"answer", `{"hours":12}`, http.StatusForbidden, ""},
		{"full", `{"hours":7}`, http.StatusBadRequest, ""},
		{"full", `{`, http.StatusBadRequest, ""},
		{"full", `{"hours":12}`, http.StatusOK, ""},
	} {
		if w := serve(h, tc.role, tc.body); w.Code != tc.status {
			t.Errorf("%s %s: %d %s", tc.role, tc.body, w.Code, w.Body)
		}
	}
	h.noModel = true
	if w := serve(h, "full", `{"hours":24}`); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"organize_no_model"`) {
		t.Errorf("no model: %d %s", w.Code, w.Body)
	}
	h.noModel, h.fail = false, errors.New("boom")
	if w := serve(h, "full", `{"hours":24}`); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), `"organize_failed"`) {
		t.Errorf("model failure: %d %s", w.Code, w.Body)
	}
	h.fail, h.unread = nil, errors.New("read conversation groups and members")
	if w := serve(h, "full", `{"hours":24}`); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "read conversation groups") {
		t.Errorf("unread groups: %d %s", w.Code, w.Body) // 503 in the owner's words, not the internal error
	}
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

func TestProposeMergesDuplicateExistingGroups(t *testing.T) {
	h := newHost(t, "en")
	h.reply = `{"groups":[{"name":"Reading","chats":[1]},{"name":" reading ","chats":[4,1]},{"name":"READING","chats":[3]}]}`
	got, err := Propose(context.Background(), h, 12, now)
	if err != nil {
		t.Fatal(err)
	}
	want := assistantwire.ConversationOrganizeProposal{Hours: 12, Considered: 5, Groups: []assistantwire.ConversationOrganizeGroup{
		{Tag: "Reading", Color: "teal", Existing: true, Conversations: []wireids.ConversationID{"c1", "c3", "c4"}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("proposal\n got %+v\nwant %+v", got, want)
	}
}

func TestProposeUsesFreeColorsAboveGroupsMax(t *testing.T) {
	h := newHost(t, "en")
	// Fill existing groups to GroupsMax using only blue and green, leaving amber/purple/teal/rose/slate/gray free.
	existing := make([]assistantwire.ConversationGroup, convtags.GroupsMax)
	for i := range existing {
		color := "blue"
		if i%2 == 1 {
			color = "green"
		}
		existing[i] = assistantwire.ConversationGroup{Tag: "Existing" + itoa(i), Color: color}
	}
	h.snapshot["conversation_groups"] = existing
	h.reply = `{"groups":[{"name":"Trip","chats":[1,2]},{"name":"Study","chats":[3,4]}]}`
	got, err := Propose(context.Background(), h, 12, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Groups) != 2 {
		t.Fatalf("groups = %+v, want 2", got.Groups)
	}
	if got.Groups[0].Color == "blue" || got.Groups[0].Color == "green" || got.Groups[0].Color == "" {
		t.Fatalf("first proposed group reused an existing color or stayed empty: %+v", got.Groups[0])
	}
	if got.Groups[1].Color == "blue" || got.Groups[1].Color == "green" || got.Groups[1].Color == "" || got.Groups[1].Color == got.Groups[0].Color {
		t.Fatalf("second proposed group collided with existing or first proposed color: %+v", got.Groups)
	}
}

func TestProposeInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		h := newHost(t, "en")
		nExisting := rapid.IntRange(0, convtags.GroupsMax+2).Draw(rt, "nExisting")
		colors := assistantwire.ConversationGroupColors
		existing := make([]assistantwire.ConversationGroup, nExisting)
		usedByExisting := make(map[string]bool)
		for i := range existing {
			c := colors[rapid.IntRange(0, len(colors)-1).Draw(rt, "color")]
			existing[i] = assistantwire.ConversationGroup{Tag: "Exist" + itoa(i), Color: c}
			usedByExisting[c] = true
		}
		h.snapshot["conversation_groups"] = existing

		nChats := rapid.IntRange(minChats, 12).Draw(rt, "nChats")
		rows := make([]map[string]any, nChats)
		for i := range rows {
			rows[i] = row("c"+itoa(i+1), "Chat "+itoa(i+1), time.Duration(i+1)*time.Minute, nil)
		}
		h.snapshot["conversations"] = rows

		nReply := rapid.IntRange(0, 12).Draw(rt, "nReply")
		type rg struct {
			Name  string `json:"name"`
			Chats []int  `json:"chats"`
		}
		replyGroups := make([]rg, nReply)
		for i := range replyGroups {
			var name string
			if nExisting > 0 && rapid.Bool().Draw(rt, "useExisting") {
				idx := rapid.IntRange(0, nExisting-1).Draw(rt, "existingIdx")
				name = existing[idx].Tag
				if rapid.Bool().Draw(rt, "lower") {
					name = strings.ToLower(name)
				}
			} else {
				name = "New" + itoa(rapid.IntRange(0, 8).Draw(rt, "newIdx"))
			}
			nPick := rapid.IntRange(0, 5).Draw(rt, "nPick")
			chats := make([]int, nPick)
			for j := range chats {
				chats[j] = rapid.IntRange(0, nChats+1).Draw(rt, "chatNum")
			}
			replyGroups[i] = rg{Name: name, Chats: chats}
		}
		raw, err := json.Marshal(map[string]any{"groups": replyGroups})
		if err != nil {
			rt.Fatal(err)
		}
		h.reply = string(raw)

		got, err := Propose(context.Background(), h, 12, now)
		if err != nil {
			rt.Fatal(err)
		}
		chatOrder := make(map[wireids.ConversationID]int, nChats)
		for i := range nChats {
			chatOrder[wireids.ConversationID("c"+itoa(i+1))] = i
		}
		seenTag := make(map[string]bool)
		seenChat := make(map[wireids.ConversationID]bool)
		newCount := 0
		freePalette := len(usedByExisting) < len(colors)
		for _, g := range got.Groups {
			key := strings.ToLower(g.Tag)
			if seenTag[key] {
				rt.Fatalf("duplicate group tag %q in %+v", g.Tag, got.Groups)
			}
			seenTag[key] = true
			if len(g.Conversations) == 0 {
				rt.Fatalf("empty group %+v", g)
			}
			prevOrder := -1
			for _, id := range g.Conversations {
				if seenChat[id] {
					rt.Fatalf("duplicate conversation %q across groups %+v", id, got.Groups)
				}
				seenChat[id] = true
				order, ok := chatOrder[id]
				if !ok || order <= prevOrder {
					rt.Fatalf("group %q chats %v not in Recent order", g.Tag, g.Conversations)
				}
				prevOrder = order
			}
			if !g.Existing {
				newCount++
				if !slices.Contains(colors, g.Color) {
					rt.Fatalf("proposed group %q got invalid color %q", g.Tag, g.Color)
				}
				if freePalette && newCount == 1 && usedByExisting[g.Color] {
					rt.Fatalf("first proposed group %q reused existing color %q despite free palette", g.Tag, g.Color)
				}
			}
		}
		if newCount > maxNewGroups {
			rt.Fatalf("newCount=%d > maxNewGroups=%d", newCount, maxNewGroups)
		}
	})
}

func golden(t *testing.T, path, got string) {
	t.Helper()
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("%s differs; UPDATE_GOLDEN=1 and review the diff\n%s", path, got)
	}
}
