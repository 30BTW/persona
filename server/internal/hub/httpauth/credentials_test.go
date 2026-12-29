package httpauth

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
)

func TestCredentialPrecedenceAndForwarding(t *testing.T) {
	bearer := strings.Repeat("a", 40)
	socket := strings.Repeat("b", 40)
	query := strings.Repeat("c", 40)
	signature := "v1.claims." + strings.Repeat("d", 40)
	protocol := "persona-auth." + base64.RawURLEncoding.EncodeToString([]byte(socket))
	for _, test := range []struct {
		name, header, protocol, query string
		token, presented              string
		signed                        bool
	}{
		{"bearer before socket", "Bearer " + bearer, protocol, "sig=" + signature, bearer, bearer, false},
		{"socket before signature", "", protocol, "sig=" + signature, socket, socket, false},
		{"encoded signature before query", "", "", "%73ig=" + signature + "&token=" + query, "", signature, true},
		{"empty signature blocks query", "", "", "sig&token=" + query, "", "", true},
		{"ambiguous signature", "", "", "sig=" + signature + "&sig=" + signature, "", "", true},
		{"empty socket blocks query", "", "persona-auth.", "token=" + query, "", "", false},
		{"invalid socket blocks query", "", "persona-auth.!", "token=" + query, "", "", false},
		{"duplicate socket blocks query", "", protocol + ", " + protocol, "token=" + query, "", "", false},
		{"query only", "", "", "token=" + query, query, query, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/api/v1/ws?"+test.query, nil)
			request.Header.Set("Authorization", test.header)
			request.Header.Set("Upgrade", "websocket")
			request.Header.Set("Sec-WebSocket-Protocol", "persona, "+test.protocol)
			request.Header.Set(extwire.HeaderManagerProof, "private")
			token, signed, cleaned := Credential(request)
			if token != test.token || signed != test.signed || PresentedCredential(request) != test.presented {
				t.Fatalf("center token %q, signed %t, member credential %q", token, signed, PresentedCredential(request))
			}
			proof, downstream := TakeManagerProof(cleaned)
			if proof != "private" || downstream.Header.Get(extwire.HeaderManagerProof) != "" || strings.Contains(downstream.Header.Get("Sec-WebSocket-Protocol"), "persona-auth.") {
				t.Fatalf("unexpected forwarded headers: %v", downstream.Header)
			}
			if request.Header.Get(extwire.HeaderManagerProof) != "private" || request.Header.Get("Sec-WebSocket-Protocol") != "persona, "+test.protocol {
				t.Fatal("authentication modified the original request")
			}
		})
	}
}

func TestMemberMovesOnlySocketCredentialsForOlderCenters(t *testing.T) {
	token := strings.Repeat("a", 40)
	for _, test := range []struct {
		path, authorization string
		move                bool
	}{
		{"/api/v1/ws", "", true},
		{"/api/v1/ws/", "", false},
		{"/api/v1/ws", "Bearer existing", false},
	} {
		request := httptest.NewRequest(http.MethodGet, test.path, nil)
		request.Header.Set("Authorization", test.authorization)
		request.Header.Set("Upgrade", "websocket")
		request.Header.Set("Sec-WebSocket-Protocol", "persona, persona-auth."+base64.RawURLEncoding.EncodeToString([]byte(token)))
		forward, protocol := WSAuthForCenter(request)
		if test.move {
			if protocol != "persona" || forward.Header.Get("Authorization") != "Bearer "+token || forward.Header.Get("Sec-WebSocket-Protocol") != "persona" {
				t.Fatalf("unexpected center handshake: %q, %v", protocol, forward.Header)
			}
		} else if forward != request || protocol != "" {
			t.Fatalf("rewrote %s with authorization %q", test.path, test.authorization)
		}
	}
}

