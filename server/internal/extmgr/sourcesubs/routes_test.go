package sourcesubs

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/subscriptions"
)

// A failed draft carries the draft for the manual editor.
func TestSubscriptionErrorsCarryTheDraft(t *testing.T) {
	rec := httptest.NewRecorder()
	writeSubscriptionErr(rec, &subscriptions.Error{Status: http.StatusUnprocessableEntity, Code: subscriptions.CodeNoTitle, Message: "No item has a title.",
		Draft: &subscriptions.Recipe{Tool: "list"}})
	var body map[string]any
	if json.Unmarshal(rec.Body.Bytes(), &body) != nil || body["code"] != "no_title" || body["recipe"].(map[string]any)["tool"] != "list" {
		t.Fatalf("%s", rec.Body.String())
	}
}
