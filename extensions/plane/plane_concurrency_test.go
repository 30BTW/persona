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

func TestPlaneDueFocusMarkdownConcurrentReadOnlyAccess(t *testing.T) {
	planeClearProxyEnv(t)
	item := planeMDFixtureItem()
	items := []workItem{item}
	for i := 2; i <= 12; i++ {
		entry := planeDueTestItem(fmt.Sprintf("item-%d", i), fmt.Sprintf("Item %d", i), int64(i), []string{"urgent", "high", "medium", "low", "none"}[i%5], fmt.Sprintf("2026-12-%02d", 20+i))
		if i%4 == 0 {
			entry.State.Group = "completed"
		}
		items = append(items, entry)
	}
	f := newPlaneDueTestServer(t, map[int][]workItem{1: items}, 1)
	a := f.app(planeFocusNow())
	baseList, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ"})
	if err != nil {
		t.Fatal(err)
	}
	baseDetail, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", ProjectID: "project-1", WorkItemID: item.ID})
	if err != nil {
		t.Fatal(err)
	}

	const workers = 12
	const iterations = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers*iterations*5)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			locale := []string{"en", "zh-Hans", "ja"}[w%3]
			for i := 0; i < iterations; i++ {
				args := []string{
					`{"project_id":"project-1"}`,
					`{"project_id":"project-1","priority":"high","bucket":"all"}`,
					`{"project_id":"project-1","bucket":"overdue","pages":1,"limit":5}`,
					`{"project_id":"project-1","priority":"urgent","bucket":"upcoming","days":3}`,
				}[i%4]
				if out, err := a.callTool(t.Context(), "plane_due", json.RawMessage(args)); err != nil {
					errs <- fmt.Errorf("worker %d due: %w", w, err)
				} else if !strings.HasPrefix(out, "Plane due |") {
					errs <- fmt.Errorf("worker %d due output: %q", w, out)
				}
				v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 1 + i%6}}, pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ", FocusFilter: []string{"", "high", "overdue"}[i%3]})
				if err != nil {
					errs <- fmt.Errorf("worker %d page: %w", w, err)
				} else if err := wire.CheckView(v); err != nil {
					errs <- fmt.Errorf("worker %d CheckView: %w", w, err)
				}
				result, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6, Action: "focus-filter", State: baseList.State, Values: map[string]string{"focus": []string{"all", "high", "overdue"}[i%3]}}})
				if err != nil || result.View == nil {
					errs <- fmt.Errorf("worker %d focus filter: %v", w, err)
				} else if err := wire.CheckView(result.View); err != nil {
					errs <- fmt.Errorf("worker %d focus CheckView: %w", w, err)
				}
				md, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6, Action: "markdown", State: baseDetail.State}})
				if err != nil || md.View == nil {
					errs <- fmt.Errorf("worker %d markdown: %v", w, err)
				} else if err := wire.CheckView(md.View); err != nil {
					errs <- fmt.Errorf("worker %d markdown CheckView: %w", w, err)
				}
				split := testToken[:5] + "\u200b" + testToken[5:]
				redacted := redactSecrets("Authorization: Bearer "+split+" https://user:pass@plane.example/x", testToken)
				if strings.Contains(redacted, testToken) || strings.Contains(redacted, "\u200b") || !strings.Contains(redacted, "[REDACTED]") {
					errs <- fmt.Errorf("worker %d redaction: %q", w, redacted)
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
