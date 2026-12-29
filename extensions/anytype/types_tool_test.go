package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

type typesServer struct {
	srv        *httptest.Server
	mu         sync.Mutex
	reqs       []string
	methods    []string
	pages      map[string]map[int]page[knowledgeObject]
	failStatus int
	hits       int
	ignoreAuth bool
}

func newTypesServer(t *testing.T, pages map[int]page[knowledgeObject]) *typesServer {
	return newTypesServerForSpace(t, "space-1", pages)
}

func newTypesServerForSpace(t *testing.T, space string, pages map[int]page[knowledgeObject]) *typesServer {
	f := &typesServer{pages: map[string]map[int]page[knowledgeObject]{space: pages}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.hits++
		f.reqs = append(f.reqs, r.URL.RequestURI())
		f.methods = append(f.methods, r.Method)
		fail := f.failStatus
		ignoreAuth := f.ignoreAuth
		f.mu.Unlock()
		if !ignoreAuth && r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/v1/spaces/") || !strings.HasSuffix(r.URL.Path, "/objects") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if fail != 0 {
			w.WriteHeader(fail)
			return
		}
		spaceID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/spaces/"), "/objects")
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		f.mu.Lock()
		pg := f.pages[spaceID][offset]
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(pg)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *typesServer) app() *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore("")}
}

func (f *typesServer) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reqs...)
}

func (f *typesServer) recordedMethods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.methods...)
}

func typedObject(id, name, key, typeName string) knowledgeObject {
	return knowledgeObject{ID: id, Name: name, Snippet: "snippet " + id, SpaceID: "space-1", Type: objectType{ID: "type-" + key, TypeKey: key, Name: typeName}}
}

func TestTypesSummaryAggregatesAcrossBoundedPages(t *testing.T) {
	pages := map[int]page[knowledgeObject]{
		0: pageOf([]knowledgeObject{
			typedObject("obj-1", "First", "page", "Page"),
			typedObject("obj-2", "Second", "PAGE", "page"),
			typedObject("obj-3", "Third", "note", "Note"),
		}, true),
		3: pageOf([]knowledgeObject{
			typedObject("obj-4", "Fourth", "page", "Page"),
			typedObject("obj-5", "Fifth", "note", "Note"),
		}, true),
		5: pageOf([]knowledgeObject{
			typedObject("obj-6", "Sixth", "task", "Task"),
		}, false),
	}
	f := newTypesServer(t, pages)
	a := f.app()
	out, err := a.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Anytype types | space: space-1 | pages scanned: 2 | objects scanned: 5 | more pages: yes",
		"- Page (PAGE): 3 objects",
		"- Note (note): 2 objects",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Task") {
		t.Fatalf("default two pages must not scan page three:\n%s", out)
	}
	if strings.Index(out, "- Page") > strings.Index(out, "- Note") {
		t.Fatalf("types not sorted by count:\n%s", out)
	}
	reqs := f.recorded()
	if len(reqs) != 2 || !strings.Contains(reqs[0], "/v1/spaces/space-1/objects?") || !strings.Contains(reqs[0], "offset=0") || !strings.Contains(reqs[0], "limit=50") ||
		!strings.Contains(reqs[1], "offset=3") {
		t.Fatalf("requests = %v", reqs)
	}
	for _, method := range f.recordedMethods() {
		if method != http.MethodGet {
			t.Fatalf("read-only tool sent %s", method)
		}
	}

	out, err = a.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1","pages":5}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"pages scanned: 3 | objects scanned: 6 | more pages: no",
		"- Page (PAGE): 3 objects",
		"- Note (note): 2 objects",
		"- Task (task): 1 objects",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("five-page output missing %q:\n%s", want, out)
		}
	}
	reqs = f.recorded()
	if !strings.Contains(reqs[len(reqs)-1], "offset=5") {
		t.Fatalf("third page offset not requested: %v", reqs)
	}
}

