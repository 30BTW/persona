package hub

import (
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
)

// The admin setup and password-change flow still accepts the legacy cookie name;
// cookie parsing itself is unit-tested in hub/httpauth.
func TestCompatibleAdminCookiePresenceAndPasswordChange(t *testing.T) {
	names := compat.AdminCookieNames(false)
	_, _, mux := adminTestHub(t)
	client := &adminClient{t: t, h: mux, remote: ip4(192, 168, 1, 20) + ":5000"}
	code, _, _ := client.do("POST", "/api/v1/admin/setup", `{"password":"fixture password"}`)
	if code != 200 {
		t.Fatal("setup", code)
	}
	client.cookie.Name = names[1]
	code, output, _ := client.do("POST", "/api/v1/admin/password", `{"current":"fixture password","new":"new fixture password"}`)
	if code != 200 {
		t.Fatalf("legacy cookie password change: %d %v", code, output)
	}
	if code, _, _ := client.do("GET", "/api/v1/admin/overview", ""); code != 200 {
		t.Fatal("current session was lost")
	}
}
