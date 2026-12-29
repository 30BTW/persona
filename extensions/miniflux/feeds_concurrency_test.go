package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestFeedsToolAndPageConcurrentWithReinit(t *testing.T) {
	f := newFeedTestServer(t)
	f.feeds = []feed{
		syntheticFeed(7, "Reading notes", "Personal", "https://notes.example.com", "https://notes.example.com/rss", 2, 1, 0, false),
		syntheticFeed(8, "Tech news", "Tech", "https://tech.example.com", "https://tech.example.com/rss", 0, 4, 0, false),
	}
	f.unreads = map[string]int{"7": 2, "8": 0}
	f.reads = map[string]int{"7": 1, "8": 4}
	f.entries = []entry{sampleEntry()}
	f.byFeed = map[int64][]entry{7: {sampleEntry()}}

	cfg, _ := json.Marshal(map[string]string{"instance_url": f.srv.URL})
	dir := t.TempDir()
	a := newApp()
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    cfg,
		Secrets:   map[string]string{"api_key": testToken},
		Extension: &wire.ExtensionInfo{ID: "miniflux", DataDir: dir},
	}}
	if _, err := a.init(t.Context(), in, nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	state := ext.EncodeState(pageState{View: "unread", OPML: true, FeedID: 7})
	var wg sync.WaitGroup
	errs := make(chan error, 128)
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			subDir := filepath.Join(dir, fmt.Sprintf("reinit-%d", idx))
			if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
				Config:    cfg,
				Secrets:   map[string]string{"api_key": testToken},
				Extension: &wire.ExtensionInfo{ID: "miniflux", DataDir: subDir},
			}}, nil); err != nil {
				errs <- fmt.Errorf("reinit %d: %w", idx, err)
			}
		}(i)
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if _, err := a.callTool(t.Context(), "miniflux_feeds", json.RawMessage(`{"unread_only":true,"limit":10}`)); err != nil {
				errs <- fmt.Errorf("feeds %d: %w", idx, err)
			}
			if _, err := a.callTool(t.Context(), "miniflux_entries", json.RawMessage(`{"feed_id":7}`)); err != nil {
				errs <- fmt.Errorf("entries %d: %w", idx, err)
			}
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: state}}
			if v, err := a.render(t.Context(), r); err != nil {
				errs <- fmt.Errorf("render %d: %w", idx, err)
			} else if err := wire.CheckView(v); err != nil {
				errs <- fmt.Errorf("render check %d: %w", idx, err)
			}
			r2 := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "opml", State: state}}
			if res, err := a.action(t.Context(), r2); err != nil {
				errs <- fmt.Errorf("action %d: %w", idx, err)
			} else if res.View == nil {
				errs <- fmt.Errorf("action %d returned no view", idx)
			}
			cli, _, _ := a.snapshot()
			if _, err := cli.feeds(t.Context()); err != nil {
				errs <- fmt.Errorf("client feeds %d: %w", idx, err)
			}
			if _, _, err := cli.feedCounters(t.Context()); err != nil {
				errs <- fmt.Errorf("client counters %d: %w", idx, err)
			}
			_ = a.status()
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
