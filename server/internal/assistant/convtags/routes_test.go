package convtags

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// fakeHost is a tag book and a group list in memory. A conversation id it knows has a machine; "bad id" is no id.
type fakeHost struct {
	tags     map[string][]string
	groups   []group
	filters  []string
	unread   bool
	failTags error
	updates  int
}

func (f *fakeHost) ConversationMachine(_ context.Context, id string) (string, bool) {
	return "mac", id != "bad id"
}

func (f *fakeHost) ConversationTags(_ context.Context, id string) ([]string, bool) {
	return f.tags[id], !f.unread
}

func (f *fakeHost) SetConversationTags(_ context.Context, _ string, id string, tags []string) (bool, error) {
	if f.failTags != nil {
		return false, f.failTags
	}
	tags, err := NormalizeTags(tags)
	if err != nil || slices.Equal(f.tags[id], tags) {
		return false, err
	}
	f.tags[id] = tags
	return true, nil
}

func (f *fakeHost) RenameConversationTag(_ context.Context, from, to string) error {
	for id, tags := range f.tags {
		if renamed, ok := Renamed(tags, from, to); ok {
			f.tags[id] = renamed
		}
	}
	return nil
}

func (f *fakeHost) Groups(context.Context) []group { return Groups(f.groups, f.filters) }

func (f *fakeHost) UpdateGroups(_ context.Context, fn func([]group, []string) ([]group, []string, error)) error {
	groups, filters, err := fn(Groups(f.groups, f.filters), f.filters)
	if err == nil {
		f.groups, f.filters = groups, filters
		f.updates++
	}
	return err
}

