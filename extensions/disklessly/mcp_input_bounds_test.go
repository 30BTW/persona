package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestMCPAdviseGoalBounds(t *testing.T) {
	a := newTestApp(t)
	srv := &mcpServer{store: a.db(), runner: fakeRunner}
	if _, err := srv.call(context.Background(), "disklessly_advise", json.RawMessage(`{"goal":{"free_gib":100001}}`)); err == nil {
		t.Fatal("goal.free_gib above the schema maximum was accepted")
	}
	if _, err := srv.call(context.Background(), "disklessly_advise", json.RawMessage(`{"goal":{"free_gib":100000}}`)); err != nil {
		t.Fatalf("goal.free_gib at the schema maximum refused: %v", err)
	}
	if _, err := srv.call(context.Background(), "disklessly_advise", json.RawMessage(`{"goal":{"free_gib":0}}`)); err == nil {
		t.Fatal("goal.free_gib below the schema exclusiveMinimum was accepted")
	}
	if _, err := srv.call(context.Background(), "disklessly_advise", json.RawMessage(`{"goal":{"fullest":true}}`)); err != nil {
		t.Fatalf("goal without free_gib refused: %v", err)
	}
	if _, err := srv.call(context.Background(), "disklessly_advise", json.RawMessage(`{"goal":{"free_gib":-1}}`)); err == nil {
		t.Fatal("negative goal.free_gib was accepted")
	}
}

func TestMCPSessionsFindInputBounds(t *testing.T) {
	a := newTestApp(t)
	seedFindTimezoneState(t, a)
	srv := &mcpServer{store: a.db(), runner: func(context.Context, *Machine, string, time.Duration) (string, error) {
		return "", nil
	}}
	many := make([]string, 13)
	for i := range many {
		many[i] = "word"
	}
	rawMany, _ := json.Marshal(map[string]any{"keywords": many})
	if _, err := srv.call(context.Background(), "disklessly_sessions_find", rawMany); err == nil {
		t.Fatal("more than 12 keywords were accepted")
	}
	twelve := make([]string, 12)
	for i := range twelve {
		twelve[i] = "word"
	}
	rawTwelve, _ := json.Marshal(map[string]any{"keywords": twelve})
	if _, err := srv.call(context.Background(), "disklessly_sessions_find", rawTwelve); err != nil {
		t.Fatalf("12 keywords refused: %v", err)
	}
	longKeyword, _ := json.Marshal(map[string]any{"keywords": []string{strings.Repeat("k", 201)}})
	if _, err := srv.call(context.Background(), "disklessly_sessions_find", longKeyword); err == nil {
		t.Fatal("a 201-rune keyword was accepted")
	}
	if _, err := srv.call(context.Background(), "disklessly_sessions_find", json.RawMessage(`{"keywords":null}`)); err != nil {
		t.Fatalf("legal JSON null keywords refused: %v", err)
	}
	longProject, _ := json.Marshal(map[string]any{"project": strings.Repeat("p", 201)})
	if _, err := srv.call(context.Background(), "disklessly_sessions_find", longProject); err == nil {
		t.Fatal("a 201-rune project was accepted")
	}
}

func TestMCPSessionsSearchQueryBounds(t *testing.T) {
	a := newTestApp(t)
	srv := &mcpServer{store: a.db(), runner: func(context.Context, *Machine, string, time.Duration) (string, error) {
		return "", nil
	}}
	over, _ := json.Marshal(map[string]any{"query": strings.Repeat("a", 2001)})
	if _, err := srv.call(context.Background(), "disklessly_sessions_search", over); err == nil {
		t.Fatal("a 2001-rune search query was accepted")
	}
	atLimit, _ := json.Marshal(map[string]any{"query": strings.Repeat("a", 2000)})
	if _, err := srv.call(context.Background(), "disklessly_sessions_search", atLimit); err != nil {
		t.Fatalf("a 2000-rune search query refused: %v", err)
	}
}

func TestRestoreColdRejectsOversizedEntryID(t *testing.T) {
	st := &State{}
	m := &Machine{ID: "box", Host: "box", Name: "box", Enabled: true}
	st.Machines = []*Machine{m}
	called := false
	runner := func(context.Context, *Machine, string, time.Duration) (string, error) {
		called = true
		return "", nil
	}
	longID := strings.Repeat("a", 600)
	if _, _, err := RestoreCold(context.Background(), runner, st, m, longID, t0); err == nil {
		t.Fatal("oversized session entry id was accepted")
	}
	if called {
		t.Fatal("oversized session entry id reached the runner")
	}
}