func TestTypesSummarySortsByCountThenLowercaseThenOriginal(t *testing.T) {
	objects := []knowledgeObject{
		typedObject("obj-1", "A", "beta", "Beta"),
		typedObject("obj-2", "B", "beta", "Beta"),
		typedObject("obj-3", "C", "alpha", "alpha"),
		typedObject("obj-4", "D", "Alpha", "Alpha"),
		typedObject("obj-5", "E", "k1", "Same"),
		typedObject("obj-6", "F", "k2", "same"),
		typedObject("obj-7", "G", "k3", "Same"),
		typedObject("obj-8", "H", "k0", "Same"),
	}
	f := newTypesServer(t, map[int]page[knowledgeObject]{0: pageOf(objects, false)})
	a := f.app()
	first, err := a.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	// The alpha group (count 2) and beta group (count 2) tie on count; the
	// lowercase label orders alpha before beta. The count-one types tie on
	// lowercase "same", so the exact original label "Same" sorts before
	// "same", and identical display names break ties by type key.
	wants := []string{
		"- Alpha (Alpha): 2 objects",
		"- Beta (beta): 2 objects",
		"- Same (k0): 1 objects",
		"- Same (k1): 1 objects",
		"- Same (k3): 1 objects",
		"- same (k2): 1 objects",
	}
	last := -1
	for _, want := range wants {
		idx := strings.Index(first, want)
		if idx < 0 || idx <= last {
			t.Fatalf("type ordering wrong for %q:\n%s", want, first)
		}
		last = idx
	}
	for i := 0; i < 5; i++ {
		again, err := a.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1"}`))
		if err != nil || again != first {
			t.Fatalf("type ranking is not deterministic on repeat %d: %v\n%q\n%q", i, err, first, again)
		}
	}
}

func TestTypesTypeKeyFilterMatchesExactlyCaseInsensitive(t *testing.T) {
	objects := []knowledgeObject{
		typedObject("obj-1", "First", "page", "Page"),
		typedObject("obj-2", "Second", "Page", "Page"),
		typedObject("obj-3", "Extra", "page-extra", "Page extra"),
		typedObject("obj-4", "Note", "note", "Note"),
		{ID: "obj-5", Name: "Idea", Snippet: "s", SpaceID: "space-1", Type: objectType{Name: "Idea"}},
	}
	f := newTypesServer(t, map[int]page[knowledgeObject]{0: pageOf(objects, false)})
	a := f.app()
	out, err := a.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1","type_key":"PAGE"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `Anytype type "PAGE" | space: space-1 | pages scanned: 1 | objects scanned: 5 | matched: 2 | more pages: no`) {
		t.Fatalf("matched header:\n%s", out)
	}
	if !strings.Contains(out, "- Object obj-1: First") || !strings.Contains(out, "- Object obj-2: Second") {
		t.Fatalf("matched rows missing:\n%s", out)
	}
	if strings.Contains(out, "obj-3") || strings.Contains(out, "obj-4") || strings.Contains(out, "obj-5") {
		t.Fatalf("non-exact type matched:\n%s", out)
	}

	// Control and BiDi characters are cleaned before matching.
	out, err = a.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1","type_key":" \u202epage\u0000 "}`))
	if err != nil || !strings.Contains(out, "matched: 2") {
		t.Fatalf("sanitized type_key: %v\n%s", err, out)
	}

	// A missing type key falls back to the type name.
	out, err = a.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1","type_key":"idea"}`))
	if err != nil || !strings.Contains(out, "matched: 1") || !strings.Contains(out, "obj-5") {
		t.Fatalf("name fallback: %v\n%s", err, out)
	}

	out, err = a.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1","type_key":"missing"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `matched: 0`) || !strings.Contains(out, `No objects with type "missing" in the scanned objects.`) {
		t.Fatalf("zero-match output:\n%s", out)
	}
}

