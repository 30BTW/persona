package todocli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/clitext"
)

const testToken = "fixture-device-credential"

func setup(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	t.Setenv("PERSONA_HOME", t.TempDir())
	t.Setenv("PERSONA_TODO_TOKEN", testToken)
	t.Chdir(t.TempDir())
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken || strings.Contains(r.RequestURI, testToken) {
			t.Error("incorrect credential routing")
		}
		handler(w, r)
	}))
	t.Cleanup(s.Close)
	t.Setenv("PERSONA_TODO_HUB", s.URL)
}

func runJSON(t *testing.T, args ...string) string {
	t.Helper()
	var out strings.Builder
	err := Run(t.Context(), append(args, "--json"), strings.NewReader("from stdin\n"), &out)
	if err != nil || !json.Valid([]byte(out.String())) || strings.Contains(out.String(), testToken) {
		t.Fatalf("%s: expected JSON, got error %v", args[0], err)
	}
	return out.String()
}

const rows = `{"todos":[{"id":"todo_ab1","manager":"other","title":"Garden","notes":"Seeds","effective_direction_name":"Home"},{"id":"todo_ab2","title":"Done","done_at":"2026-01-01T00:00:00Z"}]}`

func TestListResolveAndShow(t *testing.T) {
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("unexpected write")
		}
		if r.URL.Path != todosPath && r.URL.Query().Get("manager") != "other" {
			t.Error("lost manager")
		}
		switch r.URL.Path {
		case todosPath:
			io.WriteString(w, rows)
		case todosPath + "/todo_ab1":
			io.WriteString(w, `{"todo":{"id":"todo_ab1","title":"Garden","notes":"Full\nnotes"},"rounds_total":3,"rounds":[{"id":"old"}]}`)
		case todosPath + "/todo_ab1/decisions":
			io.WriteString(w, `{"decisions":[{"question":"Where?","choice":"Outside","reason":"Light"}]}`)
		case todosPath + "/todo_ab1/timeline":
			if r.URL.Query().Get("limit") != "1" {
				t.Error("wrong timeline limit")
			}
			io.WriteString(w, `{"rounds":[{"id":"latest","entries":[{"text":"Planted"}]}]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	if s := runJSON(t, "ls", "seed", "--direction", "hom"); !strings.Contains(s, "Garden") || strings.Contains(s, "ab2") {
		t.Fatal(s)
	}
	if s := runJSON(t, "ls", "--all"); !strings.Contains(s, "ab2") {
		t.Fatal(s)
	}
	if s := runJSON(t, "ls", "--direction", "Work"); strings.TrimSpace(s) != "[]" {
		t.Fatal(s)
	}
	for _, ref := range []string{"ab", "todo_ab", "b1", "unknown"} {
		if err := Run(t.Context(), []string{"show", ref}, nil, io.Discard); err == nil {
			t.Errorf("accepted %q", ref)
		}
	}
	s := runJSON(t, "show", "ab1", "--rounds", "1")
	for _, want := range []string{"Planted", "Outside", "Light", `Full\nnotes`} {
		if !strings.Contains(s, want) {
			t.Error(s)
		}
	}
	if strings.Contains(s, "old") {
		t.Error(s)
	}
	if s = runJSON(t, "show", "todo_ab1", "--rounds", "0"); strings.Contains(s, "old") {
		t.Error(s)
	}
}

func TestBindingsAndWrites(t *testing.T) {
	requests := make(chan string, 10)
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == todosPath {
			io.WriteString(w, rows)
			return
		}
		if r.URL.Query().Get("manager") != "assistant" {
			t.Error("wrong manager")
		}
		if r.Method != "GET" {
			body, _ := io.ReadAll(r.Body)
			requests <- r.Method + " " + r.URL.Path + " " + string(body)
		}
		if r.URL.Path == todosPath+"/todo_new/decisions" {
			io.WriteString(w, `{"decision":{"id":"decision1","choice":"Yes"}}`)
			return
		}
		io.WriteString(w, `{"todo":{"id":"todo_new","title":"Plant","notes":"Old"}}`)
	})
	runJSON(t, "new", "Plant", "--note", "Old", "--bind")
	if st, err := os.Stat(bindingPath()); err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("expected private bindings")
	}
	if err := os.Mkdir("child", 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir("child")
	runJSON(t, "note", "Progress")
	runJSON(t, "note", "--stdin", "--replace")
	runJSON(t, "decide", "Ready?", "Yes", "--reason", "Sunny")
	runJSON(t, "done")
	runJSON(t, "done", "--reopen")
	for _, want := range []string{
		`POST /api/v1/todos {"notes":"Old","title":"Plant"}`,
		`PATCH /api/v1/todos/todo_new {"notes":"Old\n\n[STAMP] Progress"}`,
		`PATCH /api/v1/todos/todo_new {"notes":"from stdin"}`,
		`POST /api/v1/todos/todo_new/decisions {"question":"Ready?","choice":"Yes","reason":"Sunny"}`,
		`PATCH /api/v1/todos/todo_new {"done":true}`,
		`PATCH /api/v1/todos/todo_new {"done":false}`,
	} {
		select {
		case got := <-requests:
			if regexp.MustCompile(`\d{4}-\d\d-\d\d \d\d:\d\d`).ReplaceAllString(got, "STAMP") != want {
				t.Errorf("got %s, want %s", got, want)
			}
		default:
			t.Errorf("missing %s", want)
		}
	}
	runJSON(t, "bind", "ab1")
	t.Setenv("PERSONA_TODO_TOKEN", "")
	if s := runJSON(t, "bindings"); !strings.Contains(s, "todo_ab1") || !strings.Contains(s, "todo_new") {
		t.Fatal(s)
	}
	if s := runJSON(t, "unbind"); !strings.Contains(s, "todo_ab1") {
		t.Fatal(s)
	}
	if s := runJSON(t, "unbind"); !strings.Contains(s, "todo_new") {
		t.Fatal(s)
	}
	if s := runJSON(t, "bindings"); strings.TrimSpace(s) != "{}" {
		t.Fatal(s)
	}
}

func TestUsageAndFailures(t *testing.T) {
	for _, args := range [][]string{nil, {"delete", "x"}, {"show", "--rounds", "-1"}, {"ls", "a", "b"}, {"done", "--replace"}, {"note", "x", "text", "--stdin"}, {"new"}, {"decide", "a"}, {"bindings", "extra"}, {"bind"}, {"help", "extra"}} {
		var usage clitext.UsageError
		if err := Run(t.Context(), args, nil, io.Discard); !errors.As(err, &usage) {
			t.Errorf("%v: %v", args, err)
		}
	}
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("closed_limit") {
			http.Error(w, testToken, 403)
			return
		}
		fmt.Fprintf(w, `{"todos":[{"id":"todo_x","title":"hello\u001b"}]}`)
	})
	file := filepath.Join(t.TempDir(), "credential")
	if err := os.WriteFile(file, []byte(testToken), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_TODO_TOKEN", "")
	var out strings.Builder
	if err := Run(t.Context(), []string{"ls", "--token-file", file}, nil, &out); err == nil || strings.Contains(err.Error(), testToken) || out.Len() != 0 {
		t.Fatal("unsafe error")
	}
	if err := Run(t.Context(), []string{"ls", "--all", "--token-file", file}, nil, &out); err != nil || !strings.Contains(out.String(), "hello<ESC>") {
		t.Fatal("unsafe terminal output")
	}
	if err := os.WriteFile(bindingPath(), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Run(t.Context(), []string{"unbind"}, nil, io.Discard); err == nil {
		t.Fatal("ignored broken file")
	}
}

func TestExactIDAndSafeBinding(t *testing.T) {
	if got, err := resolve([]todo{{ID: "todo_12"}, {ID: "todo_1"}}, "todo_1"); err != nil || got.ID != "todo_1" {
		t.Fatal("exact ID lost to prefix")
	}
	if _, err := resolve([]todo{{ID: "todo_1", Manager: "a"}, {ID: "todo_1", Manager: "b"}}, "todo_1"); err == nil {
		t.Fatal("ambiguous manager")
	}
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			io.WriteString(w, `{"todo":{"id":"todo_created","title":"Plant"}}`)
			return
		}
		fmt.Fprintf(w, `{"todos":[{"id":"todo_x","title":%q}]}`, testToken)
	})
	for _, args := range [][]string{{"bind", "todo_x"}, {"ls", "--json"}, {"ls"}} {
		var out strings.Builder
		if err := Run(t.Context(), args, nil, &out); err == nil || strings.Contains(err.Error(), testToken) || out.Len() != 0 {
			t.Fatal("credential reflected")
		}
	}
	if _, err := os.Stat(bindingPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("saved reflected token")
	}
	if err := os.WriteFile(bindingPath(), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Run(t.Context(), []string{"new", "Plant", "--bind"}, nil, io.Discard); err == nil || !strings.Contains(err.Error(), "todo_created") {
		t.Fatalf("missing created ID: %v", err)
	}
}
