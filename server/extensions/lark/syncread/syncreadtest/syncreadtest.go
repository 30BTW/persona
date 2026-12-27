// Package syncreadtest is a made-up open platform for tests of the Lark reader and of what runs it, with the clock it
// moves. It holds no real account, address or content.
//
//persona:layer testkit
package syncreadtest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Now is the fake clock's start.
var Now = time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)

// Clock is the syncer's clock: it moves only when a test, the fake sleeper or the fake platform moves it.
type Clock struct {
	mu sync.Mutex
	t  time.Time
}

// Now is the clock's time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// Advance moves it.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// NewClock starts at Now.
func NewClock() *Clock { return &Clock{t: Now} }

// Open is the open platform: one handler per path, set by the test. A path without one fails the test. GET / and
// any request with User-Agent persona-ports are a local node's port probe (node/ports.go): 404, not counted.
type Open struct {
	t   *testing.T
	URL string
	clk *Clock

	mu       sync.Mutex
	step     time.Duration // the clock moves by it on every call (the budget tests)
	handlers map[string]http.HandlerFunc
	calls    []string
	auths    []string
}

func NewOpen(t *testing.T, clk *Clock) *Open {
	t.Helper()
	f := &Open{t: t, clk: clk, handlers: map[string]http.HandlerFunc{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.Header.Get("User-Agent") == "persona-ports" {
			http.NotFound(w, r)
			return
		}
		f.mu.Lock()
		custom := f.handlers[r.URL.Path] != nil
		defaultContact := !custom && strings.HasPrefix(r.URL.Path, "/open-apis/contact/v3/users/")
		defaultMembers := !custom && strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/chats/") && strings.HasSuffix(r.URL.Path, "/members")
		// Document and minutes search answer nothing unless a test sets them, and are not counted then: most tests
		// are about other readers.
		if !custom && (r.URL.Path == DocSearchPath || r.URL.Path == MinuteSearchPath) {
			f.mu.Unlock()
			WriteData(w, map[string]any{"res_units": []any{}, "items": []any{}})
			return
		}
		if defaultContact || defaultMembers {
			f.calls = append(f.calls, r.Method+" "+r.URL.Path)
			f.auths = append(f.auths, r.Header.Get("Authorization"))
		}
		f.mu.Unlock()
		if name, ok := strings.CutPrefix(r.URL.Path, "/open-apis/contact/v3/users/"); ok && !custom {
			// Senders' names (run.senderName): every user is "Name <open id>" unless a test answers otherwise.
			WriteData(w, map[string]any{"user": map[string]any{"name": "Name " + name}})
			return
		}
		if defaultMembers {
			WriteData(w, map[string]any{"items": []any{}})
			return
		}
		f.mu.Lock()
		h := f.handlers[r.URL.Path]
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		step := f.step
		f.mu.Unlock()
		if step > 0 {
			clk.Advance(step)
		}
		if h == nil {
			t.Errorf("unexpected call %s %s", r.Method, r.URL.String())
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	f.URL = srv.URL
	return f
}

func (f *Open) Handle(path string, h http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers[path] = h
}

// Handler is what path has now.
func (f *Open) Handler(path string) http.HandlerFunc {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.handlers[path]
}

// SetStep moves the clock by d on every call from now on.
func (f *Open) SetStep(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.step = d
}

// Data answers path with the envelope {code: 0, data}.
func (f *Open) Data(path string, data any) {
	f.Handle(path, func(w http.ResponseWriter, _ *http.Request) { WriteData(w, data) })
}

func (f *Open) Count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasSuffix(c, " "+path) {
			n++
		}
	}
	return n
}

func (f *Open) AuthHeaders() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.auths...)
}

func WriteData(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "success", "data": data})
}

func WriteCode(w http.ResponseWriter, status, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "msg": msg})
}

// The search paths the fake answers with nothing by default.
const (
	DocSearchPath    = "/open-apis/search/v2/doc_wiki/search"
	MinuteSearchPath = "/open-apis/minutes/v1/minutes/search"
)

// EmptyDocs answers the documents tier's listings with nothing (drive and wiki).
func EmptyDocs(f *Open) {
	f.Data("/open-apis/drive/v1/files", map[string]any{"files": []any{}})
	f.Data("/open-apis/wiki/v2/spaces", map[string]any{"items": []any{}})
}

// DocxDoc answers a docx document of one paragraph.
func DocxDoc(f *Open, tok string, rev int, text string) {
	f.Data("/open-apis/docx/v1/documents/"+tok, map[string]any{"document": map[string]any{"revision_id": rev, "title": "T " + tok}})
	f.Data("/open-apis/docx/v1/documents/"+tok+"/blocks", map[string]any{"items": []any{
		map[string]any{"block_id": tok, "block_type": 1, "children": []string{"x"}},
		map[string]any{"block_id": "x", "parent_id": tok, "block_type": 2, "text": map[string]any{"elements": []any{map[string]any{"text_run": map[string]any{"content": text}}}}},
	}})
}

// MsgTime is a message create_time (ms) for t.
func MsgTime(t time.Time) string { return strconv.FormatInt(t.UnixMilli(), 10) }

// Secs is a time in seconds, as most answers give it.
func Secs(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }

// Set moves the clock to t.
func (c *Clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}
