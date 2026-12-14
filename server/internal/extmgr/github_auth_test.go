package extmgr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/githubwire"
)

// The user's choice of GitHub's source is kept and applied again at the next start; a machine the hub does not
// know is refused.
func TestGitHubSourceChoice(t *testing.T) {
	h := newTestManager(t)
	h.store = newKeepStore()
	h.connectors = connector.NewRegistry(nil)
	gh := newTestGitHub(t, githubwire.Config{Auth: githubwire.AuthConfig{FromMachine: "mac"}}, "示例 Mac", func(context.Context, string) (string, error) {
		return "", githubwire.ErrOffline
	})
	gh.UseSecrets(h.secretsFor("github"))
	if err := h.addConnector(gh); err != nil {
		t.Fatal(err)
	}
	mux := h.routes()
	code, out := call(t, mux, "GET", "/api/v1/connectors/github/auth", h.cfg.Token, "")
	if code != 200 || out["source"] != "machine" || out["machine"] != "mac" {
		t.Fatalf("hub.json's default: %d %v", code, out)
	}
	if code, _ := call(t, mux, "PUT", "/api/v1/connectors/github/auth", h.cfg.Token, `{"source":"machine","machine":"nope"}`); code != 400 {
		t.Fatalf("an unknown machine: %d", code)
	}
	code, out = call(t, mux, "PUT", "/api/v1/connectors/github/auth", h.cfg.Token, `{"source":"device"}`)
	if code != 200 || out["source"] != "device" || gh.Source() != githubwire.SourceDevice {
		t.Fatalf("device: %d %v", code, out)
	}
	// The next start: hub.json still says mac, the kept choice wins.
	gh2 := newTestGitHub(t, githubwire.Config{Auth: githubwire.AuthConfig{FromMachine: "mac"}}, "示例 Mac", nil)
	h.connectors = connector.NewRegistry(nil)
	_ = h.addConnector(gh2)
	h.restoreGitHubSource(context.Background())
	if gh2.Source() != githubwire.SourceDevice {
		t.Fatalf("restored %s", gh2.Source())
	}
}

