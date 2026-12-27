// Package larktest runs the Lark extension's program for the tests of who calls it, with a made-up app secret and the
// host's managed secrets in memory.
//
//persona:layer testkit
package larktest

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
	larkext "github.com/nwverse/persona/server/extensions/lark"
)

// AppSecret is the secret the running extension holds.
const AppSecret = "synthetic-app-secret"

// Program is the extension running for one app.
type Program struct {
	host  *exttest.Host
	appID string
	// Kept receives what the extension keeps in its managed secrets, each time it does.
	Kept chan string
}

// Start runs the extension until the test ends.
func Start(t testing.TB, appID string) *Program {
	t.Helper()
	p := &Program{appID: appID, Kept: make(chan string, 100)}
	p.host = exttest.StartWith(t, larkext.Manifest, exttest.Serve(t, larkext.Program()), func(init *wire.InitializeParams) {
		init.Config, _ = json.Marshal(map[string]string{"app_id": appID})
		init.Secrets = map[string]string{"app_secret": AppSecret}
	})
	p.host.Answer("secrets.get", func(json.RawMessage) (any, error) { return map[string]any{"exists": false}, nil })
	p.host.Answer("secrets.put", func(raw json.RawMessage) (any, error) {
		p.Kept <- string(raw)
		return map[string]any{"created": true, "updated_at": "2026-12-27T00:00:00Z"}, nil
	})
	return p
}

// Refresh trades a refresh token at the platform at domain, as the host asks for it.
func (p *Program) Refresh(domain, refreshToken string) (wire.LarkUserTokenResult, error) {
	var r wire.LarkUserTokenResult
	err := p.host.Call("lark_tokens.user", wire.LarkUserTokenParams{Contribution: "app", AppID: wire.LarkAppID(p.appID), Domain: domain,
		GrantType: wire.LarkUserGrantTypeRefreshToken, RefreshToken: refreshToken}, &r)
	return r, err
}
