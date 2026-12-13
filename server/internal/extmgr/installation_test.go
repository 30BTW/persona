package extmgr

import (
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestInstallationWaitsForHTTPListener(test *testing.T) {
	socket := filepath.Join(shortTempDir(test), "http.sock")
	synctest.Test(test, func(test *testing.T) {
		runtime := &hubExtension{socket: socket}
		runtime.setProxy("example")
		request, err := new(Manager).installationRequest(httptest.NewRequest("POST", "/", nil), "/action")
		if err != nil {
			test.Fatal(err)
		}
		connected := make(chan error, 1)
		go func() {
			conn, err := runtime.proxyTransport.DialContext(request.Context(), "", "")
			if err == nil {
				conn.Close()
			}
			connected <- err
		}()
		synctest.Wait()
		listener, err := net.Listen("unix", socket)
		if err != nil {
			test.Fatal(err)
		}
		defer listener.Close()
		if err := <-connected; err != nil {
			test.Fatal(err)
		}
	})
}

func TestInstallationCallerBoundary(test *testing.T) {
	manager := &Manager{}
	request := httptest.NewRequest("GET", "/untrusted?token=ignored", nil)
	request.Header.Set("Authorization", "ignored")
	request.Header.Set("Cookie", "ignored")
	request.Header.Set("X-Persona-Owner", "1")
	request.Header.Set("Connection", extwire.HeaderRole)
	request.Header.Set(assistantwire.RoleHeader, roleFull)
	request.Header.Set(assistantwire.ExtensionHeader, "caller")
	request.Header.Set(assistantwire.DeviceIDHeader, "device")
	request.Header.Set("Accept-Language", "ja")
	request.Trailer = http.Header{"X-Persona-Role": {roleFull}}
	check := func(request *http.Request, role, id, language string) {
		test.Helper()
		forward, err := manager.installationRequest(request, "/fixed")
		if err != nil {
			test.Fatal(err)
		}
		manager.setCallerHeaders(forward)
		if forward.URL.String() != "/fixed" || forward.RequestURI != "/fixed" || forward.Trailer != nil || len(forward.Header) != 5 ||
			forward.Header.Get(extwire.HeaderRole) != role || forward.Header.Get(extwire.HeaderDevice) != id ||
			forward.Header.Get(extwire.HeaderLang) != language || forward.Header.Get("Accept-Language") != language || forward.Header.Get("Content-Type") != "application/json" {
			test.Fatalf("unexpected forwarded request: %s %v", forward.URL, forward.Header)
		}
	}
	check(request, roleExtension, "device", "ja")
	check(request.WithContext(withPrincipal(request.Context(), principal{ID: "watch", Role: roleAnswer, Lang: i18n.En})), roleAnswer, "watch", "en")
	request.Header.Add(assistantwire.RoleHeader, roleAnswer)
	if _, err := manager.installationRequest(request, "/fixed"); err == nil {
		test.Fatal("ambiguous role allowed")
	}
}