func TestTypesRejectsInvalidArguments(t *testing.T) {
	f := newTypesServer(t, map[int]page[knowledgeObject]{0: pageOf([]knowledgeObject{typedObject("obj-1", "First", "page", "Page")}, false)})
	a := f.app()
	longKey := strings.Repeat("t", 65)
	longSpace := strings.Repeat("s", 257)
	bad := []string{
		`{}`,
		`{"space_id":null}`,
		`{"space_id":123}`,
		`{"space_id":true}`,
		`{"space_id":""}`,
		`{"space_id":"   "}`,
		`{"space_id":".."}`,
		`{"space_id":"space/1"}`,
		`{"space_id":"space-1","extra":1}`,
		`{"space_id":"space-1","space_id":"space-2"}`,
		`{"space_id":"space-1","SPACE_ID":"space-2"}`,
		"{\"space_id\":\"space-1\",\"\u017fpace_id\":\"space-2\"}",
		`{"space_id":"space-1","type_key":null}`,
		`{"space_id":"space-1","type_key":""}`,
		`{"space_id":"space-1","type_key":"   "}`,
		`{"space_id":"space-1","type_key":"\u200b\u202e"}`,
		`{"space_id":"space-1","type_key":"` + longKey + `"}`,
		`{"space_id":"space-1","type_key":5}`,
		`{"space_id":"space-1","pages":null}`,
		`{"space_id":"space-1","pages":0}`,
		`{"space_id":"space-1","pages":6}`,
		`{"space_id":"space-1","pages":-1}`,
		`{"space_id":"space-1","pages":1.0}`,
		`{"space_id":"space-1","pages":1e1}`,
		`{"space_id":"space-1","pages":"2"}`,
		`{"space_id":"space-1","pages":99999999999999999999}`,
		`{"space_id":"space-1","limit":null}`,
		`{"space_id":"space-1","limit":0}`,
		`{"space_id":"space-1","limit":51}`,
		`{"space_id":"space-1","limit":1.5}`,
		`{"space_id":"space-1","limit":2e1}`,
		`{"space_id":"space-1","limit":"10"}`,
		`{"space_id":"space-1","type_key":"\ud800"}`,
		`{"space_id":"space-1","type_key":"\udc00"}`,
		`{"space_id":"` + longSpace + `"}`,
		`{"space_id":"space-1"} {}`,
		`[]`,
		`null`,
	}
	for _, payload := range bad {
		if _, err := a.callTool(t.Context(), "anytype_types", json.RawMessage(payload)); err == nil {
			t.Errorf("anytype_types accepted invalid args %s", payload)
		}
	}
	if _, err := a.callTool(t.Context(), "anytype_types", json.RawMessage("{\"space_id\":\"space-1\",\"type_key\":\"a\xffb\"}")); err == nil {
		t.Error("anytype_types accepted invalid UTF-8")
	}
	if hits := len(f.recorded()); hits != 0 {
		t.Fatalf("invalid arguments sent %d HTTP requests", hits)
	}

	// A valid surrogate pair and boundary values are accepted.
	out, err := a.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1","type_key":"\ud83d\ude00","pages":5,"limit":50}`))
	if err != nil || !strings.Contains(out, "matched: 0") {
		t.Fatalf("valid surrogate pair rejected: %v\n%s", err, out)
	}
	exactKey := strings.Repeat("k", 64)
	out, err = a.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1","type_key":"`+exactKey+`"}`))
	if err != nil || !strings.Contains(out, "matched: 0") {
		t.Fatalf("64-rune type_key rejected: %v\n%s", err, out)
	}
	exactSpace := strings.Repeat("s", 256)
	if _, err := a.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"`+exactSpace+`"}`)); err != nil {
		t.Fatalf("256-byte space_id rejected: %v", err)
	}

	// Invalid arguments fail before the configuration check.
	unconfigured := newApp()
	if _, err := unconfigured.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1","pages":9}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("unconfigured invalid args error = %v", err)
	}
	if _, err := unconfigured.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1"}`)); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("unconfigured valid args error = %v", err)
	}
}

