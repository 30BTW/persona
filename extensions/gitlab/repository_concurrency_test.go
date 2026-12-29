package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Concurrent repository reads, re-initialization and status reads share one app without data races or network use.
func TestConcurrentRepositoryCallsAndReinitUnderRace(t *testing.T) {
	dir := t.TempDir()
	a := newApp()
	old := newClient("https://gitlab.com/api/v4", testToken)
	old.http.Transport = roundTrip(func(r *http.Request) *http.Response {
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.EscapedPath(), "/merge_requests/"):
			_, _ = w.WriteString(`{"iid": 7, "title": "Fix", "state": "opened", "sha": "0123456789abcdef0123456789abcdef01234567"}`)
		case strings.Contains(r.URL.EscapedPath(), "/issues/"):
			_, _ = w.WriteString(`{"iid": 3, "title": "It breaks", "state": "opened"}`)
		default:
			_, _ = w.WriteString(`{"id": 17, "path_with_namespace": "group/app"}`)
		}
		return w.Result()
	})
	a.mu.Lock()
	a.client = old
	a.mu.Unlock()

	cfg := json.RawMessage(`{"instance_url":"http://127.0.0.1:8080"}`)
	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		for range 10 {
			_, _ = a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
				Config:    cfg,
				Secrets:   map[string]string{"access_token": testToken},
				Extension: &wire.ExtensionInfo{DataDir: dir},
			}}, nil)
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 20 {
			url := "https://gitlab.com/group/app"
			if i%2 == 0 {
				url = "https://gitlab.com/Group/Sub/App.git"
			}
			_, _ = propertyRepoParse(t, &propertyGitLab{a: a}, url)
		}
	}()
	go func() {
		defer wg.Done()
		for range 20 {
			_, _ = propertyRepoCheck(t, &propertyGitLab{a: a}, "https://gitlab.com/group/app")
			_, _ = propertyRepoDescribe(t, &propertyGitLab{a: a}, "https://gitlab.com/group/app/-/issues/3")
			_, _ = propertyRepoPRStatus(t, &propertyGitLab{a: a}, "https://gitlab.com/group/app/-/merge_requests/7")
		}
	}()
	go func() {
		defer wg.Done()
		for range 20 {
			_ = a.status()
		}
	}()
	wg.Wait()
}