func TestMCPCleanAndOffloadExcludeBounds(t *testing.T) {
	a := newTestApp(t)
	srv := &mcpServer{store: a.db(), runner: func(ctx context.Context, m *Machine, script string, d time.Duration) (string, error) {
		if strings.Contains(script, "__dkl_refs") {
			return "@@REFS_OK\n", nil
		}
		return fakeRunner(ctx, m, script, d)
	}}
	many := make([]string, 2001)
	for i := range many {
		many[i] = "keep-me"
	}
	rawMany, _ := json.Marshal(map[string]any{"machine": "local", "dry_run": true, "exclude_sessions": many})
	if _, err := srv.call(context.Background(), "disklessly_clean", rawMany); err == nil {
		t.Fatal("more than 2000 excluded sessions were accepted")
	}
	longEntry, _ := json.Marshal(map[string]any{"machine": "local", "dry_run": true, "exclude_sessions": []string{strings.Repeat("e", 4097)}})
	if _, err := srv.call(context.Background(), "disklessly_clean", longEntry); err == nil {
		t.Fatal("a 4097-byte excluded session was accepted")
	}
	if _, err := srv.call(context.Background(), "disklessly_clean", json.RawMessage(`{"machine":"local","dry_run":true,"exclude_sessions":null}`)); err != nil {
		t.Fatalf("legal JSON null exclude_sessions refused: %v", err)
	}
	rawOffload, _ := json.Marshal(map[string]any{"machine": "local", "dry_run": true, "exclude_sessions": many})
	if _, err := srv.call(context.Background(), "disklessly_sessions_offload", rawOffload); err == nil {
		t.Fatal("offload accepted more than 2000 excluded sessions")
	}
}

func TestMCPFilesOffloadRejectsOversizedPath(t *testing.T) {
	a := newTestApp(t)
	m := &mcpServer{store: a.db(), runner: fakeRunner}
	longPath := "/" + strings.Repeat("a", 4096)
	out, err := m.filesOffload(context.Background(), "local", []string{longPath}, true)
	if err != nil {
		t.Fatalf("filesOffload: %v", err)
	}
	res, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("result %T", out)
	}
	checks, ok := res["items"].([]pathCheck)
	if !ok || len(checks) != 1 || checks[0].Code != "bad_path" {
		t.Fatalf("oversized path check = %#v, want bad_path", res["items"])
	}
	atLimit := "/" + strings.Repeat("a", 4095)
	out, err = m.filesOffload(context.Background(), "local", []string{atLimit}, true)
	if err != nil {
		t.Fatalf("filesOffload at limit: %v", err)
	}
	checks = out.(map[string]any)["items"].([]pathCheck)
	if checks[0].Code == "bad_path" {
		t.Fatalf("a 4096-byte path was refused as bad_path")
	}
}

func TestMCPArgsRejectsTrailingJSON(t *testing.T) {
	a := newTestApp(t)
	srv := &mcpServer{store: a.db(), runner: fakeRunner}
	if _, err := srv.call(context.Background(), "disklessly_history", json.RawMessage(`{"limit":5}`)); err != nil {
		t.Fatalf("valid args refused: %v", err)
	}
	if _, err := srv.call(context.Background(), "disklessly_history", json.RawMessage(`{"limit":5}{"limit":9}`)); err == nil {
		t.Fatal("trailing JSON after the arguments was accepted")
	}
	if _, err := srv.call(context.Background(), "disklessly_history", json.RawMessage(`{"limit":5} trailing`)); err == nil {
		t.Fatal("trailing garbage after the arguments was accepted")
	}
}

func TestMachineUpsertBounds(t *testing.T) {
	a := newTestApp(t)
	srv := &mcpServer{store: a.db(), runner: fakeRunner}
	callUpsert := func(args map[string]any) error {
		raw, _ := json.Marshal(args)
		_, err := srv.call(context.Background(), "disklessly_machine_upsert", raw)
		return err
	}
	if err := callUpsert(map[string]any{"host": "box-1", "name": strings.Repeat("n", 301)}); err == nil {
		t.Fatal("a 301-rune machine name was accepted")
	}
	if err := callUpsert(map[string]any{"host": "box-2", "name": strings.Repeat("n", 300)}); err != nil {
		t.Fatalf("a 300-rune machine name refused: %v", err)
	}
	if err := callUpsert(map[string]any{"host": "box-7", "port": 70000}); err == nil {
		t.Fatal("an out-of-range SSH port was accepted")
	}
	if err := callUpsert(map[string]any{"host": "box-8", "port": 65535}); err != nil {
		t.Fatalf("a valid SSH port refused: %v", err)
	}
	if err := callUpsert(map[string]any{"host": "box-3", "user": strings.Repeat("u", 129)}); err == nil {
		t.Fatal("a 129-byte SSH user was accepted")
	}
	if err := callUpsert(map[string]any{"host": "box-4", "identity_file": "/" + strings.Repeat("i", 4096)}); err == nil {
		t.Fatal("a 4097-byte identity file was accepted")
	}
	if err := callUpsert(map[string]any{"host": "box-5", "identity_file": "/" + strings.Repeat("i", 4095)}); err != nil {
		t.Fatalf("a 4096-byte identity file refused: %v", err)
	}
	if err := callUpsert(map[string]any{"host": "box-6", "name": "line\nbreak"}); err == nil {
		t.Fatal("a machine name with a newline was accepted")
	}
}

