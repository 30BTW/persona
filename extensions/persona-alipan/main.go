// Command persona-alipan is the connector extension that wraps a user-installed
// aliyunpan CLI (github.com/tickstep/aliyunpan, Apache-2.0). The binary is never
// bundled: the extension execs it with an ALIYUNPAN_CONFIG_DIR inside the
// extension data directory so login tokens stay isolated and mode 0700/0600.
package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed persona-extension.json
var authorManifest []byte

// packagedManifest strips source-only fields before serving the protocol.
// Mirrors the persona-adb extension's local helper to keep this module on the
// same Go toolchain as the copied SDK.
func packagedManifest(raw []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		panic("invalid embedded manifest")
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			panic(fmt.Errorf("invalid manifest key: %w", err))
		}
		key := keyTok.(string)
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			panic(fmt.Errorf("invalid manifest value %s: %w", key, err))
		}
		fields[key] = val
	}
	if _, err := dec.Token(); err != nil {
		panic(fmt.Errorf("invalid manifest end: %w", err))
	}
	delete(fields, "tags")
	delete(fields, "replaces")
	delete(fields, "icon")
	out, err := json.Marshal(fields)
	if err != nil {
		panic(err)
	}
	return out
}

var manifest = packagedManifest(authorManifest)

var about = func() struct {
	ID      string `json:"id"`
	Version string `json:"version"`
} {
	var a struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(manifest, &a); err != nil {
		panic(err)
	}
	return a
}()

// hubConfig is the manifest configuration subset.
type hubConfig struct {
	RequireConfirmation *bool `json:"require_confirmation"`
}

func (c hubConfig) confirmationRequired() bool {
	return c.RequireConfirmation == nil || *c.RequireConfirmation
}

// app holds the hub-side runtime state.
type app struct {
	mu        sync.RWMutex
	epoch     atomic.Uint64
	cfg       hubConfig
	hub       *ext.Hub
	dataDir   string
	audit     *auditLog
	login     *officialLoginSession
	web       *webClient
	open      *openClient
	openLogin *openAuthSession
	openCreds openCredentials

	// now is indirected for tests.
	now func() time.Time
}

// runtime is an immutable-by-generation snapshot of the credential-bearing
// collaborators. It is read under the app lock so a request never observes a
// field while Init replaces it.
type runtime struct {
	cfg       hubConfig
	hub       *ext.Hub
	dataDir   string
	audit     *auditLog
	login     *officialLoginSession
	web       *webClient
	open      *openClient
	openLogin *openAuthSession
	openCreds openCredentials
	gen       uint64
}

func (a *app) snapshot() runtime {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return runtime{
		cfg:       a.cfg,
		hub:       a.hub,
		dataDir:   a.dataDir,
		audit:     a.audit,
		login:     a.login,
		web:       a.web,
		open:      a.open,
		openLogin: a.openLogin,
		openCreds: a.openCreds,
		gen:       a.epoch.Load(),
	}
}

// install atomically replaces the runtime and returns the previous snapshot so
// its idle connections can be closed outside the lock.
func (a *app) install(next runtime) runtime {
	a.mu.Lock()
	old := runtime{
		cfg:       a.cfg,
		hub:       a.hub,
		dataDir:   a.dataDir,
		audit:     a.audit,
		login:     a.login,
		web:       a.web,
		open:      a.open,
		openLogin: a.openLogin,
		openCreds: a.openCreds,
		gen:       a.epoch.Load(),
	}
	a.cfg = next.cfg
	a.hub = next.hub
	a.dataDir = next.dataDir
	a.audit = next.audit
	a.login = next.login
	a.web = next.web
	a.open = next.open
	a.openLogin = next.openLogin
	a.openCreds = next.openCreds
	a.mu.Unlock()
	return old
}

// closeIdle releases pooled connections of a replaced generation. It must run
// outside a.mu.
func closeIdle(rt runtime) {
	if rt.web != nil {
		rt.web.closeIdle()
	}
	if rt.open != nil {
		rt.open.closeIdle()
	}
	if rt.login != nil {
		rt.login.closeIdle()
	}
}

func newApp() *app {
	return &app{now: time.Now}
}

// init rebuilds every credential-bearing collaborator for the hub. A rejected
// configuration or missing parameters install an empty runtime and close the
// previous clients so stale credentials/paths are never reused.
func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil || in == nil {
		return nil, errors.New("initialize parameters are missing")
	}
	now := a.now
	if now == nil {
		now = time.Now
	}
	cfg, err := decodeHubConfig(in.InitializeParams.Config)
	if err != nil {
		gen := a.epoch.Add(1)
		old := a.install(runtime{gen: gen})
		closeIdle(old)
		return nil, err
	}
	gen := a.epoch.Add(1)
	dataDir := in.Info().DataDir
	audit := newAuditLog(dataDir)
	store := &tokenStore{path: filepath.Join(dataDir, "official-token.json")}
	login := newOfficialLoginSession(dataDir, now, &a.epoch, gen)
	web := newWebClient(store)
	openCreds := openCredentials{
		AppID:     strings.TrimSpace(in.Secrets["alipan_app_id"]),
		AppSecret: strings.TrimSpace(in.Secrets["alipan_app_secret"]),
	}
	open := newOpenClient(openCreds, store)
	openLogin := newOpenAuthSession(open, dataDir, now, &a.epoch, gen)
	old := a.install(runtime{
		cfg:       cfg,
		hub:       hub,
		dataDir:   dataDir,
		audit:     audit,
		login:     login,
		web:       web,
		open:      open,
		openLogin: openLogin,
		openCreds: openCreds,
		gen:       gen,
	})
	closeIdle(old)
	return nil, nil
}

func main() {
	a := newApp()
	ext.Main(ext.Program{
		ID:       about.ID,
		Version:  about.Version,
		Manifest: manifest,
		Init:     a.init,
		Namespaces: map[string]ext.Handler{
			"connector": func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				return a.handleConnector(ctx, method, params)
			},
		},
	})
}

// dataPath joins a path under the extension data directory. It falls back to a
// temp directory when the hub did not provide one (unit tests / standalone).
func (a *app) dataPath(elem ...string) string {
	a.mu.RLock()
	dir := a.dataDir
	a.mu.RUnlock()
	if dir == "" {
		dir = os.TempDir() + "/persona-alipan"
	}
	return joinPath(append([]string{dir}, elem...)...)
}
