package healthhost

import (
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestPreferencesCompat(t *testing.T) {
	tr := &stubWorkoutTransport{status: http.StatusOK, body: `{"initialized":true,"ongoing_main_chat":false,"revision":45}`}
	got, err := PreferencesCompat(t.Context(), tr)
	if err != nil || !got.Initialized || got.OngoingMainChat != proto.BoolFalse || got.Revision != 45 {
		t.Fatalf("snapshot = %+v, err = %v", got, err)
	}
	if tr.methods[0] != http.MethodGet || tr.paths[0] != "/__health_compat/v1/preferences/conversation" ||
		tr.headers[0].Get("X-Persona-Health-Compat") != "1" || len(tr.bodies[0]) != 0 {
		t.Fatalf("unexpected preferences request: %+v", tr)
	}
	tr.body = `{"initialized":false,"ongoing_main_chat":false,"revision":0}`
	if got, err := PreferencesCompat(t.Context(), tr); err != nil || got.Initialized {
		t.Fatalf("before import = %+v, err = %v", got, err)
	}
	for _, body := range []string{`{`, `{"initialized":true,"revision":1}`, `{"initialized":true,"ongoing_main_chat":true,"revision":0}`} {
		tr.body = body
		if _, err := PreferencesCompat(t.Context(), tr); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
	tr.status, tr.body = http.StatusServiceUnavailable, `{"initialized":true,"ongoing_main_chat":true,"revision":1}`
	if _, err := PreferencesCompat(t.Context(), tr); err == nil {
		t.Fatal("accepted failed read")
	}
}
