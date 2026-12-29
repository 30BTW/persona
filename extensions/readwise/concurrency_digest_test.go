package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestConcurrentDigestPagesFiltersAndRedaction(t *testing.T) {
	var docs []document
	for i := 1; i <= 120; i++ {
		docs = append(docs, document{
			ID:              fmt.Sprintf("doc-%03d", i),
			Title:           fmt.Sprintf("Article %03d %s", i, testToken),
			Author:          "Author",
			SiteName:        "Site",
			ReadingProgress: float64(i%5) / 4,
			Notes:           "note " + fmt.Sprint(i),
			SourceURL:       "https://example.com/a" + fmt.Sprint(i),
		})
	}
	pages := map[string]listPage{
		"":   {Count: 120, Cursor: "c1", Results: docs[:40]},
		"c1": {Count: 120, Cursor: "c2", Results: docs[40:80]},
		"c2": {Count: 120, Results: docs[80:]},
	}
	f := newDigestFixture(t, pages)
	a := f.app()
	detail := document{ID: "doc-001", Title: "Article", Author: "Author", SourceURL: "https://example.com/a1", ReadingProgress: 0.5, Notes: "note line\nsecond " + testToken, HTMLContent: "<p>Body.</p>"}
	highlights := []document{{ID: "h1", ParentID: "doc-001", Content: "quote " + testToken, Notes: "note Bearer abc123"}}
	args := []string{
		`{}`,
		`{"status":"in_progress","limit":5}`,
		`{"status":"unread","pages":3,"limit":10}`,
		`{"query":"Article","status":"finished","pages":2}`,
		`{"location":"new","pages":1,"limit":50}`,
	}
	const (
		workers    = 8
		iterations = 10
		opsPerIter = 5
	)
	var successes atomic.Int32
	errs := make(chan error, workers*iterations*opsPerIter)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for it := 0; it < iterations; it++ {
				arg := args[(worker+it)%len(args)]
				out, err := a.callTool(context.Background(), "readwise_digest", json.RawMessage(arg))
				if err != nil {
					errs <- fmt.Errorf("digest: %w", err)
				} else if utf8.RuneCountInString(out) > maxDigestOutputRunes || len(out) > maxDigestOutputBytes || !strings.HasPrefix(out, "Readwise digest") {
					errs <- fmt.Errorf("digest output invalid")
				} else if strings.Contains(out, testToken) {
					errs <- fmt.Errorf("digest leaked token")
				} else {
					successes.Add(1)
				}

				filter := []string{"", "in_progress", "unread"}[(worker+it)%3]
				v, err := a.page(context.Background(), uiRequestFor("en", 6), pageState{Progress: filter})
				if err != nil {
					errs <- fmt.Errorf("page: %w", err)
				} else if err := wire.CheckView(v); err != nil {
					errs <- fmt.Errorf("page CheckView: %w", err)
				} else if strings.Contains(fmt.Sprint(v), testToken) {
					errs <- fmt.Errorf("page leaked token")
				} else {
					successes.Add(1)
				}

				actionValue := filter
				if actionValue == "" {
					actionValue = "all"
				}
				res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					Locale: "en", UIVersion: 6, Action: "progress-filter", State: v.State, Values: map[string]string{"progress": actionValue},
				}})
				if err != nil {
					errs <- fmt.Errorf("action: %w", err)
				} else if res.View == nil || wire.CheckView(res.View) != nil {
					errs <- fmt.Errorf("action view invalid")
				} else {
					successes.Add(1)
				}

				dv, err := detailViewWithToken(uiRequestFor("en", 6), pageState{Mode: "detail", DocumentID: "doc-001", DraftID: "d1", ShowMarkdown: true}, detail, highlights, testToken)
				if err != nil {
					errs <- fmt.Errorf("detail: %w", err)
				} else if err := wire.CheckView(dv); err != nil {
					errs <- fmt.Errorf("detail CheckView: %w", err)
				} else if strings.Contains(fmt.Sprint(dv), testToken) {
					errs <- fmt.Errorf("detail leaked token")
				} else {
					successes.Add(1)
				}

				redacted := redactSecrets("Authorization: Bearer abc123 "+testToken+" https://u:p@example.com/x", testToken)
				if strings.Contains(redacted, testToken) || strings.Contains(redacted, "abc123") || strings.Contains(redacted, "u:p") {
					errs <- fmt.Errorf("redaction leaked")
				} else {
					successes.Add(1)
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	want := int32(workers * iterations * opsPerIter)
	if got := successes.Load(); got != want {
		t.Fatalf("successes = %d, want %d", got, want)
	}
}
