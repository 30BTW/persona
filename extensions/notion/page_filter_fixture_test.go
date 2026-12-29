package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func uiRequest(locale string, version int) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
}

func withAction(r *ext.UIRequest, action string, st pageState) *ext.UIRequest {
	r.State = ext.EncodeState(st)
	r.Action = action
	return r
}

func findComponent(v *wire.View, match func(wire.Component) bool) *wire.Component {
	if v == nil {
		return nil
	}
	for i := range v.Sections {
		for j := range v.Sections[i].Items {
			if match(v.Sections[i].Items[j]) {
				return &v.Sections[i].Items[j]
			}
		}
	}
	return nil
}

func rowKeys(section wire.Section) []string {
	var keys []string
	for _, item := range section.Items {
		if item.Type == wire.ComponentRow {
			keys = append(keys, item.Key)
		}
	}
	return keys
}

func decodeActionState(t *testing.T, v *wire.View) pageState {
	t.Helper()
	st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: v.State}})
	if err != nil {
		t.Fatalf("decode view state %q: %v", v.State, err)
	}
	return st
}

func viewComponentCount(v *wire.View) int {
	n := 0
	for _, s := range v.Sections {
		n += len(s.Items)
	}
	return n
}

func richBlockOf(text string) richBlock {
	return richBlock{RichText: []richText{{PlainText: text}}}
}

func textBlock(id, kind, text string) block {
	b := block{ID: id, Type: kind}
	switch kind {
	case "paragraph":
		b.Paragraph = richBlockOf(text)
	case "heading_1":
		b.Heading1 = richBlockOf(text)
	case "heading_2":
		b.Heading2 = richBlockOf(text)
	case "heading_3":
		b.Heading3 = richBlockOf(text)
	case "bulleted_list_item":
		b.Bulleted = richBlockOf(text)
	case "numbered_list_item":
		b.Numbered = richBlockOf(text)
	case "quote":
		b.Quote = richBlockOf(text)
	case "callout":
		b.Callout = richBlockOf(text)
	case "toggle":
		b.Toggle = richBlockOf(text)
	case "code":
		b.Code = richBlockOf(text)
	case "to_do":
		b.Todo = todoBlock{RichText: []richText{{PlainText: text}}}
	}
	return b
}

type listFake struct {
	srv         *httptest.Server
	mu          sync.Mutex
	pages       map[string]notionList[notionPage]
	pageDetails map[string]notionPage
	blocks      map[string]notionList[block]
	bodies      []map[string]any
	paths       []string
	methods     []string
}

func newListFake(t *testing.T, pages map[string]notionList[notionPage]) *listFake {
	t.Helper()
	f := &listFake{
		pages:       pages,
		pageDetails: map[string]notionPage{},
		blocks:      map[string]notionList[block]{},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testSecret || r.Header.Get("Notion-Version") != notionVersion {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.methods = append(f.methods, r.Method)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/search" && r.Method == http.MethodPost:
			data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var body map[string]any
			if err := json.Unmarshal(data, &body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if !validNotionSearchBody(body) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			cursor, _ := body["start_cursor"].(string)
			f.mu.Lock()
			f.bodies = append(f.bodies, body)
			resp, ok := f.pages[cursor]
			f.mu.Unlock()
			if !ok {
				resp = notionList[notionPage]{}
			}
			_ = json.NewEncoder(w).Encode(resp)
		case strings.HasPrefix(r.URL.Path, "/pages/") && r.Method == http.MethodGet:
			id := strings.TrimPrefix(r.URL.Path, "/pages/")
			f.mu.Lock()
			page, ok := f.pageDetails[id]
			f.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(page)
		case strings.HasPrefix(r.URL.Path, "/blocks/") && strings.HasSuffix(r.URL.Path, "/children") && r.Method == http.MethodGet:
			if r.URL.Query().Get("page_size") != "100" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/blocks/"), "/children")
			if validNotionID(id) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			key := id
			if cursor := r.URL.Query().Get("start_cursor"); cursor != "" {
				if validCursor(cursor) != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				key = id + "|" + cursor
			}
			f.mu.Lock()
			resp, ok := f.blocks[key]
			f.mu.Unlock()
			if !ok {
				resp = notionList[block]{}
			}
			_ = json.NewEncoder(w).Encode(resp)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func validNotionSearchBody(body map[string]any) bool {
	allowed := map[string]bool{"filter": true, "page_size": true, "sort": true, "query": true, "start_cursor": true}
	for key := range body {
		if !allowed[key] {
			return false
		}
	}
	filter, ok := body["filter"].(map[string]any)
	if !ok || filter["property"] != "object" || filter["value"] != "page" || len(filter) != 2 {
		return false
	}
	if body["page_size"] != float64(50) {
		return false
	}
	sortBody, ok := body["sort"].(map[string]any)
	if !ok || sortBody["direction"] != "descending" || sortBody["timestamp"] != "last_edited_time" || len(sortBody) != 2 {
		return false
	}
	if rawQuery, present := body["query"]; present {
		query, ok := rawQuery.(string)
		if !ok || validQuery(query) != nil {
			return false
		}
	}
	if rawCursor, present := body["start_cursor"]; present {
		cursor, ok := rawCursor.(string)
		if !ok || validCursor(cursor) != nil {
			return false
		}
	}
	return true
}

func (f *listFake) app() *app {
	return &app{client: newClient(f.srv.URL, testSecret), receipts: newWriteStore("")}
}

func (f *listFake) setPage(id string, page notionPage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pageDetails[id] = page
}

func (f *listFake) setBlocks(id string, list notionList[block]) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blocks[id] = list
}

func (f *listFake) setBlocksCursor(id, cursor string, list notionList[block]) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blocks[id+"|"+cursor] = list
}

func (f *listFake) searchCalls() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]map[string]any, len(f.bodies))
	copy(out, f.bodies)
	return out
}

func (f *listFake) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bodies, f.paths, f.methods = nil, nil, nil
}

func sampleTimedPages() []notionPage {
	return []notionPage{
		testPage("page-recent", "Recent note", "2026-12-28T00:00:00Z", "https://www.notion.so/recent"),
		testPage("page-week", "Week note", "2026-12-23T00:00:00Z", "https://www.notion.so/week"),
		testPage("page-month", "Month note", "2026-12-01T00:00:00Z", "https://www.notion.so/month"),
		testPage("page-old", "Old note", "2026-10-01T00:00:00Z", "https://www.notion.so/old"),
		testPage("page-bad", "Undated note", "not-a-time", "https://www.notion.so/bad"),
	}
}

func fixedTestNow() func() time.Time {
	return func() time.Time { return time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC) }
}
