package main

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func testInit(booksDir, dataDir, config string) *ext.Init {
	return &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    json.RawMessage(config),
		Extension: &wire.ExtensionInfo{DataDir: dataDir},
	}}
}

// TestProgramInitConcurrentWithUI drives the real program Init closure (valid
// re-initialization and a failing one that resets state) concurrently with every
// UI entry point. The configuration lock must keep snapshots race-free and the
// reset path must never leave a nil-pointer panic for a concurrent render.
func TestProgramInitConcurrentWithUI(t *testing.T) {
	books := t.TempDir()
	data := t.TempDir()
	app := &App{}
	prog := program(app)
	ctx := context.Background()
	validConfigs := []string{
		`{"books_dir":` + strconvQuote(books) + `,"page_chars":300}`,
		`{"books_dir":` + strconvQuote(books) + `,"page_chars":600}`,
		`{"books_dir":` + strconvQuote(books) + `,"page_chars":1200}`,
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := range 150 {
				if i%3 == 0 {
					// A failing config decodes to an error and resets state.
					_, _ = prog.Init(ctx, testInit(books, data, `{not valid json`), nil)
					continue
				}
				if _, err := prog.Init(ctx, testInit(books, data, validConfigs[i%len(validConfigs)]), nil); err != nil {
					t.Errorf("valid Init failed: %v", err)
					return
				}
			}
		}()
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for range 150 {
				if v, err := app.PanelRender(ctx, uiReq(panelID, "side_panel", "", 3)); err != nil || v == nil {
					t.Errorf("PanelRender: %v %v", v, err)
					return
				}
				if v, err := app.Render(ctx, uiReq(pageShelf, "nav_page", "", 3)); err != nil || v == nil {
					t.Errorf("Render: %v %v", v, err)
					return
				}
				if v, err := app.Card(ctx, uiReq(cardID, "overview_card", "", 3)); err != nil || v == nil {
					t.Errorf("Card: %v %v", v, err)
					return
				}
				if res, err := app.Action(ctx, uiReq(pageShelf, "nav_page", "shelf", 3)); err != nil || res == nil || res.View == nil {
					t.Errorf("Action: %v %v", res, err)
					return
				}
			}
		}()
	}
	close(start)
	wg.Wait()
}