func TestDiscoveryKeepsLongSSHNamesWithinBounds(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	alias := strings.Repeat("a", 120)
	hostname := strings.Repeat("b", 250)
	body := "Host " + alias + "\n  HostName " + hostname + "\n  User dev\n"
	if err := os.WriteFile(filepath.Join(home, ".ssh", "config"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	st := &State{}
	st.DiscoverMachines(home, t0)
	found := false
	for _, m := range st.Machines {
		if m.Host != alias {
			continue
		}
		found = true
		if n := utf8.RuneCountInString(m.Name); n > maxMachineNameRunes {
			t.Fatalf("discovered name %d runes exceeds bound", n)
		}
	}
	if !found {
		t.Fatal("long SSH entry was dropped by the machine name bound")
	}
}

func TestOffloadAnswersFitTheSchemaForLongPathsAndIDs(t *testing.T) {
	longPath := "/Users/dev/" + strings.Repeat("p", 5000)
	longID := "file:" + strings.Repeat("i", 300)
	inv := fitOffloadSchema(offloadInventoryResult{
		State: invReady, At: 1, TotalBytes: 7,
		Items: []offloadItem{{ID: longID, Name: "n", Kind: "file", Bytes: 7, OriginPath: longPath, StubPath: longPath, Restorable: true}},
	})
	if err := wire.Validate("OffloadInventory", inv); err != nil {
		t.Fatalf("inventory with long path/id violates schema: %v", err)
	}
	run := fitOffloadSchema(map[string]any{"status": "ok", "items": []runItem{{Path: longPath, OK: true}}})
	if err := wire.Validate("OffloadRunResult", run); err != nil {
		t.Fatalf("run result with long path violates schema: %v", err)
	}
	job := fitOffloadSchema(map[string]any{
		"state": ojDone, "done_bytes": 0, "total_bytes": 0,
		"items": []offloadJobItem{{Path: longPath, ID: longID, Status: "done"}},
	})
	if err := wire.Validate("OffloadJob", job); err != nil {
		t.Fatalf("job with long path/id violates schema: %v", err)
	}
	raw, _ := json.Marshal(job)
	var back struct {
		Items []offloadJobItem `json:"items"`
	}
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Items) != 1 || len([]rune(back.Items[0].Path)) != 4096 || len([]rune(back.Items[0].ID)) != 200 {
		t.Fatalf("clipped job item = %+v", back.Items)
	}
}

func TestCLIJSONParsingMatchesEncodingJSON(t *testing.T) {
	var list cliList
	if !parseCLIJSONLine([]string{`{"OK":true,"Entries":null}`}, &list) || len(list.Entries) != 0 {
		t.Fatalf("case-variant ok/null entries rejected: %+v", list)
	}
	var direct struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal([]byte(`{"ok":false,"OK":true}`), &direct); err != nil {
		t.Fatal(err)
	}
	var rep sessionReport
	ok := parseCLIJSONLine([]string{`{"ok":false,"OK":true}`}, &rep)
	if ok != direct.OK || rep.OK != direct.OK {
		t.Fatalf("duplicate case-variant key did not follow encoding/json: parsed ok=%v field=%v direct=%v", ok, rep.OK, direct.OK)
	}
	if parseCLIJSONLine([]string{`{"ok":true,"OK":false}`}, &sessionReport{}) {
		t.Fatal("last duplicate key false should reject the payload")
	}
	var nulls sessionReport
	if !parseCLIJSONLine([]string{`{"ok":true,"applied":false,"cold":null,"skipped":null,"keptLocal":null,"archived":null}`}, &nulls) ||
		len(nulls.Cold) != 0 || len(nulls.Archived) != 0 {
		t.Fatalf("null slices rejected: %+v", nulls)
	}
}
