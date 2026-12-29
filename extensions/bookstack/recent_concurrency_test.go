package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestRecentAndPageViewsConcurrent(t *testing.T) {
	var pages []page
	for i := 1; i <= 60; i++ {
		pages = append(pages, page{
			ID:        int64(i),
			BookID:    7,
			Name:      fmt.Sprintf("Concurrent page %d", i),
			UpdatedAt: fmt.Sprintf("2026-11-%02dT10:00:00Z", 1+i%28),
			Draft:     i%3 == 0,
			Markdown:  fmt.Sprintf("# Page %d\n\nBody line one\nBody line two", i),
		})
	}
	rf := newRecentFixture(t, pages)
	recentApp := rf.app()
	pf := newPageViewFixture(t, pages)
	pageApp := pf.app()

	var wg sync.WaitGroup
	errs := make(chan error, 64)
	report := func(err error) {
		if err != nil {
			errs <- err
		}
	}
	for worker := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			raw := json.RawMessage(fmt.Sprintf(`{"book_id":7,"limit":%d}`, 5+worker%10))
			first := ""
			for i := range 8 {
				text, err := recentApp.callTool(t.Context(), "bookstack_recent", raw)
				if err != nil {
					report(fmt.Errorf("worker %d recent: %w", worker, err))
					return
				}
				if !strings.Contains(text, "BookStack recent pages") || !strings.Contains(text, "scope: book #7") {
					report(fmt.Errorf("worker %d recent output missing header", worker))
					return
				}
				if i == 0 {
					first = text
				} else if text != first {
					report(fmt.Errorf("worker %d recent output changed between calls", worker))
					return
				}
				if st := recentApp.status(); st["state"] != "ok" {
					report(fmt.Errorf("worker %d recent status = %v", worker, st["state"]))
					return
				}
			}
		}(worker)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 20 {
			c := newClient(rf.srv.URL, testTokenID, testTokenSecret)
			c.http = rf.srv.Client()
			recentApp.install(c, nil, newWriteStore(""))
		}
	}()
	for worker := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			filters := []string{"", "published", "draft"}
			r := testUIRequest([]string{"en", "zh-Hans", "ja"}[worker%3], 1+worker%6)
			for i := range 8 {
				filter := filters[(worker+i)%3]
				v, err := pageApp.page(t.Context(), r, pageState{Mode: "pages", BookID: 7, BookName: "Reading", PageFilter: filter})
				if err != nil {
					report(fmt.Errorf("worker %d pages: %w", worker, err))
					return
				}
				if err := wire.CheckView(v); err != nil {
					report(fmt.Errorf("worker %d pages CheckView: %w", worker, err))
					return
				}
				detail, err := pageApp.page(t.Context(), r, pageState{Mode: "detail", BookID: 7, BookName: "Reading", PageID: int64(1 + i), PageFilter: filter, ShowMarkdown: i%2 == 0})
				if err != nil {
					report(fmt.Errorf("worker %d detail: %w", worker, err))
					return
				}
				if err := wire.CheckView(detail); err != nil {
					report(fmt.Errorf("worker %d detail CheckView: %w", worker, err))
					return
				}
				toggled, err := pageApp.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
					Locale: r.Locale, UIVersion: r.UIVersion, Action: "markdown", State: detail.State,
				}})
				if err != nil || toggled.View == nil {
					report(fmt.Errorf("worker %d markdown action: %v", worker, err))
					return
				}
				if err := wire.CheckView(toggled.View); err != nil {
					report(fmt.Errorf("worker %d toggled CheckView: %w", worker, err))
					return
				}
				filtered, err := pageApp.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
					Locale: r.Locale, UIVersion: r.UIVersion, Action: "page-filter", State: v.State,
					Values: map[string]string{"status": []string{"published", "draft"}[i%2]},
				}})
				if err != nil || filtered.View == nil {
					report(fmt.Errorf("worker %d filter action: %v", worker, err))
					return
				}
				if err := wire.CheckView(filtered.View); err != nil {
					report(fmt.Errorf("worker %d filtered CheckView: %w", worker, err))
					return
				}
			}
		}(worker)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
