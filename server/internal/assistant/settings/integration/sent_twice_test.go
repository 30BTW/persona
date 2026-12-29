package integration_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
)

// A member sent twice counts as encoding/json reads it: each one in turn, whatever its case, a null as not sent. Each
// package here also owns a member the request declares itself. The route saves neither module values nor retired switches.
func TestSettingSentTwice(t *testing.T) {
	const old, first, second = `[{"tag":"old","color":""}]`, `[{"tag":"first"}]`, `[{"tag":"second"}]`
	for _, tc := range []struct {
		name, key, stored, body string
		status                  int
		want                    string
	}{
		{"last counts", "collaboration_roles", `true`, `{"collaboration_roles":true,"COLLABORATION_ROLES":false}`, 200, `false`},
		{"each is checked", "collaboration_roles", `true`, `{"collaboration_roles":1,"collaboration_roles":false}`, 400, `true`},
		{"null is not sent", "collaboration_roles", `true`, `{"collaboration_roles":false,"COLLABORATION_ROLES":null}`, 200, `true`},
		{"last counts", "conversation_groups", old, `{"conversation_groups":` + first + `,"CONVERSATION_GROUPS":` + second + `}`, 200, `[{"tag":"second","color":"blue"}]`},
		{"each is checked", "conversation_groups", old, `{"conversation_groups":1,"conversation_groups":` + second + `}`, 400, old},
		{"null is not sent", "conversation_groups", old, `{"conversation_groups":` + second + `,"CONVERSATION_GROUPS":null}`, 200, old},
		{"last counts", "integrations_v2", `true`, `{"integrations_v2":true,"INTEGRATIONS_V2":false}`, 200, `true`},
		{"each is checked", "integrations_v2", `true`, `{"integrations_v2":1,"integrations_v2":false}`, 400, `true`},
		{"null is not sent", "integrations_v2", `true`, `{"integrations_v2":false,"INTEGRATIONS_V2":null}`, 200, `true`},
		{"last counts", "briefing_waits", `{"kept":1}`, `{"briefing_waits":1,"BRIEFING_WAITS":2}`, 200, `{"kept":1}`},
	} {
		for _, method := range []string{http.MethodPut, http.MethodPatch} {
			t.Run(tc.key+" "+tc.name+" "+method, func(t *testing.T) {
				st := &platformtest.MemStore{}
				if err := st.PutSetting(t.Context(), "assistant", map[string]any{tc.key: json.RawMessage(tc.stored)}); err != nil {
					t.Fatal(err)
				}
				s := newPermissionManager(t, newPermissionSettingsHub(), st, "assistant")
				w := assistantHTTPRequest(t, s, method, "/api/v1/assistant", "assistant", "full", tc.body)
				var saved map[string]json.RawMessage
				if _, err := st.Setting(t.Context(), "assistant", &saved); err != nil || w.Code != tc.status || string(saved[tc.key]) != tc.want {
					t.Fatalf("status %d, saved %s, err %v; want %d, %s", w.Code, saved[tc.key], err, tc.status, tc.want)
				}
			})
		}
	}
}
