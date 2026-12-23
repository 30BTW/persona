package reviewtest

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// CheckDefaultByteBudget exercises CheckByteBudget with the standard multibyte review fixture.
func CheckDefaultByteBudget(t *testing.T, fixture Fixture) {
	CheckByteBudget(t, fixture, db.ReviewSnapshot{
		Title:    strings.Repeat("架构评审文档", 30),
		Markdown: "# " + strings.Repeat("重要章节标题内容", 20),
	}, db.ReviewComment{
		SectionKey:   "sec-1",
		SectionLabel: strings.Repeat("核心架构章节", 8),
		AuthorName:   "评审者",
		AuthorRole:   "reviewer",
		Visibility:   "public",
		QuoteText:    strings.Repeat("关键条款<&>", 10),
		Body:         strings.Repeat("中文多字节意见<>\"", 40),
		IPHash:       strings.Repeat("a", 64),
	})
}

// CheckOptInGate verifies that disabling external-review closes owner routes, public review pages/API,
// AppReviews bus RPCs, and background digest delivery without deleting stored snapshots or comments,
// and that re-enabling restores all surfaces with history intact.
func CheckOptInGate(
	t *testing.T,
	fixture Fixture,
	messages <-chan []byte,
	setFeatures func([]string),
	appCall func(context.Context, string, assistantwire.AppCall) (json.RawMessage, bool, error),
) {
	t.Helper()
	snapID, rawTok := fixture.Create(t, map[string]any{
		"title":          "Design Spec",
		"markdown":       "# Overview\nBody text",
		"source_machine": "m-1",
		"source_session": "s-1",
		"confirmed":      true,
	})
	commentBody, _ := json.Marshal(map[string]any{
		"display_name": "Reviewer",
		"section_key":  "sec-1",
		"body":         "Looks good",
	})
	cReq := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/public/reviews/"+rawTok+"/comments", bytes.NewReader(commentBody))
	cReq.RemoteAddr = "198.51.100.41:1234"
	cReq.Header.Set("Content-Type", "application/json")
	cw := httptest.NewRecorder()
	fixture.Handler.ServeHTTP(cw, cReq)
	if cw.Code != http.StatusCreated {
		t.Fatalf("guest comment with external-review on: %d %s", cw.Code, cw.Body.String())
	}

	assertClosed := func(label string, features []string) {
		t.Helper()
		setFeatures(features)
		for _, tc := range []struct{ method, path string }{
			{http.MethodGet, "/api/v1/review-shares"},
			{http.MethodPost, "/api/v1/review-shares"},
			{http.MethodGet, "/api/v1/review-shares/" + snapID},
			{http.MethodPost, "/api/v1/review-shares/" + snapID + "/digest"},
		} {
			r := httptest.NewRequest(tc.method, "https://hub.example.test"+tc.path, nil)
			r.RemoteAddr = "127.0.0.1:1234"
			r.Header.Set("Authorization", "Bearer "+fixture.Token)
			rec := httptest.NewRecorder()
			fixture.Handler.ServeHTTP(rec, r)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s: %s %s = %d, want 404", label, tc.method, tc.path, rec.Code)
			}
		}
		for _, p := range []string{"/r/" + rawTok, "/review-assets/app.js", "/api/public/reviews/" + rawTok} {
			r := httptest.NewRequest(http.MethodGet, "https://hub.example.test"+p, nil)
			rec := httptest.NewRecorder()
			fixture.Handler.ServeHTTP(rec, r)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s: GET %s = %d, want 404", label, p, rec.Code)
			}
		}
		if _, _, err := appCall(t.Context(), assistantwire.AssistantID, assistantwire.AppCall{
			AppID: assistantwire.AppReviews, Method: assistantwire.ReviewsList, Params: json.RawMessage(`{}`),
		}); err == nil {
			t.Fatalf("%s: expected AppReviews list refusal", label)
		}
		if _, _, err := appCall(t.Context(), assistantwire.AssistantID, assistantwire.AppCall{
			AppID: assistantwire.AppReviews, Method: assistantwire.ReviewsGet,
			Params: json.RawMessage(`{"id":"` + snapID + `"}`),
		}); err == nil {
			t.Fatalf("%s: expected AppReviews get refusal", label)
		}
		if digested, err := fixture.Flush(0); err != nil || digested != 0 {
			t.Fatalf("%s: Flush = %d, %v; want 0, nil", label, digested, err)
		}
		select {
		case msg := <-messages:
			t.Fatalf("%s: unexpected digest notification while off: %s", label, string(msg))
		default:
		}
		snap, _, comments, err := fixture.Store.ReviewSnapshotByID(t.Context(), snapID)
		if err != nil || snap.ID != snapID || len(comments) != 1 || comments[0].Body != "Looks good" {
			t.Fatalf("%s: historical snapshot/comments altered while off: err=%v snap=%+v comments=%+v", label, err, snap, comments)
		}
	}

	assertClosed("module off", []string{"modules", "module.weekly-review", "module.web-publishing", "module.second-opinion"})
	assertClosed("older manager without modules marker", []string{"extensions"})
	assertClosed("older manager announcing feature without marker", []string{"module.external-review"})
	assertClosed("disconnected manager", nil)

	setFeatures([]string{"modules", "module.external-review"})
	listReq := httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/v1/review-shares", nil)
	listReq.RemoteAddr = "127.0.0.1:1234"
	listReq.Header.Set("Authorization", "Bearer "+fixture.Token)
	lw := httptest.NewRecorder()
	fixture.Handler.ServeHTTP(lw, listReq)
	if lw.Code != http.StatusOK {
		t.Fatalf("re-enabled list: %d %s", lw.Code, lw.Body.String())
	}
	if _, _, err := appCall(t.Context(), assistantwire.AssistantID, assistantwire.AppCall{
		AppID: assistantwire.AppReviews, Method: assistantwire.ReviewsList, Params: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatalf("re-enabled AppReviews list failed: %v", err)
	}
	if digested, err := fixture.Flush(0); err != nil || digested != 1 {
		t.Fatalf("re-enabled digest flush = %d, %v; want 1, nil", digested, err)
	}
	select {
	case <-messages:
	case <-time.After(2 * time.Second):
		t.Fatal("re-enabled digest did not deliver notification")
	}
}
