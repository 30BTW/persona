//go:build !persona_without_task_workspace && !persona_without_lark && !persona_core_only

package all

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncrun"
	"github.com/nwverse/persona/server/extensions/lark/syncstore"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larksyncwire"
	"github.com/nwverse/persona/server/internal/modules/lark"
	"github.com/nwverse/persona/server/internal/modules/lark/larksync"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/secretkey"
)

// While the extension has the sync it cannot be uninstalled, with its data or without, nor while nobody can tell who
// has it: only its storage holds what the way back copies. Once the sync is back it can, and any other extension always
// can. The module's switch changes none of it: switched off, it cannot take the sync back either.
func TestTheExtensionStaysWhileItHasTheSync(t *testing.T) {
	for _, off := range []moduleswitch.Set{moduleswitch.Off(), moduleswitch.Off(lark.Module{}.Info().ID)} {
		t.Run(fmt.Sprintf("module on %v", botport.Available(off)), func(t *testing.T) { extensionStaysWithTheSync(t, off) })
	}
}

func extensionStaysWithTheSync(t *testing.T, modules moduleswitch.Set) {
	d, ctx := storageDB(t), t.Context()
	lease, err := d.AcquireManagerWriterLease(ctx, "lark-uninstall-test", 5*time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("writer lease: %v", err)
	}
	d.SetWriterLease(lease)
	dir, err := os.MkdirTemp("", "lu-") // short: sockets live under it
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	manager := extmgr.New(extmgr.Options{Dir: filepath.Join(dir, "home"), Store: d, Modules: modules, Lang: func() i18n.Lang { return i18n.En },
		Config: &extmgr.Config{Listen: ":18660", Token: "synthetic", PublicURL: "http://hub.example:18660"}, Logf: func(string, ...any) {}})
	run, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- manager.Run(run) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-manager.Started():
	case <-time.After(30 * time.Second):
		t.Fatal("the manager did not start")
	}
	lang := i18n.En
	do := func(method, path, body string) (int, string) {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		r.Header.Set(extwire.HeaderRole, "full")
		r.Header.Set(extwire.HeaderOwner, "1") // the master token on this machine, which may install a directory
		r.Header.Set(extwire.HeaderAdmin, "1")
		r.Header.Set("Accept-Language", string(lang))
		w := httptest.NewRecorder()
		manager.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	install := func(id string) {
		t.Helper()
		pkg := filepath.Join(dir, "pkg-"+id)
		records, _ := json.Marshal(syncstore.Collections)
		for name, body := range map[string]string{"bin/run": "#!/bin/sh\nexit 1\n", extension.ManifestFile: fmt.Sprintf(`{"manifest_version": 1, "id": %q,
			"name": "Example", "version": "1.0.0", "engines": {"extension_protocol": 1}, "runtime": {"command": {%q: "bin/run"}, "rpc": "stdio"},
			"permissions": {"storage": {"records": %s}}, "contributes": {"ui": [{"id": "page", "title": "Example", "placement": "extension_page"}]}}`, id, runtime.GOOS+"-"+runtime.GOARCH, records)} {
			path := filepath.Join(pkg, name)
			if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(body), 0o755)); err != nil {
				t.Fatal(err)
			}
		}
		code, out := do("POST", "/api/v1/extensions/-/preview", `{"source":"dir:`+pkg+`"}`)
		var pv struct {
			ID     string `json:"preview_id"`
			Digest string `json:"permissions_digest"`
		}
		if err := json.Unmarshal([]byte(out), &pv); code != http.StatusOK || err != nil {
			t.Fatalf("preview %s: %d %s", id, code, out)
		}
		if code, out := do("POST", "/api/v1/extensions/-/install", fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, pv.ID, pv.Digest)); code != http.StatusOK {
			t.Fatalf("install %s: %d %s", id, code, out)
		}
	}
	row := func(id string) (extension.Record, bool) {
		t.Helper()
		rows, err := d.Extensions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(rows, func(r extension.Record) bool { return r.ID == id })
		if i < 0 {
			return extension.Record{}, false
		}
		return rows[i], true
	}
	const successor = "lark"
	ways := map[string][2]string{
		"keep":        {"/api/v1/extensions/%s/-/?keep_data=1", ""},
		"drop":        {"/api/v1/extensions/%s/-/?keep_data=0", ""},
		"admin, keep": {"/api/v1/admin/extensions/%s", `{"keep_data":true}`},
		"admin, drop": {"/api/v1/admin/extensions/%s", `{"keep_data":false}`},
	}
	uninstall := func(id, way string) (int, string) {
		t.Helper()
		return do("DELETE", fmt.Sprintf(ways[way][0], id), ways[way][1])
	}

	// The built-in has the sync: the extension may go either way.
	for _, way := range []string{"keep", "drop"} {
		install(successor)
		if code, out := uninstall(successor, way); code != http.StatusOK {
			t.Fatalf("%s beside the built-in: %d %s", way, code, out)
		}
	}

	install(successor)
	rec, _ := row(successor)
	next, err := (&extensionRecords{d, extension.StorageScope{Plugin: rec.StorageKey(), PublicID: rec.ID, InstalledAt: rec.InstalledAt,
		UpdatedAt: rec.UpdatedAt, Granted: rec.Granted.Storage}}).restart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h := &switchHost{d: d, box: secretkey.New(filepath.Join(t.TempDir(), "key")), next: next}
	svc := larksync.NewService(h)
	if err := (tables{d, "b"}).Commit(ctx, map[string]string{"drive": "1"},
		[]syncread.IndexRecord{{Key: "feishu_msg:om_1", Kind: "message", Revision: 1, Sources: []syncread.SourceRef{{Channel: "larksync", Binding: "b", Entry: "chat", SeenAt: time.Unix(5, 0).UTC()}}}},
		[]syncrun.Row{{Kind: syncrun.Doc, CanonicalKey: "k", Payload: syncrun.RowPayload(`{"n":1}`)}}); err != nil {
		t.Fatal(err)
	}
	if err := svc.HandOver(ctx); err != nil {
		t.Fatal(err)
	}
	holds := func() string {
		t.Helper()
		var sum syncstore.Digest
		if err := syncstore.New(h.next, time.Now).Read(ctx, &sum); err != nil {
			t.Fatal(err)
		}
		return sum.String()
	}
	had := holds()
	stays := func(key string) {
		t.Helper()
		for way := range ways {
			lang = map[string]i18n.Lang{"keep": i18n.En, "drop": i18n.ZhHans, "admin, keep": i18n.Ja, "admin, drop": i18n.En}[way]
			says := i18n.T(lang, "hub-extension_uninstall."+key, i18n.Args{"id": successor})
			code, out := uninstall(successor, way)
			if code < 400 || !strings.Contains(out, says) {
				t.Fatalf("%s: %d %s, want a refusal that says %q", way, code, out, says)
			}
			if now, ok := row(successor); !ok || !now.UpdatedAt.Equal(rec.UpdatedAt) || !now.Enabled || holds() != had {
				t.Fatalf("%s: the refusal changed the extension or its data", way)
			}
		}
	}
	stays("hand_back_first")

	// Another extension goes at any time, also while the owner cannot be read.
	conn, err := pgx.Connect(ctx, os.Getenv(dbtest.Env))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	hide := func(from, to string) {
		t.Helper()
		if _, err := conn.Exec(context.Background(), "ALTER TABLE "+from+" RENAME TO "+to); err != nil {
			t.Fatal(err)
		}
	}
	install("example")
	hide("capability_owners", "capability_owners_hidden")
	func() {
		defer hide("capability_owners_hidden", "capability_owners")
		stays("owner_unknown")
		if code, out := uninstall("example", "drop"); code != http.StatusOK {
			t.Fatalf("another extension: %d %s", code, out)
		}
	}()

	if err := svc.TakeBack(ctx); err != nil {
		t.Fatal(err)
	}
	var tablesHold syncstore.Digest
	var last int64
	if err := d.ReadLarkSync(ctx, hubSaved{&tablesHold, &last}); err != nil || tablesHold.String() != had {
		t.Fatalf("back are %s, the extension had %s: %v", tablesHold.String(), had, err)
	}
	if held, err := d.LarkSyncTenure(ctx); err != nil || held.Owner != larksyncwire.OwnerBuiltin {
		t.Fatalf("%+v %v", held, err)
	}
	if code, out := uninstall(successor, "drop"); code != http.StatusOK {
		t.Fatalf("after the way back: %d %s", code, out)
	}
	if _, ok := row(successor); ok {
		t.Fatal("still installed")
	}
}
