package main

import (
	"context"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func uiReq(contribution, placement, action string, version int) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: contribution, Placement: placement, Action: action, UIVersion: version, Locale: "en",
	}}
}

// TestUICallbacksBeforeConfigureDoNotPanic ensures every entry point returns a
// safe view/result when initialization never installed the library or store.
func TestUICallbacksBeforeConfigureDoNotPanic(t *testing.T) {
	a := &App{}
	ctx := context.Background()

	if v, err := a.Render(ctx, uiReq(pageShelf, "nav_page", "", 3)); err != nil || v == nil {
		t.Fatalf("Render unconfigured: view=%v err=%v", v, err)
	}
	if v, err := a.PanelRender(ctx, uiReq(panelID, "side_panel", "", 3)); err != nil || v == nil {
		t.Fatalf("PanelRender unconfigured: view=%v err=%v", v, err)
	}
	if v, err := a.Card(ctx, uiReq(cardID, "overview_card", "", 3)); err != nil || v == nil {
		t.Fatalf("Card unconfigured: view=%v err=%v", v, err)
	}
	if res, err := a.Action(ctx, uiReq(pageShelf, "nav_page", "shelf", 3)); err != nil || res == nil || res.View == nil {
		t.Fatalf("Action unconfigured: res=%v err=%v", res, err)
	}
	if res, err := a.PanelAction(ctx, uiReq(panelID, "side_panel", "shelf", 3)); err != nil || res == nil || res.View == nil {
		t.Fatalf("PanelAction unconfigured: res=%v err=%v", res, err)
	}
}

// TestConfigureSnapshotConcurrent exercises re-initialization writes racing
// with request snapshots under the race detector.
func TestConfigureSnapshotConcurrent(t *testing.T) {
	a := &App{}
	start := make(chan struct{})
	var wg sync.WaitGroup

	for w := range 4 {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			<-start
			for i := range 300 {
				a.applyConfig(
					&Library{Dir: "/books"},
					&Store{Path: "/data/progress.json"},
					200+(i%1301),
					8+(i%33),
				)
			}
		}(w)
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for range 300 {
				p := a.in("en")
				_ = p.PageChars
				_ = p.PanelLines
				_ = p.Lib
				_ = p.Store
				_ = p.Panel
			}
		}()
	}
	close(start)
	wg.Wait()
}

func TestResetConfigClearsInstalledState(t *testing.T) {
	a := &App{
		Lib:        &Library{Dir: "/books"},
		Store:      &Store{Path: "/data/progress.json"},
		PageChars:  600,
		PanelLines: 24,
	}
	a.resetConfig()
	if a.Lib != nil || a.Store != nil || a.PageChars != 0 || a.PanelLines != 0 {
		t.Fatalf("reset left state: %+v", a)
	}
	a.applyConfig(&Library{Dir: "/b"}, &Store{Path: "/p"}, 300, 20)
	if a.Lib == nil || a.Store == nil || a.PageChars != 300 || a.PanelLines != 20 {
		t.Fatalf("apply did not install state: %+v", a)
	}
}

// TestPanelRenderSnapshotUnderReinit races panel rendering (empty state, which
// reads the last-read book) with re-initialization and reset. The render must
// only read the locked snapshot, never the shared root App's pointers.
func TestPanelRenderSnapshotUnderReinit(t *testing.T) {
	books := t.TempDir()
	data := t.TempDir()
	lib := &Library{Dir: books}
	store := &Store{Path: filepath.Join(data, "progress.json")}
	a := &App{}
	a.applyConfig(lib, store, 600, 24)

	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for range 200 {
				a.applyConfig(lib, store, 600, 24)
				a.resetConfig()
				a.applyConfig(lib, store, 600, 24)
			}
		}()
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for range 200 {
				v, err := a.PanelRender(context.Background(), uiReq(panelID, "side_panel", "", 3))
				if err != nil || v == nil {
					t.Errorf("PanelRender failed: view=%v err=%v", v, err)
					return
				}
			}
		}()
	}
	close(start)
	wg.Wait()
}
