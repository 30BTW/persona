package apierr_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A blocked bot's refusal, from its computer or from the manager, is one answer to a client: 403, nothing delivered, no use in
// trying again, in the client's language whatever the computer's own is.
func TestBotBlockedRefusalAsAClientGetsIt(t *testing.T) {
	refusal, rec := proto.BotBlockedRefusal(i18n.T(i18n.Ja, "rpc-errors.bot_blocked")), httptest.NewRecorder()
	apierr.Call(rec, refusal)
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		raw, _ := json.Marshal(apierr.LocalizedBody(rec.Code, refusal.Code, refusal, l))
		var body struct {
			Code      string `json:"code"`
			Error     string `json:"error"`
			Delivered string `json:"delivered"`
			Retryable *bool  `json:"retryable"`
		}
		if err := json.Unmarshal(raw, &body); err != nil || rec.Code != http.StatusForbidden || body.Code != proto.CodeBotBlocked || body.Delivered != "none" ||
			body.Retryable == nil || *body.Retryable || body.Error != i18n.T(l, "rpc-errors.bot_blocked") {
			t.Errorf("%s: %d %s", l, rec.Code, raw)
		}
	}
}