// Exercise the original connector slot through the manager, including the handback from an extension.
func TestGitHubAuthPostgres(t *testing.T) {
	ctx := t.Context()
	db := isolatedExtensionStore(t)
	h := newTestManager(t)
	h.store, h.opts.Store = db, db
	h.connectors = connector.NewRegistry(nil)
	const id = githubwire.ID
	const first, second = "synthetic-device-first", "synthetic-device-second"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer " + first:
			_, _ = w.Write([]byte(`{"login":"one"}`))
		case "Bearer " + second:
			_, _ = w.Write([]byte(`{"login":"two"}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(upstream.Close)
	h.cfg.GitHub = &githubwire.Config{APIRoot: upstream.URL, Auth: githubwire.AuthConfig{FromMachine: "box"}}
	m := newMachine(h, MachineConfig{ID: "box", Kind: "local"})
	h.byID["box"] = m
	const route = "/api/v1/connectors/github/auth"
	secret := h.secretsFor(id)
	save := func(token string) {
		t.Helper()
		if err := secret.Save(ctx, []byte(`{"client_id":"legacy","token":"`+token+`"}`)); err != nil {
			t.Fatal(err)
		}
		sealed, found, err := db.ConnectorSecret(ctx, id)
		if err != nil || !found || strings.Contains(sealed, token) {
			t.Fatal("expected sealed connector secret", err)
		}
	}
	save(first)
	if err := db.PutSetting(ctx, githubAuthKey, githubAuth{Source: "device"}); err != nil {
		t.Fatal(err)
	}
	factory := needsGitHubModule(t)
	c := h.newGitHubConnector(ctx, factory)
	if err := h.addConnector(c); err != nil {
		t.Fatal(err)
	}
	mux := h.routes()
	read := func(c githubwire.Connector, want string) {
		t.Helper()
		var user struct{ Login string }
		_, err := c.Get(ctx, "/user", &user)
		if user.Login != want || (err == nil) != (want != "") {
			t.Fatalf("account = %q, want %q (error=%t)", user.Login, want, err != nil)
		}
	}
	read(c, "one")
	save(second)
	c.(interface{ Reload() }).Reload()
	read(c, "two")
	if err := c.(connector.Login).Logout(ctx); err != nil {
		t.Fatal(err)
	}
	read(h.newGitHubConnector(ctx, factory), "")
	save(second)
	c.(interface{ Reload() }).Reload()
	read(c, "two")
	if code, _ := call(t, mux, "PUT", route, h.cfg.Token, `{"source":"machine","machine":"box"}`); code != 200 {
		t.Fatal(code)
	}
	if fresh := h.newGitHubConnector(ctx, factory); fresh.MachineID() != "box" {
		t.Fatal("lost the saved machine")
	}
	if code, _ := call(t, mux, "PUT", route, h.cfg.Token, `{"source":"device"}`); code != 200 {
		t.Fatal(code)
	}
	read(h.newGitHubConnector(ctx, factory), "")
	if code, _ := call(t, mux, "PUT", route, h.cfg.Token, `{"source":"device","token":"`+first+`"}`); code != 400 {
		t.Errorf("token in source settings returned %d", code)
	}
	var leaked bool
	if err := db.QueryRow(ctx, `SELECT EXISTS (
		SELECT FROM settings WHERE value::text LIKE $1
		UNION ALL SELECT FROM extension_storage_spaces WHERE state::text LIKE $1
		UNION ALL SELECT FROM plugins WHERE config::text LIKE $1
	)`, "%synthetic-device-%").Scan(&leaked); err != nil || leaked {
		t.Fatal("check for credentials in ordinary storage failed", err)
	}
}

func TestGitHubMachineGrantPostgres(t *testing.T) {
	ctx := t.Context()
	h := newTestManager(t)
	h.store = isolatedExtensionStore(t)
	h.connectors = connector.NewRegistry(nil)
	h.cfg.GitHub = &githubwire.Config{Auth: githubwire.AuthConfig{Host: "GitHub.Example.org", FromMachine: "box"}}
	devices := &mockTokenDevices{online: true, token: "synthetic-machine"}
	m := newMachine(h, MachineConfig{ID: "box", Kind: "local"})
	m.peer = devicesPeer{d: devices, id: "box"}
	m.online = true
	h.byID["box"] = m
	request := func(host string, allowed bool) {
		t.Helper()
		got, err := h.ghTokenFor(ctx, "box", host)
		if (err == nil) != allowed || allowed && got != devices.token || !allowed && got != "" {
			t.Errorf("machine access for %q should be %t", host, allowed)
		}
	}
	request("github.example.org", true)
	devices.token = "synthetic-rotated"
	request("github.example.org", true)
	request("github.com", false)
	// The device changes source just before its reply reaches the manager.
	m.peer = devicesPeer{d: revokingGitHubDevices{devices, h}, id: "box"}
	request("github.example.org", false)
	for _, choice := range []githubAuth{{Source: "machine", Machine: "other"}, {Source: "device"}} {
		if err := h.store.PutSetting(ctx, githubAuthKey, choice); err != nil {
			t.Fatal(err)
		}
		request("github.example.org", false)
	}
	// A late machine response cannot repopulate the public reader's cache either.
	h.cfg.GitHub.Auth.Host = ""
	choice := githubAuth{Source: "machine", Machine: "box"}
	if err := h.store.PutSetting(ctx, githubAuthKey, choice); err != nil {
		t.Fatal(err)
	}
	if tok, _, ok, err := h.githubExtToken(ctx, choice, false); err != nil || ok || tok != "" {
		t.Fatal("cached a machine reply after the user switched to device login", err)
	}
	if devices.requests != 4 {
		t.Fatalf("asked the computer %d times", devices.requests)
	}
	if err := h.secretsFor(githubwire.ID).Save(ctx, []byte(`{"host":"github.example.org","token":"synthetic-private"}`)); err != nil {
		t.Fatal(err)
	}
	if tok, _, ok, err := h.githubExtToken(ctx, githubAuth{Source: "device"}, false); err != nil || ok || tok != "" {
		t.Fatal("public API received a private host's grant", err)
	}
}

type revokingGitHubDevices struct {
	*mockTokenDevices
	manager *Manager
}

func (d revokingGitHubDevices) CallNode(ctx context.Context, id, method string, input json.RawMessage) (json.RawMessage, error) {
	out, err := d.mockTokenDevices.CallNode(ctx, id, method, input)
	if err != nil {
		return nil, err
	}
	return out, d.manager.store.PutSetting(ctx, githubAuthKey, githubAuth{Source: "device"})
}

// Restoring a retained business space must never restore the GitHub grant that
// was revoked while it was detached. Use the same public ID on both sides.
func TestGitHubRetainedSpacePostgres(t *testing.T) {
	ctx := t.Context()
	db := isolatedExtensionStore(t)
	h := newTestManager(t)
	h.store = db
	const id = githubwire.ID
	install := func(at time.Time) (extension.Record, extension.StorageScope) {
		t.Helper()
		row := extension.Record{ID: id, Source: extension.SourceInstalled, Origin: "market:example/github", MarketKey: "fixture-key", Version: "1.0.0",
			Manifest: json.RawMessage(`{}`), Enabled: true, NewInstallation: true, InstalledAt: at, UpdatedAt: at,
			Granted: extension.Permissions{Storage: &extension.StoragePermission{Keys: []string{"state"}}}}
		if err := db.PrepareExtensionReinstall(ctx, &row); err != nil {
			t.Fatal(err)
		}
		if err := db.PutExtension(ctx, row); err != nil {
			t.Fatal(err)
		}
		return row, extension.StorageScope{Plugin: row.StorageKey(), PublicID: id, InstalledAt: at, UpdatedAt: at, Run: "test", Start: true, Granted: row.Granted.Storage}
	}
	at := time.Now().UTC()
	row, scope := install(at)
	keep := func(data json.RawMessage, _ string) (json.RawMessage, any, bool, error) { return data, nil, false, nil }
	if _, err := db.ExtensionStorage(ctx, scope, json.RawMessage(`{"state":"saved"}`), keep); err != nil {
		t.Fatal(err)
	}
	secret := h.secretsFor(id)
	if err := secret.Save(ctx, []byte(`{"token":"synthetic-detached"}`)); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteExtensionRecordRetainingData(ctx, row, true); err != nil {
		t.Fatal(err)
	}
	c := h.newGitHubConnector(ctx, needsGitHubModule(t))
	if err := c.(connector.Login).Logout(ctx); err != nil {
		t.Fatal(err)
	}
	_, owner := install(at.Add(time.Second))
	owner.Owner = true
	spaces, err := db.RetainedExtensionStorage(ctx, owner)
	if err != nil || len(spaces) != 1 {
		t.Fatal("expected one retained space", err)
	}
	if err := db.RestoreExtensionStorage(ctx, owner, spaces[0].ID, "request", "fingerprint", json.RawMessage(`{}`), keep); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := db.QueryRow(ctx, `SELECT state->>'state' FROM extension_storage_spaces WHERE plugin=$1`, id).Scan(&state); err != nil || state != "saved" {
		t.Fatal("business state not restored", err)
	}
	if raw, err := secret.Load(ctx); err != nil || strings.Contains(string(raw), "token") {
		t.Fatal("restored revoked connector secret", err)
	}
	if tok, _, ok, err := h.githubExtToken(ctx, githubAuth{Source: "device"}, false); err != nil || ok || tok != "" {
		t.Fatal("restored access to a revoked credential", err)
	}
}
