package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
)

const unshownID = "todo_00000000000000aa"

func serveUnnamed(answer http.HandlerFunc) (*httptest.ResponseRecorder, *int) {
	asked := new(int)
	w := httptest.NewRecorder()
	Unnamed(w, httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil), answer, func(_ context.Context, _, tokens []string) taskview.Names {
		*asked++
		if !slices.Contains(tokens, unshownID) {
			return taskview.NamesWithout(nil, nil, nil, nil, "Related to-do")
		}
		return taskview.NamesWithout(map[string]string{unshownID: "Another"}, nil, nil, nil, "Related to-do")
	})
	return w, asked
}

func TestUnnamedTellsTheFinishedAnswer(t *testing.T) {
	w, asked := serveUnnamed(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("ETag", `W/"1"`)
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"kept by to`))
		_, _ = w.Write([]byte(`do_00000000000000aa (Another)","part_of":"` + unshownID + `"}`))
	})
	if w.Code != http.StatusConflict || w.Body.String() != `{"error":"kept by Related to-do (Related to-do)"}` {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if *asked != 1 || w.Header().Get("ETag") == `W/"1"` {
		t.Errorf("asked %d times, ETag %q: it validates the answer before", *asked, w.Header().Get("ETag"))
	}
}

func TestUnnamedValidatesTheAnswerItGives(t *testing.T) {
	read := func(tag string) *httptest.ResponseRecorder {
		w, r := httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/tasks", nil)
		if tag != "" {
			r.Header.Set("If-None-Match", tag)
		}
		Unnamed(w, r, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", `W/"1"`)
			_, _ = w.Write([]byte(`{"part_of":"` + unshownID + `"}`))
		}, func(context.Context, []string, []string) taskview.Names {
			return taskview.NamesWithout(map[string]string{unshownID: "Another"}, nil, nil, nil, "Related to-do")
		})
		return w
	}
	first := read("")
	if again := read(first.Header().Get("ETag")); again.Code != http.StatusNotModified || again.Body.Len() != 0 {
		t.Errorf("read again: %d %s", again.Code, again.Body)
	}
	if other := read(`W/"other"`); other.Code != http.StatusOK || other.Body.String() != first.Body.String() {
		t.Errorf("read with another's validator: %d %s", other.Code, other.Body)
	}
}

func TestUnnamedRefusesAnUnshownTodoAsAMissingOne(t *testing.T) {
	for _, id := range []string{unshownID, "todo_00000000000000cc"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPatch, "/api/v1/todos/todo_00000000000000bb", strings.NewReader(`{"part_of":"`+id+`"}`))
		Unnamed(w, r, func(w http.ResponseWriter, r *http.Request) {
			var in map[string]string
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Error(err)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error": "no to-do ` + in["part_of"] + `"}`))
		}, func(context.Context, []string, []string) taskview.Names {
			return taskview.NamesWithout(map[string]string{unshownID: "Another"}, nil, nil, nil, "Related to-do")
		})
		if want := `{"error": "no to-do ` + id + `"}`; w.Code != http.StatusBadRequest || w.Body.String() != want {
			t.Errorf("%d %s, want %s", w.Code, w.Body, want)
		}
	}
}

func TestUnnamedPassesWhatNamesNoOtherTodo(t *testing.T) {
	for _, tc := range []struct {
		what, kind, body string
		asked            int
	}{
		{"no to-do", "application/json", `{"b":1, "a":2}`, 0},
		{"a to-do it is shown", "application/json", `{"b":1, "a":"todo_00000000000000bb"}`, 1},
		{"an answer of no type", "", `{"b":1}`, 0},
		{"an image", "image/png", "todo_00000000000000aa", 0},
		{"lines of JSON", "application/x-ndjson", "{}\n{}\n", 0},
	} {
		w, asked := serveUnnamed(func(w http.ResponseWriter, _ *http.Request) {
			if tc.kind != "" {
				w.Header().Set("Content-Type", tc.kind)
			}
			w.Header().Set("ETag", `W/"1"`)
			_, _ = w.Write([]byte(tc.body))
		})
		if w.Code != http.StatusOK || w.Body.String() != tc.body || w.Header().Get("ETag") == "" || *asked != tc.asked {
			t.Errorf("%s: %d %q, asked %d times", tc.what, w.Code, w.Body, *asked)
		}
	}
}

func TestUnnamedKeepsAnAnswerWithoutABodyAndAStream(t *testing.T) {
	w, _ := serveUnnamed(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotModified)
	})
	if w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Errorf("%d %q", w.Code, w.Body)
	}
	w, _ = serveUnnamed(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: 1\n\n"))
		w.(http.Flusher).Flush()
	})
	if !w.Flushed || !strings.HasPrefix(w.Body.String(), "data: 1") {
		t.Errorf("flushed %v, %q", w.Flushed, w.Body)
	}
	w, _ = serveUnnamed(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"a":"` + unshownID + `"`))
	})
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), unshownID) {
		t.Errorf("an answer that cannot be read = %d %q, want it refused", w.Code, w.Body)
	}
}
