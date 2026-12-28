package notifylog

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type metadataFixture struct {
	platform.Store
	calls int
	fail  bool
}

func (f *metadataFixture) InteractionMetadata(_ context.Context, id string, limit int) (assistantwire.CardMetadataPage, error) {
	f.calls++
	if f.fail || id != "card" || limit != 50 {
		return assistantwire.CardMetadataPage{}, errors.New("private-sentinel")
	}
	now := time.Unix(100, 0).UTC()
	return assistantwire.CardMetadataPage{Interactions: []assistantwire.CardMetadata{{ID: "card", Kind: "permission", Status: "resolved", CreatedAt: now, ResolvedAt: &now, TodoID: "task", DirectionID: "direction", Attempts: []assistantwire.CardAttempt{{At: now, Channel: "hub", Status: "held", ErrorCode: "secret_batch"}}}}}, nil
}

func TestCardMetadataOwnerOnly(t *testing.T) {
	log := newTestLog(t)
	f := &metadataFixture{Store: log.h.Store()}
	log.h.SetStore(f)
	for _, tc := range []struct{ role, device, extension string }{
		{"", "", ""}, {"extension", "device", "extension"}, {"answer", "device", ""}, {"scoped", "device", ""}, {"full", "", ""}, {"full", "device", "extension"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/interactions/metadata", nil)
		r.Header.Set(assistantwire.RoleHeader, tc.role)
		r.Header.Set(assistantwire.DeviceIDHeader, tc.device)
		r.Header.Set(assistantwire.ExtensionHeader, tc.extension)
		if rec := log.serve(r); rec.Code != http.StatusForbidden || rec.Body.Len() != 0 || f.calls != 0 {
			t.Fatalf("read permitted for %+v", tc)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/api/v1/interactions/metadata?id=card&limit=999", nil)
	r.Header.Set(assistantwire.RoleHeader, "full")
	r.Header.Set(assistantwire.DeviceIDHeader, "device")
	rec := log.serve(r)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d", rec.Code)
	}
	for _, key := range []string{"id", "kind", "status", "created_at", "resolved_at", "todo_id", "direction_id", "attempts", "channel", "error_code"} {
		if !strings.Contains(rec.Body.String(), `"`+key+`"`) {
			t.Errorf("missing %s", key)
		}
	}
	f.fail = true
	if rec := log.serve(r); rec.Code != http.StatusServiceUnavailable || rec.Body.Len() != 0 {
		t.Fatal("store error leaked or fell back to full history")
	}
}