func TestTypesRequiresConfigurationAndListsTool(t *testing.T) {
	a := newApp()
	raw, err := a.connector(t.Context(), "tools.list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	list, ok := raw.(connectorToolsResponse)
	if !ok {
		t.Fatalf("tools.list returned %T", raw)
	}
	var found *tool
	for i := range list.Tools {
		if list.Tools[i].Name == "anytype_types" {
			found = &list.Tools[i]
		}
	}
	if found == nil {
		t.Fatal("anytype_types is not listed in read tools")
	}
	if found.InputSchema["additionalProperties"] != false {
		t.Fatalf("InputSchema missing additionalProperties:false: %+v", found.InputSchema)
	}
	required, _ := found.InputSchema["required"].([]string)
	if len(required) != 1 || required[0] != "space_id" {
		t.Fatalf("required = %v", found.InputSchema["required"])
	}
	props, _ := found.InputSchema["properties"].(map[string]any)
	for _, name := range []string{"space_id", "type_key", "pages", "limit"} {
		if props[name] == nil {
			t.Fatalf("missing property %s: %+v", name, props)
		}
	}
	pages := props["pages"].(map[string]any)
	if pages["minimum"] != 1 || pages["maximum"] != maxTypeScanPages || pages["default"] != defaultTypeScanPages {
		t.Fatalf("pages schema = %+v", pages)
	}
	limit := props["limit"].(map[string]any)
	if limit["minimum"] != 1 || limit["maximum"] != maxTypeLimit || limit["default"] != defaultTypeLimit {
		t.Fatalf("limit schema = %+v", limit)
	}
	typeKeySchema := props["type_key"].(map[string]any)
	if typeKeySchema["minLength"] != 1 || typeKeySchema["maxLength"] != 64 {
		t.Fatalf("type_key schema = %+v", typeKeySchema)
	}
	spaceSchema := props["space_id"].(map[string]any)
	if spaceSchema["minLength"] != 1 || spaceSchema["maxLength"] != 256 {
		t.Fatalf("space_id schema = %+v", spaceSchema)
	}
	for _, action := range actionTools {
		if action.Name == "anytype_types" {
			t.Fatal("anytype_types must not be a write action tool")
		}
	}
	if _, err := a.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1"}`)); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("unconfigured error = %v", err)
	}
}

func TestTypesLimitHintsRaiseBelowMaximumAndNarrowAtMaximum(t *testing.T) {
	var objects []knowledgeObject
	for i := 0; i < 60; i++ {
		objects = append(objects, typedObject(fmt.Sprintf("obj-%03d", i+1), fmt.Sprintf("Note %d", i+1), "page", "Page"))
	}
	pages := map[int]page[knowledgeObject]{
		0:  pageOf(objects[:50], true),
		50: pageOf(objects[50:], false),
	}
	f := newTypesServer(t, pages)
	a := f.app()
	out, err := a.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1","type_key":"page","limit":5,"pages":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Showing first 5 of 60 matched objects; raise limit to see more.") {
		t.Fatalf("below-max hint:\n%s", out)
	}
	out, err = a.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1","type_key":"page","limit":50,"pages":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Showing first 50 of 60 matched objects; narrow space_id or type_key to see more.") {
		t.Fatalf("max-limit hint:\n%s", out)
	}
	if strings.Contains(out, "raise limit") {
		t.Fatalf("max-limit hint suggests raising limit:\n%s", out)
	}

	var typed []knowledgeObject
	for i := 0; i < 51; i++ {
		typed = append(typed, typedObject(fmt.Sprintf("t-%03d", i+1), "T", fmt.Sprintf("t%02d", i+1), fmt.Sprintf("Type %02d", i+1)))
	}
	tf := newTypesServer(t, map[int]page[knowledgeObject]{
		0:  pageOf(typed[:50], true),
		50: pageOf(typed[50:], false),
	})
	ta := tf.app()
	out, err = ta.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1","limit":5}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Showing top 5 of 51 types; raise limit to see more.") {
		t.Fatalf("type summary below-max hint:\n%s", out)
	}
	out, err = ta.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1","limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Showing top 50 of 51 types; narrow space_id or type_key to see more.") || strings.Contains(out, "raise limit") {
		t.Fatalf("type summary max hint:\n%s", out)
	}
}

