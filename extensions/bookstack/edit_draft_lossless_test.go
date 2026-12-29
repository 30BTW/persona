package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestDetailEditPreservesOriginalMarkdownAndTitle(t *testing.T) {
	originalName := "Title " + testTokenID + " setup"
	originalMarkdown := strings.Join([]string{
		"# Heading",
		"",
		"\tindented code",
		"URL: https://user:pass@example.com/private",
		"Authorization: Bearer bearer-secret",
		"Token: header-secret",
		"key " + testTokenID + " and " + testTokenSecret,
	}, "\n")
	item := page{
		ID: 42, BookID: 7, Name: originalName, Markdown: originalMarkdown,
		UpdatedAt: "2026-11-10T10:00:00Z",
	}
	var updates []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/pages/42" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method == http.MethodPut {
			var in map[string]any
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			updates = append(updates, in)
			updated := item
			if name, ok := in["name"].(string); ok {
				updated.Name = name
			}
			if markdown, ok := in["markdown"].(string); ok {
				updated.Markdown = markdown
			}
			_ = json.NewEncoder(w).Encode(updated)
			return
		}
		_ = json.NewEncoder(w).Encode(item)
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testTokenID, testTokenSecret), receipts: newWriteStore("")}

	detail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "detail",
		State:  ext.EncodeState(pageState{Mode: "pages", BookID: 7, BookName: "Reading"}),
		Values: map[string]string{"id": "42"},
	}})
	if err != nil || detail.View == nil {
		t.Fatalf("detail action: %v %+v", err, detail)
	}
	if err := wire.CheckView(detail.View); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(detail.View.Title, testTokenID) || !strings.Contains(detail.View.Title, "[REDACTED]") {
		t.Fatalf("detail view title was not redacted: %q", detail.View.Title)
	}
	display := detail.View.Sections[1]
	var shown strings.Builder
	for _, comp := range display.Items {
		shown.WriteString(comp.Text)
	}
	for _, leak := range []string{testTokenID, testTokenSecret, "user:pass", "bearer-secret", "header-secret"} {
		if strings.Contains(shown.String(), leak) {
			t.Fatalf("detail display leaked %q: %q", leak, shown.String())
		}
	}
	if !strings.Contains(shown.String(), "[REDACTED]") {
		t.Fatalf("detail display was not redacted: %q", shown.String())
	}

	editBtn := findViewComponent(detail.View, func(c wire.Component) bool {
		return c.Action != nil && c.Action.ID == "edit" && c.Action.Push != nil
	})
	if editBtn == nil {
		t.Fatalf("edit push button missing: %+v", detail.View.Sections)
	}
	var editState pageState
	if err := json.Unmarshal([]byte(editBtn.Action.Push.State), &editState); err != nil {
		t.Fatal(err)
	}
	wantTitle := clipText(sanitizeSingleLine(originalName), maxTitleChars)
	wantMarkdown := sanitizeMultiline(originalMarkdown)
	if editState.Mode != "edit" || editState.Name != wantTitle || editState.Markdown != wantMarkdown {
		t.Fatalf("edit push state is not lossless:\nname=%q want %q\nmarkdown=%q want %q", editState.Name, wantTitle, editState.Markdown, wantMarkdown)
	}
	if !strings.Contains(editState.Name, testTokenID) || !strings.Contains(editState.Markdown, "\t") ||
		!strings.Contains(editState.Markdown, "https://user:pass@example.com/private") ||
		!strings.Contains(editState.Markdown, "Authorization: Bearer bearer-secret") ||
		strings.Contains(editState.Markdown, "[REDACTED]") {
		t.Fatalf("edit push state was rewritten: %+v", editState)
	}

	exported, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "markdown", State: detail.View.State,
	}})
	if err != nil || exported.View == nil {
		t.Fatalf("markdown export action: %v", err)
	}
	exportSec := markdownSectionView(exported.View, "en")
	if exportSec == nil || len(exportSec.Items) == 0 {
		t.Fatalf("markdown export section missing: %+v", exported.View.Sections)
	}
	exportText := exportSec.Items[0].Text
	for _, leak := range []string{testTokenID, testTokenSecret, "user:pass", "bearer-secret", "header-secret"} {
		if strings.Contains(exportText, leak) || strings.Contains(exported.View.Title, leak) {
			t.Fatalf("markdown export leaked %q: %q", leak, exportText)
		}
	}
	if !strings.Contains(exportText, "[REDACTED]") {
		t.Fatalf("markdown export was not redacted: %q", exportText)
	}

	review, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-edit", State: editBtn.Action.Push.State,
		Values: map[string]string{"name": editState.Name, "markdown": editState.Markdown},
	}})
	if err != nil || review.View == nil {
		t.Fatalf("review-edit: %v", err)
	}
	if err := wire.CheckView(review.View); err != nil {
		t.Fatal(err)
	}
	reviewState := decodeViewState(t, review.View)
	if reviewState.Mode != "review-edit" || reviewState.Name != wantTitle || reviewState.Markdown != wantMarkdown {
		t.Fatalf("review-edit state changed the draft: %+v", reviewState)
	}
	confirmed, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "confirm-edit", State: review.View.State,
	}})
	if err != nil || !confirmed.Pop {
		t.Fatalf("confirm-edit: %v %+v", err, confirmed)
	}
	if len(updates) != 1 {
		t.Fatalf("updates = %d, want 1", len(updates))
	}
	if got, _ := updates[0]["name"].(string); got != originalName {
		t.Fatalf("saved name = %q, want %q", got, originalName)
	}
	gotMarkdown, _ := updates[0]["markdown"].(string)
	if gotMarkdown != wantMarkdown || !strings.Contains(gotMarkdown, "\t") ||
		!strings.Contains(gotMarkdown, "https://user:pass@example.com/private") ||
		!strings.Contains(gotMarkdown, "Authorization: Bearer bearer-secret") ||
		strings.Contains(gotMarkdown, "[REDACTED]") {
		t.Fatalf("saved markdown was not lossless: %q", gotMarkdown)
	}
}
