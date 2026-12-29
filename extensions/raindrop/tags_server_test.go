package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const tagTestToken = "rd_tags_test_token"

// tagFakeServer is a synthetic Raindrop API used by the tag, page and
// Markdown export tests. It serves the documented collections, list and
// single-bookmark endpoints without any real account.
type tagFakeServer struct {
	srv *httptest.Server
	mu  sync.Mutex

	paths       []string
	collections []collection
	children    []collection
	pages       map[string][]raindrop
	counts      map[string]int
	items       map[int64]raindrop
	failStatus  int
	block       chan struct{}
	entered     chan struct{}
}

func newTagFakeServer(t *testing.T) *tagFakeServer {
	t.Helper()
	f := &tagFakeServer{
		pages:  map[string][]raindrop{},
		counts: map[string]int{},
		items:  map[int64]raindrop{},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		// Record only Raindrop API paths so unrelated localhost probes cannot
		// look like extension requests.
		if strings.HasPrefix(r.URL.Path, "/rest/") {
			f.paths = append(f.paths, r.URL.RequestURI())
		}
		fail := f.failStatus
		block := f.block
		entered := f.entered
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if fail != 0 {
			w.WriteHeader(fail)
			_ = json.NewEncoder(w).Encode(map[string]any{"result": false, "errorMessage": "synthetic failure"})
			return
		}
		switch {
		case r.URL.Path == "/rest/v1/collections" || r.URL.Path == "/rest/v1/collections/childrens":
			f.mu.Lock()
			items := f.collections
			if r.URL.Path == "/rest/v1/collections/childrens" {
				items = f.children
			}
			f.mu.Unlock()
			if items == nil {
				items = []collection{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": true, "items": items})
		case strings.HasPrefix(r.URL.Path, "/rest/v1/raindrops/"):
			if entered != nil {
				select {
				case entered <- struct{}{}:
				default:
				}
			}
			if block != nil {
				<-block
			}
			id := strings.TrimPrefix(r.URL.Path, "/rest/v1/raindrops/")
			pageStr := r.URL.Query().Get("page")
			if pageStr == "" {
				pageStr = "0"
			}
			f.mu.Lock()
			items := append([]raindrop(nil), f.pages[id+":"+pageStr]...)
			count := f.counts[id]
			f.mu.Unlock()
			if items == nil {
				items = []raindrop{}
			}
			pageNum, _ := strconv.Atoi(pageStr)
			_ = json.NewEncoder(w).Encode(map[string]any{"result": true, "items": items, "count": count, "page": pageNum})
		case strings.HasPrefix(r.URL.Path, "/rest/v1/raindrop/"):
			idStr := strings.TrimPrefix(r.URL.Path, "/rest/v1/raindrop/")
			id, _ := strconv.ParseInt(idStr, 10, 64)
			f.mu.Lock()
			item, ok := f.items[id]
			f.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"result": false, "errorMessage": "not found"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": true, "item": item})
		case r.URL.Path == "/rest/v1/raindrop" && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(map[string]any{"result": true, "item": raindrop{ID: 900, Title: "Saved", Link: "https://example.com/saved"}})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"result": false, "errorMessage": "not found"})
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *tagFakeServer) app(token string) *app {
	return &app{api: newAPIClient(f.srv.URL, token), receipts: newSaveStore("")}
}

func (f *tagFakeServer) setCollections(cols, children []collection) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.collections, f.children = cols, children
}

func (f *tagFakeServer) setPages(collectionID int64, pages ...[]raindrop) {
	f.mu.Lock()
	defer f.mu.Unlock()
	total := 0
	for i, items := range pages {
		f.pages[fmt.Sprintf("%d:%d", collectionID, i)] = append([]raindrop(nil), items...)
		total += len(items)
	}
	f.counts[strconv.FormatInt(collectionID, 10)] = total
}

func (f *tagFakeServer) setCount(collectionID, count int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counts[strconv.FormatInt(collectionID, 10)] = int(count)
}

func (f *tagFakeServer) setDetail(item raindrop) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.items[item.ID] = item
}

func (f *tagFakeServer) setFailure(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failStatus = status
}

func (f *tagFakeServer) setBlock(block, entered chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.block, f.entered = block, entered
}

func (f *tagFakeServer) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(key, "")
	}
}

func makeTagRaindrop(id int64, title string, tags []string, important bool, link string) raindrop {
	return raindrop{ID: id, Title: title, Tags: tags, Important: important, Link: link, Domain: "example.com", Excerpt: "excerpt", Note: "note"}
}

func pageOf50(startID int64, tags []string) []raindrop {
	items := make([]raindrop, 50)
	for i := range items {
		items[i] = raindrop{
			ID: startID + int64(i), Title: fmt.Sprintf("Article %d", startID+int64(i)),
			Link: "https://example.com/article", Domain: "example.com",
			Tags: tags, Excerpt: "Synthetic excerpt",
		}
	}
	return items
}