func TestTypesOutputStaysWithinCharacterAndByteLimits(t *testing.T) {
	big := strings.Repeat("字", 500)
	var objects []knowledgeObject
	for i := 0; i < 50; i++ {
		item := typedObject(fmt.Sprintf("obj-%03d", i+1), big, "page", "Page")
		item.Snippet = big
		objects = append(objects, item)
	}
	f := newTypesServer(t, map[int]page[knowledgeObject]{0: pageOf(objects, false)})
	out, err := f.app().callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1","type_key":"page","limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(out) || len(out) > maxTypeOutputBytes || utf8.RuneCountInString(out) > maxTypeOutputRunes {
		t.Fatalf("output bounds violated: bytes=%d runes=%d valid=%v", len(out), utf8.RuneCountInString(out), utf8.ValidString(out))
	}
	if !strings.HasSuffix(out, "…") {
		t.Fatalf("clipped output missing ellipsis: %q", out[len(out)-20:])
	}
	if got := clipOutput(strings.Repeat("字", 40000), maxTypeOutputRunes, maxTypeOutputBytes); len(got) > maxTypeOutputBytes || utf8.RuneCountInString(got) > maxTypeOutputRunes || !strings.HasSuffix(got, "…") {
		t.Fatalf("clipOutput multibyte bounds: bytes=%d runes=%d", len(got), utf8.RuneCountInString(got))
	}
	if got := clipOutput(strings.Repeat("a", 100000), maxTypeOutputRunes, maxTypeOutputBytes); len(got) > maxTypeOutputBytes || utf8.RuneCountInString(got) > maxTypeOutputRunes {
		t.Fatalf("clipOutput ASCII bounds: bytes=%d runes=%d", len(got), utf8.RuneCountInString(got))
	}
}

func TestTypesSparsePagesAdvanceOffsetByReturnedCount(t *testing.T) {
	pages := map[int]page[knowledgeObject]{
		0: pageOf([]knowledgeObject{
			typedObject("obj-1", "First", "page", "Page"),
			typedObject("obj-2", "Second", "page", "Page"),
			typedObject("obj-3", "Third", "page", "Page"),
		}, true),
		3: pageOf([]knowledgeObject{
			typedObject("obj-4", "Fourth", "page", "Page"),
			typedObject("obj-5", "Fifth", "page", "Page"),
		}, true),
		5: pageOf([]knowledgeObject{
			typedObject("obj-6", "Sixth", "page", "Page"),
		}, false),
	}
	f := newTypesServer(t, pages)
	out, err := f.app().callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1","pages":2}`))
	if err != nil || !strings.Contains(out, "objects scanned: 5") || !strings.Contains(out, "more pages: yes") {
		t.Fatalf("sparse scan: %v\n%s", err, out)
	}
	reqs := f.recorded()
	if len(reqs) != 2 || !strings.Contains(reqs[1], "offset=3") {
		t.Fatalf("offset did not advance by returned count: %v", reqs)
	}

	var emptyCalls int
	emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		emptyCalls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(pageOf([]knowledgeObject{}, true))
	}))
	t.Cleanup(emptySrv.Close)
	ea := &app{client: newClient(emptySrv.URL, testToken), receipts: newWriteStore("")}
	out, err = ea.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1","pages":5}`))
	if err != nil || !strings.Contains(out, "pages scanned: 1 | objects scanned: 0 | more pages: no") {
		t.Fatalf("empty page scan: %v\n%s", err, out)
	}
	if emptyCalls != 1 {
		t.Fatalf("empty page with has_more caused %d requests", emptyCalls)
	}
}

