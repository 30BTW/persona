package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func strictBlockServer(t *testing.T, respond func(id, cursor string) (notionList[block], bool)) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testSecret || r.Header.Get("Notion-Version") != notionVersion {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/blocks/") || !strings.HasSuffix(r.URL.Path, "/children") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/blocks/"), "/children")
		if validNotionID(id) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("page_size") != "100" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		cursor := r.URL.Query().Get("start_cursor")
		if cursor != "" && validCursor(cursor) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		calls.Add(1)
		resp, ok := respond(id, cursor)
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestBlockNodesMatchFlatLinesAndPreserveStructure(t *testing.T) {
	toggle := textBlock("t1", "toggle", "Toggle parent")
	toggle.HasChildren = true
	bullet := textBlock("bl1", "bulleted_list_item", "Bullet parent")
	bullet.HasChildren = true
	childBullet := textBlock("bl2", "bulleted_list_item", "Bullet child")
	childBullet.HasChildren = true
	code := textBlock("code1", "code", "line one\nline two")
	code.Code.Language = "go"
	responses := map[string]notionList[block]{
		"root": {Results: []block{
			textBlock("h1", "heading_1", "Heading"),
			textBlock("p1", "paragraph", "Para one\nPara two"),
			toggle,
			bullet,
			code,
			{ID: "sp1", Type: "child_page", HasChildren: true, ChildPage: childBlock{Title: "Subpage"}},
			{ID: "db1", Type: "child_database", ChildDB: childBlock{Title: "Tasks"}},
			{ID: "d1", Type: "divider"},
			{ID: "u1", Type: "widget"},
		}},
		"t1":  {Results: []block{textBlock("t1c", "paragraph", "Toggle child")}},
		"bl1": {Results: []block{childBullet}},
		"bl2": {Results: []block{textBlock("bl3", "paragraph", "Bullet grandchild")}},
	}
	srv, _ := strictBlockServer(t, func(id, cursor string) (notionList[block], bool) {
		if cursor != "" {
			return notionList[block]{}, false
		}
		resp, ok := responses[id]
		return resp, ok
	})
	a := &app{client: newClient(srv.URL, testSecret), receipts: newWriteStore("")}

	nodes, err := readBlockNodes(t.Context(), a.client, "root", 0)
	if err != nil {
		t.Fatal(err)
	}
	lines := linesFromNodes(nodes)
	flat, err := a.readBlocks(t.Context(), "root", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(lines, flat) {
		t.Fatalf("node lines differ from flat lines:\nnodes=%q\nflat =%q", lines, flat)
	}
	wantLines := []string{
		"# Heading",
		"Para one\nPara two",
		"Toggle parent",
		"  Toggle child",
		"- Bullet parent",
		"  - Bullet child",
		"    Bullet grandchild",
		"line one\nline two",
		"[Subpage: Subpage] ID: sp1",
		"[Database: Tasks]",
		"---",
		"[Notion widget block]",
	}
	if !reflect.DeepEqual(lines, wantLines) {
		t.Fatalf("lines = %q, want %q", lines, wantLines)
	}

	page := testPage("root", "Root", "2026-12-28T00:00:00Z", "https://www.notion.so/root")
	md := buildMarkdownExportWithToken(page, lines, nodes, textsFor("en"), "")
	for _, want := range []string{
		"- Bullet parent\n  - Bullet child\n    Bullet grandchild",
		"  Toggle child",
		"```go\nline one\nline two\n```",
	} {
		if !strings.Contains(md.Text, want) {
			t.Fatalf("markdown missing %q:\n%s", want, md.Text)
		}
	}
}

func TestBlockNodesPaginationAndGuardsMatchFlatReader(t *testing.T) {
	t.Run("paginated pages", func(t *testing.T) {
		srv, _ := strictBlockServer(t, func(id, cursor string) (notionList[block], bool) {
			if id != "root" {
				return notionList[block]{}, false
			}
			switch cursor {
			case "":
				return notionList[block]{Results: []block{textBlock("b1", "paragraph", "first")}, HasMore: true, NextCursor: ptrString("c1")}, true
			case "c1":
				return notionList[block]{Results: []block{textBlock("b2", "paragraph", "second")}}, true
			}
			return notionList[block]{}, false
		})
		a := &app{client: newClient(srv.URL, testSecret), receipts: newWriteStore("")}
		nodes, err := readBlockNodes(t.Context(), a.client, "root", 0)
		if err != nil {
			t.Fatal(err)
		}
		lines := linesFromNodes(nodes)
		flat, err := a.readBlocks(t.Context(), "root", 0)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(lines, flat) || !reflect.DeepEqual(lines, []string{"first", "second"}) {
			t.Fatalf("paginated lines = %q, flat = %q", lines, flat)
		}
	})

	t.Run("block pages cap marks the level", func(t *testing.T) {
		srv, calls := strictBlockServer(t, func(id, cursor string) (notionList[block], bool) {
			if id != "long" {
				return notionList[block]{}, false
			}
			idx := 0
			if cursor != "" {
				if _, err := fmt.Sscanf(cursor, "c%d", &idx); err != nil {
					return notionList[block]{}, false
				}
			}
			return notionList[block]{
				Results:    []block{textBlock(fmt.Sprintf("b%d", idx), "paragraph", fmt.Sprintf("line-%d", idx))},
				HasMore:    true,
				NextCursor: ptrString(fmt.Sprintf("c%d", idx+1)),
			}, true
		})
		a := &app{client: newClient(srv.URL, testSecret), receipts: newWriteStore("")}
		nodes, err := readBlockNodes(t.Context(), a.client, "long", 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := calls.Load(); got != blockPages {
			t.Fatalf("readBlockNodes made %d calls, want %d", got, blockPages)
		}
		lines := linesFromNodes(nodes)
		if len(lines) != blockPages+1 || lines[len(lines)-1] != moreBlocks {
			t.Fatalf("lines = %q, want %d blocks and marker", lines, blockPages)
		}
		flat, err := a.readBlocks(t.Context(), "long", 0)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(lines, flat) {
			t.Fatalf("capped lines differ: nodes=%q flat=%q", lines, flat)
		}
	})

	t.Run("repeated cursor fails closed", func(t *testing.T) {
		srv, _ := strictBlockServer(t, func(id, cursor string) (notionList[block], bool) {
			if id != "root" {
				return notionList[block]{}, false
			}
			switch cursor {
			case "":
				return notionList[block]{Results: []block{textBlock("b1", "paragraph", "one")}, HasMore: true, NextCursor: ptrString("c1")}, true
			case "c1":
				return notionList[block]{Results: []block{textBlock("b2", "paragraph", "two")}, HasMore: true, NextCursor: ptrString("c1")}, true
			}
			return notionList[block]{}, false
		})
		a := &app{client: newClient(srv.URL, testSecret), receipts: newWriteStore("")}
		if _, err := readBlockNodes(t.Context(), a.client, "root", 0); err == nil || !strings.Contains(err.Error(), "repeated") {
			t.Fatalf("readBlockNodes repeated cursor err = %v", err)
		}
		if _, err := a.readBlocks(t.Context(), "root", 0); err == nil || !strings.Contains(err.Error(), "repeated") {
			t.Fatalf("readBlocks repeated cursor err = %v", err)
		}
	})

	t.Run("invalid cursor fails closed", func(t *testing.T) {
		srv, _ := strictBlockServer(t, func(id, cursor string) (notionList[block], bool) {
			if id != "root" || cursor != "" {
				return notionList[block]{}, false
			}
			return notionList[block]{Results: []block{textBlock("b1", "paragraph", "one")}, HasMore: true, NextCursor: ptrString("bad\u202ecursor")}, true
		})
		a := &app{client: newClient(srv.URL, testSecret), receipts: newWriteStore("")}
		if _, err := readBlockNodes(t.Context(), a.client, "root", 0); err == nil || !strings.Contains(err.Error(), "invalid pagination cursor") {
			t.Fatalf("readBlockNodes invalid cursor err = %v", err)
		}
	})

	t.Run("depth stops at maxBlockDepth", func(t *testing.T) {
		srv, calls := strictBlockServer(t, func(id, cursor string) (notionList[block], bool) {
			if cursor != "" {
				return notionList[block]{}, false
			}
			switch id {
			case "root":
				b := textBlock("d1", "toggle", "t0")
				b.HasChildren = true
				return notionList[block]{Results: []block{b}}, true
			case "d1":
				b := textBlock("d2", "toggle", "t1")
				b.HasChildren = true
				return notionList[block]{Results: []block{b}}, true
			case "d2":
				b := textBlock("d3", "toggle", "t2")
				b.HasChildren = true
				return notionList[block]{Results: []block{b}}, true
			case "d3":
				b := textBlock("d4", "toggle", "t3")
				b.HasChildren = true
				return notionList[block]{Results: []block{b}}, true
			case "d4":
				return notionList[block]{Results: []block{textBlock("d5", "paragraph", "too deep")}}, true
			}
			return notionList[block]{}, false
		})
		a := &app{client: newClient(srv.URL, testSecret), receipts: newWriteStore("")}
		nodes, err := readBlockNodes(t.Context(), a.client, "root", 0)
		if err != nil {
			t.Fatal(err)
		}
		lines := linesFromNodes(nodes)
		if got := calls.Load(); got != 4 {
			t.Fatalf("depth-limited calls = %d, want 4", got)
		}
		if !reflect.DeepEqual(lines, []string{"t0", "  t1", "    t2", "      t3"}) {
			t.Fatalf("depth-limited lines = %q", lines)
		}
		flat, err := a.readBlocks(t.Context(), "root", 0)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(lines, flat) {
			t.Fatalf("depth lines differ: nodes=%q flat=%q", lines, flat)
		}
	})

	t.Run("line budget caps and marks", func(t *testing.T) {
		var many []block
		for i := 0; i < maxBlockLines+500; i++ {
			many = append(many, textBlock(fmt.Sprintf("b-%d", i), "paragraph", fmt.Sprintf("line %d", i)))
		}
		srv, _ := strictBlockServer(t, func(id, cursor string) (notionList[block], bool) {
			if id != "many" || cursor != "" {
				return notionList[block]{}, false
			}
			return notionList[block]{Results: many}, true
		})
		a := &app{client: newClient(srv.URL, testSecret), receipts: newWriteStore("")}
		nodes, err := readBlockNodes(t.Context(), a.client, "many", 0)
		if err != nil {
			t.Fatal(err)
		}
		lines := linesFromNodes(nodes)
		if len(lines) != maxBlockLines+1 || lines[len(lines)-1] != moreBlocks {
			t.Fatalf("line-capped lines = %d, last=%q", len(lines), lines[len(lines)-1])
		}
		flat, err := a.readBlocks(t.Context(), "many", 0)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(lines, flat) {
			t.Fatalf("line-capped lines differ from flat reader")
		}
	})
}

func TestBlockNodesGuardsMatchFlatReader(t *testing.T) {
	// Ancestor cycle.
	cycleSrv, _ := strictBlockServer(t, func(id, cursor string) (notionList[block], bool) {
		if cursor != "" {
			return notionList[block]{}, false
		}
		switch id {
		case "root-1":
			b := textBlock("child-1", "toggle", "c1")
			b.HasChildren = true
			return notionList[block]{Results: []block{b}}, true
		case "child-1":
			b := textBlock("root-1", "toggle", "back")
			b.HasChildren = true
			return notionList[block]{Results: []block{b}}, true
		}
		return notionList[block]{}, false
	})
	aCycle := &app{client: newClient(cycleSrv.URL, testSecret), receipts: newWriteStore("")}
	if _, err := readBlockNodes(t.Context(), aCycle.client, "root-1", 0); err == nil {
		t.Fatal("readBlockNodes allowed ancestor cycle")
	}

	// Invalid child block ID.
	badSrv, calls := strictBlockServer(t, func(id, cursor string) (notionList[block], bool) {
		if id == "root-1" && cursor == "" {
			b := textBlock("..", "toggle", "x")
			b.HasChildren = true
			return notionList[block]{Results: []block{b}}, true
		}
		return notionList[block]{Results: []block{textBlock("x", "paragraph", "should not be read")}}, true
	})
	aBad := &app{client: newClient(badSrv.URL, testSecret), receipts: newWriteStore("")}
	if _, err := readBlockNodes(t.Context(), aBad.client, "root-1", 0); err == nil {
		t.Fatal("readBlockNodes accepted invalid child ID")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("invalid child ID made %d calls, want 1", got)
	}

	// Fan-out stays bounded by the shared request budget and marks the cut.
	fanSrv, fanCalls := strictBlockServer(t, func(id, cursor string) (notionList[block], bool) {
		if cursor != "" {
			return notionList[block]{}, false
		}
		var items []block
		for i := 0; i < 30; i++ {
			b := textBlock(fmt.Sprintf("%s-%d", id, i), "toggle", "item")
			b.HasChildren = true
			items = append(items, b)
		}
		return notionList[block]{Results: items}, true
	})
	aFan := &app{client: newClient(fanSrv.URL, testSecret), receipts: newWriteStore("")}
	nodes, err := readBlockNodes(t.Context(), aFan.client, "fan-root", 0)
	if err != nil {
		t.Fatalf("bounded fan-out failed: %v", err)
	}
	if got := fanCalls.Load(); got != maxBlockRequests {
		t.Fatalf("readBlockNodes made %d calls, want exactly the shared request budget %d", got, maxBlockRequests)
	}
	lines := linesFromNodes(nodes)
	if len(lines) == 0 || lines[len(lines)-1] != moreBlocks {
		t.Fatalf("truncated node tree missing marker; lines=%d", len(lines))
	}
}

func TestDetailViewReadsPaginatedBlocks(t *testing.T) {
	page := testPage("page-pag", "Paged note", "2026-12-28T00:00:00Z", "https://www.notion.so/paged")
	f := newListFake(t, map[string]notionList[notionPage]{"": {Results: []notionPage{page}}})
	f.setPage("page-pag", page)
	f.setBlocks("page-pag", notionList[block]{
		Results:    []block{textBlock("b1", "paragraph", "First page block")},
		HasMore:    true,
		NextCursor: ptrString("c1"),
	})
	f.setBlocksCursor("page-pag", "c1", notionList[block]{Results: []block{textBlock("b2", "paragraph", "Second page block")}})
	a := f.app()
	v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6,
		State: ext.EncodeState(pageState{Mode: "detail", PageID: "page-pag"}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	body := ""
	for _, item := range v.Sections[0].Items {
		body += item.Text + "\n"
	}
	if !strings.Contains(body, "First page block") || !strings.Contains(body, "Second page block") {
		t.Fatalf("detail view missing paginated blocks: %q", body)
	}
}
