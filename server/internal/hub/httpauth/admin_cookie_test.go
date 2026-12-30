package httpauth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
)

// TestCompatibleAdminCookie reads the legacy cookie name and does not let an
// empty current cookie fall back to the legacy credential.
func TestCompatibleAdminCookie(t *testing.T) {
	names := compat.AdminCookieNames(false)

	request := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	request.AddCookie(&http.Cookie{Name: names[1], Value: "legacy"})
	cookie, err := CompatibleAdminCookie(request)
	if err != nil || cookie.Value != "legacy" {
		t.Fatalf("legacy cookie was not read: %v %+v", err, cookie)
	}

	request = httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	request.AddCookie(&http.Cookie{Name: names[1], Value: "legacy"})
	request.AddCookie(&http.Cookie{Name: names[0], Value: ""})
	cookie, err = CompatibleAdminCookie(request)
	if err != nil || cookie.Value != "" {
		t.Fatalf("empty current cookie fell back to legacy credential: %v %+v", err, cookie)
	}
}
