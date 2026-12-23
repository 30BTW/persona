package routes

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"

	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Unnamed serves r with next to a reader who is not shown every to-do, and leaves out of the JSON it answers what tells
// which the others are (taskview.Names): the last step, once the answer is whole, so nothing puts a name back after it.
// names are the Names of that reader for an answer about subject, the to-do of the route, which tokens may name; it is
// asked once an answer. An answer that is no JSON passes as it is written, and so does one with no to-do in it.
func Unnamed(w http.ResponseWriter, r *http.Request, next http.HandlerFunc, names func(ctx context.Context, subject, tokens []string) taskview.Names) {
	held, sent := &heldAnswer{ResponseWriter: w}, bytes.NewBufferString(r.URL.RequestURI())
	if r.Body != nil {
		r.Body = readBody{io.TeeReader(r.Body, sent), r.Body}
	}
	r = r.WithContext(taskview.Judging(r.Context()))
	next(held, r)
	if held.passing || held.status == 0 && held.body.Len() == 0 {
		return
	}
	body := held.body.Bytes()
	if subject, tokens := taskview.TodoTokens([]byte(r.URL.Path)), taskview.TodoTokens(body); len(body) > 0 && len(subject)+len(tokens) > 0 {
		n := names(r.Context(), subject, tokens)
		if held.status >= http.StatusBadRequest {
			n = n.Refusing(taskview.TodoTokens(sent.Bytes()))
		}
		told, err := n.Answer(body)
		if err != nil {
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		if !bytes.Equal(told, body) {
			body = told
			w.Header().Del("Content-Length")
			if w.Header().Get("ETag") != "" { // it validates the answer as it was before
				tag := assistantwire.TaskListETag(body)
				w.Header().Set("ETag", tag)
				if held.status == 0 && assistantwire.WeakETagMatches(r.Header.Values("If-None-Match"), tag) {
					w.WriteHeader(http.StatusNotModified)
					return
				}
			}
		}
	}
	if held.status != 0 {
		w.WriteHeader(held.status)
	}
	_, _ = w.Write(body)
}

// readBody is a request's body that is kept as it is read.
type readBody struct {
	io.Reader
	io.Closer
}

// heldAnswer keeps a JSON answer until it is whole.
type heldAnswer struct {
	http.ResponseWriter
	status  int
	body    bytes.Buffer
	passing bool // no JSON: written as it comes
}

// Unwrap gives i18n and http.ResponseController the writer beneath.
func (h *heldAnswer) Unwrap() http.ResponseWriter { return h.ResponseWriter }

func (h *heldAnswer) WriteHeader(status int) {
	if h.passing || status < http.StatusOK {
		h.ResponseWriter.WriteHeader(status)
	} else if h.status == 0 {
		h.status = status
	}
}

func (h *heldAnswer) Write(p []byte) (int, error) {
	if h.body.Len() == 0 && !h.holds() {
		h.pass()
	}
	if h.passing {
		return h.ResponseWriter.Write(p)
	}
	return h.body.Write(p)
}

// Flush sends what was written of an answer that comes in pieces, which is no single JSON value.
func (h *heldAnswer) Flush() {
	if h.passing || h.body.Len() == 0 && !h.holds() {
		h.pass()
		_ = http.NewResponseController(h.ResponseWriter).Flush()
	}
}

// holds reports whether the answer is one JSON value, as far as its header says: one that names no type is taken for one.
func (h *heldAnswer) holds() bool {
	kind, _, _ := strings.Cut(h.Header().Get("Content-Type"), ";")
	return kind == "" || kind == "application/json" || strings.HasSuffix(kind, "+json")
}

func (h *heldAnswer) pass() {
	if !h.passing && h.status != 0 {
		h.ResponseWriter.WriteHeader(h.status)
	}
	h.passing = true
}
