package knowledge

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

func putKBRequest(s *Component, path, body, role, ext string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
	if role != "" {
		req.Header.Set(assistantwire.RoleHeader, role)
	}
	if ext != "" {
		req.Header.Set(assistantwire.ExtensionHeader, ext)
	}
	rec := httptest.NewRecorder()
	serveHTTP(s, rec, req)
	return rec
}

func TestHTTPProjectCreateCreatedAndReplay(t *testing.T) {
	s := newKBService(t, newFakeHub())
	e := kbEng(t, s)
	const (
		path    = "/api/v1/kb/projects/alpha-core"
		payload = `{"create":true,"op_id":"550e8400-e29b-41d4-a716-446655440010","name":"Alpha Core","goal":"Ship atomic create","note":"Initial note"}`
	)
	w := putKBRequest(s, path, payload, "", "")
	if w.Code != http.StatusCreated {
		t.Fatalf("first create status = %d body = %s, want 201", w.Code, w.Body.String())
	}
	if loc := w.Header().Get("Location"); loc != path {
		t.Fatalf("Location = %q, want %q", loc, path)
	}
	var created map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode 201 body: %v (%s)", err, w.Body.String())
	}
	if len(created) != 1 || created["id"] != "alpha-core" {
		t.Fatalf("201 body = %v, want {id: alpha-core}", created)
	}

	// Verify GET detail reflects created fields and strips internal op markers.
	gw := httptest.NewRecorder()
	serveHTTP(s, gw, httptest.NewRequest(http.MethodGet, path, nil))
	if gw.Code != http.StatusOK {
		t.Fatalf("GET created project = %d %s", gw.Code, gw.Body.String())
	}
	if strings.Contains(gw.Body.String(), "_kb_applied_ops") {
		t.Fatalf("GET leaked _kb_applied_ops: %s", gw.Body.String())
	}
	p, ok := e.Store.Project("alpha-core")
	if !ok || p.Name != "Alpha Core" || p.Goal != "Ship atomic create" || p.Note != "Initial note" {
		t.Fatalf("stored project = %+v, ok=%t", p, ok)
	}

	// Subsequent regular update stays intact across idempotent replay of the original create.
	uw := putKBRequest(s, path, `{"note":"Edited later"}`, "", "")
	if uw.Code != http.StatusOK {
		t.Fatalf("regular update = %d %s", uw.Code, uw.Body.String())
	}
	rw := putKBRequest(s, path, payload, "", "")
	if rw.Code != http.StatusCreated || rw.Header().Get("Location") != path {
		t.Fatalf("replay = %d loc=%q body=%s, want 201 %q", rw.Code, rw.Header().Get("Location"), rw.Body.String(), path)
	}
	var replayed map[string]any
	if err := json.Unmarshal(rw.Body.Bytes(), &replayed); err != nil || len(replayed) != 1 || replayed["id"] != "alpha-core" {
		t.Fatalf("replay body = %s, err=%v", rw.Body.String(), err)
	}
	p, _ = e.Store.Project("alpha-core")
	if p.Note != "Edited later" {
		t.Fatalf("replay overwrote later edit: %+v", p)
	}
}

func TestHTTPProjectCreateConflictExactShapeAndNoFuzzyMatch(t *testing.T) {
	s := newKBService(t, newFakeHub())
	e := kbEng(t, s)
	if err := e.Store.PutProject(&kb.Project{
		Slug:    "beta",
		Name:    "Alpha",
		Aliases: []string{"alpha"},
		Kind:    "short",
		Status:  "active",
	}); err != nil {
		t.Fatal(err)
	}

	// Creating canonical ID "alpha" must ignore "beta"'s matching display name and alias.
	w1 := putKBRequest(s, "/api/v1/kb/projects/alpha", `{"create":true,"op_id":"op-alpha-1","name":"Alpha Display","goal":"Original goal"}`, "", "")
	if w1.Code != http.StatusCreated || w1.Header().Get("Location") != "/api/v1/kb/projects/alpha" {
		t.Fatalf("create alpha = %d loc=%q body=%s", w1.Code, w1.Header().Get("Location"), w1.Body.String())
	}
	metaPath := filepath.Join(e.Store.Dir, kb.KindProject, "alpha", "meta.json")
	before, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}

	w2 := putKBRequest(s, "/api/v1/kb/projects/alpha", `{"create":true,"op_id":"op-alpha-2","name":"Attempted Overwrite","goal":"New goal"}`, "", "")
	if w2.Code != http.StatusConflict {
		t.Fatalf("conflict status = %d body = %s, want 409", w2.Code, w2.Body.String())
	}
	var body struct {
		Code     string `json:"code"`
		Error    string `json:"error"`
		Existing struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
			Name string `json:"name"`
			Href string `json:"href"`
		} `json:"existing"`
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode 409 body: %v (%s)", err, w2.Body.String())
	}
	if body.Code != "kb_project_exists" || body.Error != "Project already exists" ||
		body.Existing.Kind != kb.KindProject || body.Existing.ID != "alpha" ||
		body.Existing.Name != "Alpha Display" || body.Existing.Href != "/kb/projects/alpha" {
		t.Fatalf("unexpected 409 payload: %+v (raw=%s)", body, w2.Body.String())
	}
	after, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("409 conflict modified existing project metadata")
	}
}