func serve(f *fakeHost, method, path, role, body string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	Routes(func(p string, h http.HandlerFunc) { mux.HandleFunc(p, h) }, f)
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if role != "" {
		r.Header.Set(assistantwire.RoleHeader, role)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func move(f *fakeHost, id, body string) *httptest.ResponseRecorder {
	return serve(f, http.MethodPut, "/api/v1/assistant/conversations/"+id+"/group", "", body)
}

func TestMoveToGroup(t *testing.T) {
	f := &fakeHost{tags: map[string][]string{"c1": {"misc", "planning"}}, filters: []string{"planning"}}
	// A new group: the chat leaves "planning" (the filter entry standing in as a group), keeps "misc", and the new
	// group is added at the end with its color; the filter entries are left alone.
	if w := move(f, "c1", `{"group":" trip ","color":"pink"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"changed":true`) {
		t.Fatalf("new group: %d %s", w.Code, w.Body)
	}
	if want := []group{{Tag: "planning", Color: "blue"}, {Tag: "trip", Color: "pink"}}; !reflect.DeepEqual(f.groups, want) ||
		!reflect.DeepEqual(f.tags["c1"], []string{"misc", "trip"}) || !reflect.DeepEqual(f.filters, []string{"planning"}) {
		t.Fatalf("after: groups %v tags %v filters %v", f.groups, f.tags["c1"], f.filters)
	}
	// An existing group is not written again; out of every group keeps the other tags.
	updates := f.updates
	if w := move(f, "c1", `{"group":"planning"}`); w.Code != http.StatusOK || f.updates != updates || !reflect.DeepEqual(f.tags["c1"], []string{"misc", "planning"}) {
		t.Fatalf("existing group: %d %v", w.Code, f.tags["c1"])
	}
	if w := move(f, "c1", `{"group":"planning"}`); !strings.Contains(w.Body.String(), `"changed":false`) {
		t.Fatalf("already there: %s", w.Body)
	}
	if w := move(f, "c1", `{"group":""}`); w.Code != http.StatusOK || !reflect.DeepEqual(f.tags["c1"], []string{"misc"}) {
		t.Fatalf("out: %d %v", w.Code, f.tags["c1"])
	}
}

func TestMoveToGroupRefusals(t *testing.T) {
	f := &fakeHost{tags: map[string][]string{"c1": {"misc"}}, groups: []group{}}
	for name, c := range map[string]struct {
		id, role, body string
		code           int
	}{
		"read-only device": {"c1", "answer", `{"group":"trip"}`, http.StatusForbidden},
		"not an id":        {"bad id", "", `{"group":"trip"}`, http.StatusBadRequest},
		"bad body":         {"c1", "", `{`, http.StatusBadRequest},
		"unknown color":    {"c1", "", `{"group":"trip","color":"red"}`, http.StatusBadRequest},
		"long name":        {"c1", "", `{"group":"` + strings.Repeat("x", TagMaxRunes+1) + `"}`, http.StatusBadRequest},
	} {
		w := serve(f, http.MethodPut, "/api/v1/assistant/conversations/"+strings.ReplaceAll(c.id, " ", "%20")+"/group", c.role, c.body)
		if w.Code != c.code || len(f.groups) != 0 || !reflect.DeepEqual(f.tags["c1"], []string{"misc"}) {
			t.Errorf("%s: %d %s, groups %v tags %v", name, w.Code, w.Body, f.groups, f.tags["c1"])
		}
	}
	f.unread = true
	if w := move(f, "c1", `{"group":"trip"}`); w.Code != http.StatusServiceUnavailable || len(f.groups) != 0 {
		t.Fatalf("unread book: %d", w.Code)
	}
	// A chat that cannot be tagged leaves no new group behind.
	f.unread, f.failTags = false, errors.New("conversation is gone")
	if w := move(f, "c1", `{"group":"trip"}`); w.Code != http.StatusInternalServerError || len(f.groups) != 0 {
		t.Fatalf("untaggable chat: %d %v", w.Code, f.groups)
	}
	f.failTags, f.groups = nil, make([]group, GroupsMax)
	for i := range f.groups {
		f.groups[i] = group{Tag: strings.Repeat("g", i+1), Color: "gray"}
	}
	if w := move(f, "c1", `{"group":"trip"}`); w.Code != http.StatusBadRequest || len(f.groups) != GroupsMax || len(f.tags["c1"]) != 1 {
		t.Fatalf("group limit: %d %v", w.Code, f.tags["c1"])
	}
}

func TestRenameGroup(t *testing.T) {
	f := &fakeHost{
		tags:    map[string][]string{"c1": {"planning", "misc"}, "c2": {"trip"}, "c3": {"misc"}},
		groups:  []group{{Tag: "planning", Color: "blue"}, {Tag: "trip", Color: "green"}},
		filters: []string{"misc", "planning"},
	}
	rename := func(body string) *httptest.ResponseRecorder {
		return serve(f, http.MethodPost, "/api/v1/assistant/conversation-groups/rename", "", body)
	}
	if w := rename(`{"from":"planning","to":" plans "}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"changed":true`) {
		t.Fatalf("rename: %d %s", w.Code, w.Body)
	}
	if !reflect.DeepEqual(f.tags["c1"], []string{"plans", "misc"}) || !reflect.DeepEqual(f.filters, []string{"misc", "plans"}) ||
		!reflect.DeepEqual(f.groups, []group{{Tag: "plans", Color: "blue"}, {Tag: "trip", Color: "green"}}) {
		t.Fatalf("after: tags %v filters %v groups %v", f.tags["c1"], f.filters, f.groups)
	}
	if w := rename(`{"from":"plans","to":"trip"}`); w.Code != http.StatusConflict {
		t.Fatalf("taken name: %d", w.Code)
	}
	if w := rename(`{"from":"gone","to":"new"}`); w.Code != http.StatusNotFound {
		t.Fatalf("not a group: %d", w.Code)
	}
	if w := rename(`{"from":"plans","to":" "}`); w.Code != http.StatusBadRequest {
		t.Fatalf("no name: %d", w.Code)
	}
	if w := rename(`{"from":"plans","to":"plans"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"changed":false`) {
		t.Fatalf("same name: %d %s", w.Code, w.Body)
	}
	if w := serve(f, http.MethodPost, "/api/v1/assistant/conversation-groups/rename", "answer", `{"from":"plans","to":"x"}`); w.Code != http.StatusForbidden {
		t.Fatalf("read-only device: %d", w.Code)
	}
}

// The tags route moved here unchanged: a full replacement, the shared rules, 400 for a broken rule.
func TestTagsRoute(t *testing.T) {
	f := &fakeHost{tags: map[string][]string{}}
	put := func(role, body string) *httptest.ResponseRecorder {
		return serve(f, http.MethodPut, "/api/v1/assistant/conversations/c1/tags", role, body)
	}
	if w := put("", `{"tags":[" planning ","trip","planning"]}`); w.Code != http.StatusOK || !reflect.DeepEqual(f.tags["c1"], []string{"planning", "trip"}) {
		t.Fatalf("put: %d %v", w.Code, f.tags["c1"])
	}
	if w := put("", `{"tags":["`+strings.Repeat("好", TagMaxRunes+1)+`"]}`); w.Code != http.StatusBadRequest {
		t.Fatalf("over-long: %d", w.Code)
	}
	if w := put("answer", `{"tags":[]}`); w.Code != http.StatusForbidden || len(f.tags["c1"]) != 2 {
		t.Fatalf("read-only: %d", w.Code)
	}
}
