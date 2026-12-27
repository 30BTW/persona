package main

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type libraryRoute func(*http.Request) (*http.Response, error)

func (f libraryRoute) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A client constructed with a test server's origin never exercises the
// base assigned by init. Intercept that real configured path in memory.
func TestConfiguredLibraryUsesOneVersionPrefix(t *testing.T) {
	a := newApp()
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Extension: &wire.ExtensionInfo{DataDir: t.TempDir()},
		Secrets:   map[string]string{"access_token": testToken},
	}}
	if _, err := a.init(t.Context(), in, nil); err != nil {
		t.Fatal(err)
	}
	c, _ := a.snapshot()
	calls := 0
	c.http.Transport = libraryRoute(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodGet || r.URL.Scheme != "https" || r.URL.Host != "readwise.io" ||
			r.Header.Get("Authorization") != "Token "+testToken {
			t.Fatal("invalid library read")
		}
		var body string
		switch r.URL.Path {
		case "/api/v2/books/":
			body = `{"count":0,"next":null,"results":[]}`
		case "/api/v2/highlights/":
			if r.URL.Query().Get("book_id") != "9" {
				t.Fatal("missing book")
			}
			body = `{"count":1,"next":null,"results":[{"id":20,"book_id":9,"note":"Question","text":"Answer"}]}`
		default:
			t.Fatalf("incorrect production path %s", r.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}, nil
	})
	if _, err := a.callTool(t.Context(), "readwise_library_books", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	text, err := a.callTool(t.Context(), cardPreviewTool, []byte(`{"book_id":9}`))
	if err != nil || strings.Contains(text, "Answer") || !strings.Contains(text, `"ready":1`) || calls != 2 {
		t.Fatal(text, calls, err)
	}
}
