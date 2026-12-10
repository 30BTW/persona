package apierr

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDialogOpenNamesUndeliveredAgent(t *testing.T) {
	err := &rpc.Error{Code: "dialog_open", Message: "picker", Data: json.RawMessage(`{"delivered":"none","dialog":"Approaching rate limits","session_id":"worker"}`)}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		body := CallStatusBody(langWriter{httptest.NewRecorder(), lang}, 409, err)
		text := body["error"].(string)
		if !strings.Contains(text, "worker") || !strings.Contains(text, "Approaching rate limits") || body["delivered"] != "none" {
			t.Fatalf("%s: %v", lang, body)
		}
		raw, _ := json.Marshal(body)
		var again map[string]any
		if json.Unmarshal(LocalizeErrorJSON(lang, raw), &again) != nil || again["error"] != text {
			t.Fatalf("stored refusal changed: %s", raw)
		}
	}
}