func TestTypesDeduplicatesIDsAndSkipsInvalidIDs(t *testing.T) {
	objects := []knowledgeObject{
		typedObject("obj-1", "First", "page", "Page"),
		typedObject("obj-1", "First copy", "page", "Page"),
		typedObject("bad/id", "Bad", "page", "Page"),
		typedObject("obj-2", "Second", "note", "Note"),
	}
	f := newTypesServer(t, map[int]page[knowledgeObject]{0: pageOf(objects, false)})
	out, err := f.app().callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "objects scanned: 2") || !strings.Contains(out, "- Page (page): 1 objects") || !strings.Contains(out, "- Note (note): 1 objects") {
		t.Fatalf("dedup output:\n%s", out)
	}
}

func TestTypesTypeKeyRejectsSecretsAndRedactionMarkers(t *testing.T) {
	clearProxyEnv(t)
	f := newTypesServer(t, map[int]page[knowledgeObject]{0: pageOf([]knowledgeObject{typedObject("obj-1", "First", "page", "Page")}, false)})
	a := f.app()
	for _, key := range []string{
		testToken,
		"prefix-" + testToken + "-suffix",
		"[REDACTED]",
		"x [redacted] y",
		"Bearer abc123",
	} {
		args, _ := json.Marshal(map[string]string{"space_id": "space-1", "type_key": key})
		if _, err := a.callTool(t.Context(), "anytype_types", json.RawMessage(args)); err == nil {
			t.Errorf("type_key %q was accepted", key)
		}
	}
	for _, prose := range []string{"Basic setup instructions", "Basic Authentication"} {
		args, _ := json.Marshal(map[string]string{"space_id": "space-1", "type_key": prose})
		if _, err := a.callTool(t.Context(), "anytype_types", json.RawMessage(args)); err != nil {
			t.Fatalf("ordinary prose type_key %q was rejected: %v", prose, err)
		}
	}

	encoded := newTypesServer(t, map[int]page[knowledgeObject]{0: pageOf([]knowledgeObject{typedObject("obj-1", "First", "ab/cd", "Slash")}, false)})
	encoded.ignoreAuth = true
	ea := &app{client: newClient(encoded.srv.URL, "ab/cd"), receipts: newWriteStore("")}
	for _, key := range []string{"ab%2fcd", "ab%2Fcd", url.QueryEscape("ab/cd")} {
		args, _ := json.Marshal(map[string]string{"space_id": "space-1", "type_key": key})
		if _, err := ea.callTool(t.Context(), "anytype_types", json.RawMessage(args)); err == nil {
			t.Errorf("percent-encoded secret type_key %q was accepted", key)
		}
	}
}

func TestTypesOutputIsNormalizedThenRedacted(t *testing.T) {
	clearProxyEnv(t)
	secretType := typedObject("obj-secret-type", "Visible name", "secretkey", "Page "+testToken)
	markerType := typedObject("obj-marker-type", "Marker", "markerkey", "[REDACTED] type")
	safeItem := typedObject("obj-safe", "Title "+testToken+" \u202eend", "page", "Page")
	safeItem.Snippet = "Bearer " + testToken
	f := newTypesServer(t, map[int]page[knowledgeObject]{0: pageOf([]knowledgeObject{secretType, markerType, safeItem}, false)})
	a := f.app()

	summary, err := a.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(summary, testToken) || strings.Contains(summary, "\u202e") {
		t.Fatalf("summary leaked secret or BiDi control:\n%s", summary)
	}
	if !strings.Contains(summary, "[REDACTED]") {
		t.Fatalf("summary missing redaction marker:\n%s", summary)
	}

	matched, err := a.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1","type_key":"page"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(matched, testToken) || strings.Contains(matched, "\u202e") {
		t.Fatalf("matched output leaked secret or BiDi control:\n%s", matched)
	}
	if !strings.Contains(matched, "[REDACTED]") || !strings.Contains(matched, "- Object obj-safe:") {
		t.Fatalf("matched output missing redaction marker or safe object:\n%s", matched)
	}
	if strings.Contains(matched, "obj-secret-type") || strings.Contains(matched, "obj-marker-type") || !strings.Contains(matched, "matched: 1") {
		t.Fatalf("matched output did not skip secret or marker type objects:\n%s", matched)
	}
}