func TestHTTPProjectCreateConcurrentDoubleCreate(t *testing.T) {
	s := newKBService(t, newFakeHub())
	e := kbEng(t, s)
	const path = "/api/v1/kb/projects/shared-launch"
	payloads := []struct {
		body string
		name string
		goal string
		note string
	}{
		{
			body: `{"create":true,"op_id":"op-double-left","name":"Left Launch","goal":"Left goal","note":"Left note"}`,
			name: "Left Launch", goal: "Left goal", note: "Left note",
		},
		{
			body: `{"create":true,"op_id":"op-double-right","name":"Right Launch","goal":"Right goal","note":"Right note"}`,
			name: "Right Launch", goal: "Right goal", note: "Right note",
		},
	}
	start := make(chan struct{})
	type result struct {
		idx int
		rec *httptest.ResponseRecorder
	}
	results := make(chan result, len(payloads))
	var wg sync.WaitGroup
	for i := range payloads {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			results <- result{idx: idx, rec: putKBRequest(s, path, payloads[idx].body, "", "")}
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)

	winner := -1
	var loser *httptest.ResponseRecorder
	for res := range results {
		switch res.rec.Code {
		case http.StatusCreated:
			if winner >= 0 {
				t.Fatalf("both requests returned 201: %d and %d", winner, res.idx)
			}
			if res.rec.Header().Get("Location") != path {
				t.Fatalf("winner Location = %q, want %q", res.rec.Header().Get("Location"), path)
			}
			winner = res.idx
		case http.StatusConflict:
			loser = res.rec
		default:
			t.Fatalf("request %d unexpected status %d body=%s", res.idx, res.rec.Code, res.rec.Body.String())
		}
	}
	if winner < 0 || loser == nil {
		t.Fatalf("want one 201 and one 409; winner=%d loser=%v", winner, loser)
	}
	var conflict struct {
		Code     string `json:"code"`
		Error    string `json:"error"`
		Existing struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
			Name string `json:"name"`
			Href string `json:"href"`
		} `json:"existing"`
	}
	if err := json.Unmarshal(loser.Body.Bytes(), &conflict); err != nil {
		t.Fatalf("decode loser 409: %v (%s)", err, loser.Body.String())
	}
	want := payloads[winner]
	if conflict.Code != "kb_project_exists" || conflict.Error != "Project already exists" ||
		conflict.Existing.Kind != kb.KindProject || conflict.Existing.ID != "shared-launch" ||
		conflict.Existing.Name != want.name || conflict.Existing.Href != "/kb/projects/shared-launch" {
		t.Fatalf("loser conflict = %+v, want winner %q", conflict, want.name)
	}
	p, ok := e.Store.Project("shared-launch")
	if !ok || p.Name != want.name || p.Goal != want.goal || p.Note != want.note {
		t.Fatalf("stored project = %+v, ok=%t; want %+v", p, ok, want)
	}
}