func TestCredentialStrictAuthorizationHeader(t *testing.T) {
	bearer := strings.Repeat("a", 40)
	other := strings.Repeat("e", 40)
	socket := strings.Repeat("b", 40)
	query := strings.Repeat("c", 40)
	signature := "v1.claims." + strings.Repeat("d", 40)
	protocol := "persona-auth." + base64.RawURLEncoding.EncodeToString([]byte(socket))

	cases := []struct {
		name    string
		headers []string
	}{
		{"raw token without Bearer scheme", []string{bearer}},
		{"basic scheme", []string{"Basic dXNlcjpwYXNz"}},
		{"lowercase bearer scheme", []string{"bearer " + bearer}},
		{"bare Bearer without space", []string{"Bearer"}},
		{"empty bearer value", []string{"Bearer "}},
		{"whitespace-only bearer value", []string{"Bearer   \t"}},
		{"duplicate bearer headers", []string{"Bearer " + bearer, "Bearer " + other}},
		{"duplicate bearer and basic headers", []string{"Bearer " + bearer, "Basic dXNlcjpwYXNz"}},
		{"leading empty then valid bearer", []string{"", "Bearer " + bearer}},
		{"duplicate empty authorization headers", []string{"", ""}},
	}

	fallbacks := []struct {
		name     string
		query    string
		wsHeader bool
	}{
		{"blocks subprotocol and sig", "sig=" + signature, true},
		{"blocks subprotocol and query token", "token=" + query, true},
		{"blocks sig without websocket", "sig=" + signature, false},
		{"blocks query token without websocket", "token=" + query, false},
	}

	for _, tc := range cases {
		for _, fb := range fallbacks {
			t.Run(tc.name+"/"+fb.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/ws?"+fb.query, nil)
				for _, h := range tc.headers {
					req.Header.Add("Authorization", h)
				}
				if fb.wsHeader {
					req.Header.Set("Upgrade", "websocket")
					req.Header.Set("Sec-WebSocket-Protocol", "persona, "+protocol)
				}
				token, signed, cleaned := Credential(req)
				if token != "" || signed {
					t.Fatalf("Credential() = (%q, %t), want (\"\", false)", token, signed)
				}
				if got := PresentedCredential(req); got != "" {
					t.Fatalf("PresentedCredential() = %q, want \"\"", got)
				}
				if fb.wsHeader {
					if strings.Contains(cleaned.Header.Get("Sec-WebSocket-Protocol"), WSAuthTokenPrefix) {
						t.Fatalf("cleaned request still contains subprotocol credential: %v", cleaned.Header.Values("Sec-WebSocket-Protocol"))
					}
					if req.Header.Get("Sec-WebSocket-Protocol") != "persona, "+protocol {
						t.Fatal("Credential modified original request")
					}
				}
			})
		}
	}
}

func TestWSAuthForCenterPreservesPresentAuthorization(t *testing.T) {
	socketToken := strings.Repeat("a", 40)
	existing := strings.Repeat("b", 40)
	other := strings.Repeat("c", 40)
	subprotocol := "persona, persona-auth." + base64.RawURLEncoding.EncodeToString([]byte(socketToken))

	t.Run("absent header moves subprotocol", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/ws", nil)
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Protocol", subprotocol)
		forward, proto := WSAuthForCenter(req)
		if proto != WSAuthSubprotocol || forward.Header.Get("Authorization") != "Bearer "+socketToken || forward.Header.Get("Sec-WebSocket-Protocol") != WSAuthSubprotocol {
			t.Fatalf("unexpected center handshake: %q, %v", proto, forward.Header)
		}
	})

	cases := []struct {
		name    string
		headers []string
	}{
		{"empty then valid bearer", []string{"", "Bearer " + existing}},
		{"duplicate bearer headers", []string{"Bearer " + existing, "Bearer " + other}},
		{"duplicate empty headers", []string{"", ""}},
		{"basic scheme", []string{"Basic dXNlcjpwYXNz"}},
		{"empty bearer value", []string{"Bearer "}},
		{"raw token without scheme", []string{existing}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/ws", nil)
			for _, h := range tc.headers {
				req.Header.Add("Authorization", h)
			}
			req.Header.Set("Upgrade", "websocket")
			req.Header.Set("Sec-WebSocket-Protocol", subprotocol)

			forward, proto := WSAuthForCenter(req)
			if forward != req || proto != "" {
				t.Fatalf("WSAuthForCenter overwrote Authorization %q: proto=%q, forwarded=%v", tc.headers, proto, forward.Header.Values("Authorization"))
			}
			got := req.Header.Values("Authorization")
			if len(got) != len(tc.headers) {
				t.Fatalf("Authorization headers mutated: got %q, want %q", got, tc.headers)
			}
			for i := range tc.headers {
				if got[i] != tc.headers[i] {
					t.Fatalf("Authorization[%d] = %q, want %q", i, got[i], tc.headers[i])
				}
			}
		})
	}
}