func TestTypesMatchedObjectsSkipSecretAndMarkerTypes(t *testing.T) {
	clearProxyEnv(t)
	objects := []knowledgeObject{
		typedObject("obj-1", "Normal", "page", "Page"),
		typedObject("obj-2", "Secret type name", "page", "Page "+testToken),
		typedObject("obj-3", "Marker type name", "page", "[REDACTED] type"),
		typedObject("obj-4", "Secret type key", "key-"+testToken, "Page"),
		typedObject("obj-5", "Marker type key", "[REDACTED] key", "Page"),
	}
	f := newTypesServer(t, map[int]page[knowledgeObject]{0: pageOf(objects, false)})
	a := f.app()
	out, err := a.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1","type_key":"page"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 1") || !strings.Contains(out, "- Object obj-1: Normal") {
		t.Fatalf("matched filter did not keep only the safe object:\n%s", out)
	}
	for _, skipped := range []string{"obj-2", "obj-3", "obj-4", "obj-5"} {
		if strings.Contains(out, skipped) {
			t.Fatalf("matched filter kept secret/marker type object %s:\n%s", skipped, out)
		}
	}
	if strings.Contains(out, testToken) || strings.Contains(out, "[REDACTED]") {
		t.Fatalf("matched output leaked secret or marker from skipped type:\n%s", out)
	}
}

func TestTypesErrorsAreRedactedAndKeepStatusHealthy(t *testing.T) {
	clearProxyEnv(t)
	secret := testToken
	a := &app{client: newClient("http://127.0.0.1:1", secret), receipts: newWriteStore("")}
	a.client.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("proxyconnect tcp: http://alice:proxypass123@proxy.local:8080 Bearer %s", secret)
	})}
	_, err := a.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1"}`))
	if err == nil {
		t.Fatal("expected transport error")
	}
	for _, leak := range []string{secret, "proxypass123", "alice", "\n"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("error leaked %q: %v", leak, err)
		}
	}

	f := newTypesServer(t, map[int]page[knowledgeObject]{0: pageOf([]knowledgeObject{}, false)})
	f.failStatus = http.StatusInternalServerError
	a2 := f.app()
	if _, err := a2.callTool(t.Context(), "anytype_types", json.RawMessage(`{"space_id":"space-1"}`)); err == nil || !errors.Is(err, errServer) {
		t.Fatalf("500 response error = %v", err)
	}
	if st := a2.status(); st["state"] != "error" {
		t.Fatalf("server error did not record status: %+v", st)
	}
}

func TestTypesConcurrentCallsAreRaceFree(t *testing.T) {
	objects := []knowledgeObject{
		typedObject("obj-1", "First", "page", "Page"),
		typedObject("obj-2", "Second", "note", "Note"),
		typedObject("obj-3", "Third", "page", "Page"),
	}
	f := newTypesServer(t, map[int]page[knowledgeObject]{0: pageOf(objects, false)})
	a := f.app()
	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 4; i++ {
				args := `{"space_id":"space-1"}`
				if (g+i)%2 == 1 {
					args = `{"space_id":"space-1","type_key":"page"}`
				}
				if _, err := a.callTool(t.Context(), "anytype_types", json.RawMessage(args)); err != nil {
					errCh <- err
					return
				}
				_ = a.status()
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestSpacesToolOutputIsNormalizedThenRedacted(t *testing.T) {
	clearProxyEnv(t)
	split := testToken[:8] + "\u200b" + testToken[8:]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(pageOf([]space{{ID: "space-1", Name: "My space \u202e" + split}}, false))
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	out, err := a.callTool(t.Context(), "anytype_spaces", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{testToken, "\u202e", "\u200b"} {
		if strings.Contains(out, leak) {
			t.Fatalf("spaces output leaked %q:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]") || !strings.Contains(out, "My space") {
		t.Fatalf("spaces output missing redaction marker:\n%s", out)
	}
}