func TestHTTPProjectCreateHiddenProjectReturns404NoLeak(t *testing.T) {
	f := newFakeHub()
	f.grants = map[string]DocGrant{
		"owner-ext":   docGrant{owner: true},
		"finance-ext": docGrant{categories: []string{"finance"}},
		"plain-ext":   docGrant{},
	}
	s := kbServiceOn(t, f, newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)
	if _, err := e.ApplyUser(kb.KindProject, "secret-health", kb.UserUpdate{
		Create:              new(true),
		OpID:                "op-seed-secret",
		SensitiveCategories: []string{"health"},
		Update:              kb.Update{Name: "Private Medical Plan", Goal: "Confidential"},
	}); err != nil {
		t.Fatalf("seed secret-health: %v", err)
	}
	if _, err := e.ApplyUser(kb.KindProject, "fenced-proj", kb.UserUpdate{
		Create: new(true),
		OpID:   "op-seed-fenced",
		Update: kb.Update{Name: "Fenced Secret Project"},
	}); err != nil {
		t.Fatalf("seed fenced-proj: %v", err)
	}
	fencedChatID := kb.ChatID("fenced-src", "c1")
	if err := e.Store.PutChat(&kb.Chat{
		ID:        fencedChatID,
		Source:    "fenced-src",
		Connector: "fenced-src",
		SourceID:  "c1",
		Projects:  []string{"fenced-proj"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutProject(&kb.Project{
		Slug:   "fenced-proj",
		Name:   "Fenced Secret Project",
		Kind:   "short",
		Status: "active",
		Chats:  []string{fencedChatID},
	}); err != nil {
		t.Fatal(err)
	}
	e.ArchiveFence = func() []kb.ArchiveExclusion {
		return []kb.ArchiveExclusion{kb.ExcludeArchive("fenced-src", nil)}
	}
	if !e.ArchiveHidden(kb.KindProject, "fenced-proj") {
		t.Fatal("fenced-proj fixture is not archive-hidden")
	}

	secretMetaPath := filepath.Join(e.Store.Dir, kb.KindProject, "secret-health", "meta.json")
	secretBefore, err := os.ReadFile(secretMetaPath)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		path string
		role string
		ext  string
		body string
		leak string
	}{
		{
			name: "plain_ext_sensitive",
			path: "/api/v1/kb/projects/secret-health",
			role: roleExtension,
			ext:  "plain-ext",
			body: `{"create":true,"op_id":"op-probe-1","name":"Probe"}`,
			leak: "Private Medical Plan",
		},
		{
			name: "wrong_category_ext_sensitive",
			path: "/api/v1/kb/projects/secret-health",
			role: roleExtension,
			ext:  "finance-ext",
			body: `{"create":true,"op_id":"op-probe-2","name":"Probe"}`,
			leak: "Private Medical Plan",
		},
		{
			name: "ext_header_without_role_header_post_apply_gate",
			path: "/api/v1/kb/projects/secret-health",
			role: "",
			ext:  "plain-ext",
			body: `{"create":true,"op_id":"op-probe-3","name":"Probe"}`,
			leak: "Private Medical Plan",
		},
		{
			name: "archive_fenced_owner",
			path: "/api/v1/kb/projects/fenced-proj",
			role: "",
			ext:  "",
			body: `{"create":true,"op_id":"op-probe-4","name":"Probe"}`,
			leak: "Fenced Secret Project",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := putKBRequest(s, tc.path, tc.body, tc.role, tc.ext)
			if w.Code != http.StatusNotFound {
				t.Fatalf("status = %d body = %s, want 404", w.Code, w.Body.String())
			}
			for _, forbidden := range []string{"kb_project_exists", "existing", tc.leak} {
				if strings.Contains(w.Body.String(), forbidden) {
					t.Fatalf("404 response leaked %q: %s", forbidden, w.Body.String())
				}
			}
		})
	}

	secretAfter, err := os.ReadFile(secretMetaPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(secretBefore, secretAfter) {
		t.Fatal("hidden project probes modified secret-health metadata")
	}

	// Owner-granted extension has read permission and receives 409 kb_project_exists.
	ow := putKBRequest(s, "/api/v1/kb/projects/secret-health", `{"create":true,"op_id":"op-owner-ext","name":"Probe"}`, roleExtension, "owner-ext")
	if ow.Code != http.StatusConflict || !strings.Contains(ow.Body.String(), `"kb_project_exists"`) ||
		!strings.Contains(ow.Body.String(), `"Private Medical Plan"`) {
		t.Fatalf("owner-ext conflict = %d %s, want 409 kb_project_exists", ow.Code, ow.Body.String())
	}
}

func TestHTTPProjectCreateOpIDReusedAndInterruptedRecovery(t *testing.T) {
	dir := t.TempDir()
	s := kbServiceOn(t, newFakeHub(), nil, dir, nil)
	e := kbEng(t, s)
	const (
		opID    = "550e8400-e29b-41d4-a716-446655440099"
		path    = "/api/v1/kb/projects/recover-http"
		payload = `{"create":true,"op_id":"` + opID + `","name":"Recover HTTP","goal":"Goal one","note":"Note one"}`
	)
	w := putKBRequest(s, path, payload, "", "")
	if w.Code != http.StatusCreated {
		t.Fatalf("initial create = %d %s", w.Code, w.Body.String())
	}

	// Reusing op_id on a different target or changed payload returns 409 kb_op_id_reused.
	for _, tc := range []struct {
		name string
		path string
		body string
	}{
		{"different_target", "/api/v1/kb/projects/other-target", payload},
		{"different_goal", path, `{"create":true,"op_id":"` + opID + `","name":"Recover HTTP","goal":"Goal two","note":"Note one"}`},
		{"create_false", path, `{"create":false,"op_id":"` + opID + `","name":"Recover HTTP","goal":"Goal one","note":"Note one"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cw := putKBRequest(s, tc.path, tc.body, "", "")
			if cw.Code != http.StatusConflict {
				t.Fatalf("status = %d body = %s, want 409", cw.Code, cw.Body.String())
			}
			var errBody map[string]any
			if err := json.Unmarshal(cw.Body.Bytes(), &errBody); err != nil || errBody["code"] != "kb_op_id_reused" {
				t.Fatalf("body = %s, want code kb_op_id_reused", cw.Body.String())
			}
		})
	}
	if _, ok := e.Store.Project("other-target"); ok {
		t.Fatal("reused op_id created other-target")
	}

	// Simulate crash between project metadata write and receipt completion.
	sum := sha256.Sum256([]byte(opID))
	receiptPath := filepath.Join(e.Store.Dir, "replay", hex.EncodeToString(sum[:])+".json")
	rawReceipt, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatal(err)
	}
	var receipt map[string]any
	if err := json.Unmarshal(rawReceipt, &receipt); err != nil {
		t.Fatal(err)
	}
	receipt["completed"] = false
	delete(receipt, "result")
	pendingRaw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(receiptPath, pendingRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	// Reopen service on same directory and apply a later edit before retrying opID.
	s.End()
	s2 := kbServiceOn(t, newFakeHub(), nil, dir, nil)
	e2 := kbEng(t, s2)
	if uw := putKBRequest(s2, path, `{"note":"Kept after crash"}`, "", ""); uw.Code != http.StatusOK {
		t.Fatalf("post-crash update = %d %s", uw.Code, uw.Body.String())
	}
	rw := putKBRequest(s2, path, payload, "", "")
	if rw.Code != http.StatusCreated || rw.Header().Get("Location") != path {
		t.Fatalf("pending-receipt recovery = %d loc=%q body=%s, want 201", rw.Code, rw.Header().Get("Location"), rw.Body.String())
	}
	if p, ok := e2.Store.Project("recover-http"); !ok || p.Note != "Kept after crash" {
		t.Fatalf("project after pending recovery = %+v, ok=%t", p, ok)
	}

	// Simulate crash where receipt file was lost completely while meta.json has the create marker.
	s2.End()
	if err := os.Remove(receiptPath); err != nil {
		t.Fatal(err)
	}
	s3 := kbServiceOn(t, newFakeHub(), nil, dir, nil)
	rw2 := putKBRequest(s3, path, payload, "", "")
	if rw2.Code != http.StatusCreated || rw2.Header().Get("Location") != path {
		t.Fatalf("missing-receipt recovery = %d loc=%q body=%s, want 201", rw2.Code, rw2.Header().Get("Location"), rw2.Body.String())
	}
	if p, ok := kbEng(t, s3).Store.Project("recover-http"); !ok || p.Note != "Kept after crash" {
		t.Fatalf("project after missing-receipt recovery = %+v, ok=%t", p, ok)
	}
}

func TestHTTPProjectCreateBadRequestsAndLegacyCompatibility(t *testing.T) {
	s := newKBService(t, newFakeHub())
	e := kbEng(t, s)
	e.HandleKey = []byte("test-handle-key")

	badCases := []struct {
		name string
		path string
		body string
	}{
		{"missing_op_id", "/api/v1/kb/projects/bad-1", `{"create":true,"name":"Bad"}`},
		{"blank_op_id", "/api/v1/kb/projects/bad-2", `{"create":true,"op_id":"  ","name":"Bad"}`},
		{"fuzzy_id_spaces", "/api/v1/kb/projects/My%20Project", `{"create":true,"op_id":"op-bad-3","name":"Bad"}`},
		{"uppercase_id", "/api/v1/kb/projects/Alpha", `{"create":true,"op_id":"op-bad-4","name":"Bad"}`},
		{"merge_into", "/api/v1/kb/projects/bad-5", `{"create":true,"op_id":"op-bad-5","name":"Bad","merge_into":"other"}`},
		{"unmerge", "/api/v1/kb/projects/bad-6", `{"create":true,"op_id":"op-bad-6","name":"Bad","unmerge":true}`},
		{"log", "/api/v1/kb/projects/bad-7", `{"create":true,"op_id":"op-bad-7","name":"Bad","log":"entry"}`},
		{"summary", "/api/v1/kb/projects/bad-8", `{"create":true,"op_id":"op-bad-8","name":"Bad","summary":"text"}`},
		{"chats", "/api/v1/kb/projects/bad-9", `{"create":true,"op_id":"op-bad-9","name":"Bad","chats":["c1"]}`},
		{"people", "/api/v1/kb/projects/bad-10", `{"create":true,"op_id":"op-bad-10","name":"Bad","people":["p1"]}`},
		{"parent", "/api/v1/kb/projects/bad-11", `{"create":true,"op_id":"op-bad-11","name":"Bad","parent":"root"}`},
		{"milestone", "/api/v1/kb/projects/bad-12", `{"create":true,"op_id":"op-bad-12","name":"Bad","milestone":{"title":"M1"}}`},
		{"ack_timeline", "/api/v1/kb/projects/bad-13", `{"create":true,"op_id":"op-bad-13","name":"Bad","ack_timeline_through":10,"ack_timeline_hash":"abc"}`},
		{"retire_memory", "/api/v1/kb/projects/bad-14", `{"create":true,"op_id":"op-bad-14","name":"Bad","retire_memory":[{"id":"m1"}]}`},
		{"stable_identity", "/api/v1/kb/projects/bad-15", `{"create":true,"op_id":"op-bad-15","name":"Bad","stable_identity":[{"kind":"email","value":"a@example.com"}]}`},
		{"unsupported_kind_chats", "/api/v1/kb/chats/chat-1", `{"create":true,"op_id":"op-bad-16","name":"Chat"}`},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			w := putKBRequest(s, tc.path, tc.body, "", "")
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%s status = %d body = %s, want 400", tc.name, w.Code, w.Body.String())
			}
		})
	}

	// Legacy project upsert (omitted create) stays 200 OK without Location header.
	lw := putKBRequest(s, "/api/v1/kb/projects/legacy-proj", `{"name":"Legacy Proj","note":"v1"}`, "", "")
	if lw.Code != http.StatusOK || lw.Header().Get("Location") != "" {
		t.Fatalf("legacy create = %d loc=%q body=%s, want 200", lw.Code, lw.Header().Get("Location"), lw.Body.String())
	}
	// create:false on missing project stays 404.
	mw := putKBRequest(s, "/api/v1/kb/projects/missing-proj", `{"create":false,"note":"nope"}`, "", "")
	if mw.Code != http.StatusNotFound {
		t.Fatalf("create=false missing = %d %s, want 404", mw.Code, mw.Body.String())
	}
	// create:false on existing project stays 200 OK.
	ew := putKBRequest(s, "/api/v1/kb/projects/legacy-proj", `{"create":false,"note":"v2"}`, "", "")
	if ew.Code != http.StatusOK || ew.Header().Get("Location") != "" {
		t.Fatalf("create=false existing = %d loc=%q body=%s, want 200", ew.Code, ew.Header().Get("Location"), ew.Body.String())
	}
	if p, ok := e.Store.Project("legacy-proj"); !ok || p.Note != "v2" {
		t.Fatalf("legacy-proj after update = %+v, ok=%t", p, ok)
	}
	// topics and people create:true remain 200 OK without Location header.
	tw := putKBRequest(s, "/api/v1/kb/topics/perf-topic", `{"create":true,"name":"Performance","note":"topic note"}`, "", "")
	if tw.Code != http.StatusOK || tw.Header().Get("Location") != "" {
		t.Fatalf("topic create = %d loc=%q body=%s, want 200", tw.Code, tw.Header().Get("Location"), tw.Body.String())
	}
	pw := putKBRequest(s, "/api/v1/kb/people/alice-smith", `{"create":true,"name":"Alice","stable_identity":[{"kind":"email","value":"alice@example.com"}]}`, "", "")
	if pw.Code != http.StatusOK || pw.Header().Get("Location") != "" {
		t.Fatalf("person create = %d loc=%q body=%s, want 200", pw.Code, pw.Header().Get("Location"), pw.Body.String())
	}
}
