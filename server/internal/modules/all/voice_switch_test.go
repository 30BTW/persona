//go:build !persona_without_voice && !persona_core_only

package all

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/update"
)

// The install guard holds the market lock. No model discovery through
// the manager is safe here, even for a disabled voice program.
type switchModelHost struct {
	models.Host
	d *db.DB
	t *testing.T
}

func (h switchModelHost) Store() platform.Store        { return h.d }
func (switchModelHost) Lang(context.Context) i18n.Lang { return i18n.En }
func (h switchModelHost) AppCall(context.Context, string, string, any, any) error {
	h.t.Error("model resolution called back into the extension manager")
	return fmt.Errorf("unexpected provider discovery")
}

// Exercise the web routes with the real market executable, a locally signed
// catalog and an isolated Postgres database. No call is placed.
func TestVoiceAuthorizedSwitchPostgres(t *testing.T) {
	ctx := t.Context()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires PostgreSQL")
	}
	template, err := retiredTemplateDB()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(err)
	u, err := dbtest.Copy(ctx, base, template)
	must(err)
	if !dbtest.IsScratch(u) {
		t.Fatal("fault injection needs an isolated database")
	}
	defer func() { must(dbtest.Return(dbtest.ForTest(context.Background(), t.Name()), base, u)) }()
	d, err := db.Open(ctx, u, db.ManagerSet)
	must(err)
	defer d.Close()
	lease, err := d.AcquireManagerWriterLease(ctx, "voice-switch-test", 15*time.Minute)
	must(err)
	d.SetWriterLease(lease)
	defer d.SetWriterLease(nil)
	sql, err := pgx.Connect(ctx, u)
	must(err)
	defer sql.Close(context.Background())
	home, err := os.MkdirTemp("/tmp", "voice-switch-")
	must(err)
	defer os.RemoveAll(home)
	src := "../../../../extensions/voice"
	raw, err := os.ReadFile(filepath.Join(src, extension.ManifestFile))
	must(err)
	m, err := extension.Parse(raw)
	must(err)
	executable := filepath.Join(home, "package")
	build := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-o", executable, ".")
	build.Dir = src
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building market package: %v %s", err, out)
	}
	icon, err := os.ReadFile(filepath.Join(src, "assets", "icon.png"))
	must(err)
	bin := "bin/voice-" + runtime.GOOS + "-" + runtime.GOARCH
	packages := http.NewServeMux()
	files := httptest.NewTLSServer(packages)
	defer files.Close()
	cfg := &extmgr.Config{Token: "test", Listen: ":18660"}
	cfg.ExtensionMarket.CAFile = filepath.Join(home, "ca.pem")
	must(os.WriteFile(cfg.ExtensionMarket.CAFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: files.Certificate().Raw}), 0600))
	public, private, err := ed25519.GenerateKey(rand.Reader)
	must(err)
	original := extension.Official
	defer func() { extension.Official = original }()
	extension.Official = extension.OfficialMarket{Spec: "github:example/plugins", SigningKey: extension.FormatSigningKey(public)}
	publish := func(raw []byte) {
		t.Helper()
		pkg := tarball(t, map[string]string{extension.ManifestFile: string(raw), "assets/icon.png": string(icon), bin: fmt.Sprintf("#!/bin/sh\nexec %q \"$@\"\n", executable)})

		sum := sha256.Sum256(pkg)
		path := "/" + hex.EncodeToString(sum[:]) + ".tar.gz"
		packages.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(pkg) })
		index, err := json.Marshal(extension.MarketIndex{MarketVersion: 1, Name: "Official", Extensions: []extension.MarketEntry{{Manifest: raw, Packages: []extension.MarketPackage{{URL: files.URL + path, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(pkg))}}}}})
		must(err)
		signed, err := extension.SignCatalog(index, private)
		must(err)
		now := time.Now()
		must(d.PutExtensionMarket(ctx, extension.MarketRecord{ID: "official", Spec: extension.Official.Spec, Index: signed, FetchedAt: &now, SigningKey: extension.Official.SigningKey}))

	}
	var legacy map[string]any
	must(json.Unmarshal(raw, &legacy))
	fields := legacy["configuration"].(map[string]any)["properties"].(map[string]any)
	delete(fields, "chat_extra")
	delete(fields, "chat_headers")
	legacy["version"] = "1.5.1"
	legacy["engines"].(map[string]any)["persona"] = ">=202612191956"
	before, err := json.Marshal(legacy)
	must(err)
	publish(before)
	must(d.PutSetting(ctx, "extension_sandbox", map[string]any{"seeded": true, "on": map[string]bool{m.ID: false}}))
	gateway := json.RawMessage(`{"manifest_version":1,"id":"quota-relay","name":"Relay","version":"1.0.0","engines":{"extension_protocol":1},"runtime":{"command":"bin/relay"},"contributes":{"quota":[{"id":"relay","name":"Relay"}]},"configuration":{"type":"object","properties":{"gateway_url":{"type":"string","format":"uri"},"key_kind":{"type":"string"}}},"permissions":{"network":["config:gateway_url"],"launcher_keys":true},"secrets":[{"name":"gateway_key","title":"Key"}]}`)
	gw := retiredMarketRow("quota-relay", gateway)
	source, err := extension.Parse(gateway)
	must(err)
	gw.Granted, gw.GrantedDigest = source.Permissions, extension.Digest(source)
	gw.Config = json.RawMessage(`{"gateway_url":"https://gateway.example.com","key_kind":"api"}`)
	for _, id := range []string{"quota-relay", "a-relay"} {
		row := gw
		row.ID, row.Origin = id, "market:example/"+id
		row.Manifest = []byte(strings.ReplaceAll(string(gateway), "quota-relay", id))
		dir := filepath.Join(home, "extensions", "installed", id, row.Version)
		must(os.MkdirAll(dir, 0700))
		must(os.WriteFile(filepath.Join(dir, extension.ManifestFile), row.Manifest, 0600))
		must(d.PutExtension(ctx, row))
	}
	const key = "voice-form-fixture"
	const origin = "only-the-relay-gets-this-fixture"
	var mu sync.Mutex
	var logs strings.Builder
	logf := func(format string, args ...any) { mu.Lock(); defer mu.Unlock(); fmt.Fprintf(&logs, format, args...) }
	resolver := models.New(switchModelHost{d: d, t: t})
	assistant := func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		if method != assistantwire.MethodModelsUsable {
			return nil, fmt.Errorf("unexpected method %s", method)
		}
		out, _, err := resolver.ModelsRequest(ctx, method, params)
		if err != nil {
			return nil, err
		}
		if out.(assistantwire.ModelsUsableResult).Usable {
			t.Error("plugin model became an API provider")
		}
		return json.Marshal(out)
	}
	var manager *extmgr.Manager
	stop := func() {}
	defer func() { stop() }()
	restart := func() {
		stop()
		manager = extmgr.New(extmgr.Options{Dir: home, Store: d, Assistant: assistant, Config: cfg, Modules: answerModules(), Build: update.Build{Number: 209901010000}, Lang: func() i18n.Lang { return i18n.En }, Logf: logf})
		run, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- manager.Run(run) }()
		stop = func() { cancel(); <-done }
		select {
		case <-manager.Started():
		case <-time.After(20 * time.Second):
			t.Fatal("start timed out")
		}
	}
	restart()
	check := func(raw string) {
		t.Helper()
		if strings.Contains(raw, key) || strings.Contains(raw, origin) {
			t.Fatal("credential escaped into a response, log, audit, operation or preview")
		}
	}
	send := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/extensions/"+path, strings.NewReader(body))
		req.Header.Set(extwire.HeaderRole, "full")
		req.Header.Set(extwire.HeaderDevice, "browser")
		req.Header.Set("Accept-Language", "en")
		w := httptest.NewRecorder()
		manager.ServeHTTP(w, req)
		check(w.Body.String())
		return w
	}
	call := func(method, path, body string, want int) map[string]any {
		t.Helper()
		w := send(method, path, body)
		if w.Code != want {
			t.Fatalf("%s %s: got %d want %d %.400s", method, path, w.Code, want, w.Body.String())
		}
		var out map[string]any
		if want != http.StatusNoContent {
			must(json.Unmarshal(w.Body.Bytes(), &out))
		}
		return out
	}
	sourceKey := func(id, value string) {
		if value == "" {
			call("DELETE", id+"/-/secrets/gateway_key", "", 200)
			return
		}
		call("PUT", id+"/-/secrets/gateway_key", fmt.Sprintf(`{"value":%q}`, value), 200)
	}
	sourceKey("quota-relay", origin)
	path := m.ID + "/-/"
	call("PUT", path+"enabled", `{"enabled":true}`, 200)
	const fixed = `{"url":"https://chat.example.com/team/v1","dialect":"pipeline","models":["custom-chat"],"default_model":"custom-chat","chat_headers":"{\"x-opencode-session\":\"example\"}","chat_extra":"{\"reasoning_effort\":\"none\"}","stt_url":"https://api.deepseek.com/v1/tools/asr","stt_format":"deepseek","tts_url":"https://api.deepseek.com/v1/tools/tts","tts_format":"deepseek","tts_default_voice":"tide"}`
	save := func(raw string) { call("PUT", path+"config", `{"config":`+raw+`}`, 200) }
	request := fmt.Sprintf(`{"market":"official","extension":%q}`, m.ID)
	if got := call("POST", "-/catalog/preview", request, 400); !strings.Contains(fmt.Sprint(got), "test call") {
		t.Fatalf("missing setup guidance: %v", got)
	}
	save(fixed)
	for _, name := range []string{"key", "stt_key", "tts_key"} {
		call("PUT", path+"secrets/"+name, fmt.Sprintf(`{"value":%q}`, key+name), 200)
	}
	sealed, err := d.ExtensionSecrets(ctx, m.ID)
	must(err)
	preview := func() map[string]any {
		t.Helper()
		pv := call("POST", "-/catalog/preview", request, 200)
		if pv["upgrade"] != true || !strings.Contains(fmt.Sprint(pv["warnings"]), "Relay") {
			t.Fatalf("missing source notice: %v", pv["warnings"])
		}
		return pv
	}
	consent := func(pv map[string]any) string {
		return fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, pv["preview_id"], pv["permissions_digest"])
	}
	scan := func() {
		t.Helper()
		ops, _ := call("GET", "-/operations", "", 200)["operations"].([]any)
		for _, item := range ops {
			op := item.(map[string]any)
			call("GET", "-/operations/"+op["id"].(string), "", 200)
		}
		audit, err := d.ExtensionAudits(ctx, m.ID, 100)
		must(err)
		b, _ := json.Marshal(audit)
		check(string(b))
		mu.Lock()
		defer mu.Unlock()
		check(logs.String())
	}
	owner := func(market bool) {
		t.Helper()
		rows, err := d.Extensions(ctx)
		must(err)
		keys, err := d.ExtensionSecrets(ctx, m.ID)
		must(err)
		owners := 0
		for _, row := range rows {
			if row.ID != m.ID {
				continue
			}
			owners++
			check(string(row.Config))
			if !row.Enabled || market != row.VerifiedBuiltinPredecessor() || !market && row.Source != extension.SourceBuiltin {
				t.Fatal("wrong voice owner")
			}
			var got, want map[string]any
			must(json.Unmarshal(row.Config, &got))
			must(json.Unmarshal([]byte(fixed), &want))
			if got["chat_headers"] != want["chat_headers"] || got["chat_extra"] != want["chat_extra"] || !maps.Equal(keys, sealed) || len(keys) != 3 {
				t.Fatal("chat options or sealed rows changed")
			}
			if market {
				for list, id := range map[string]string{"services": "key", "stt_services": "stt_key", "tts_services": "tts_key"} {
					entries, _ := got[list].([]any)
					if len(entries) != 1 || entries[0].(map[string]any)["_id"] != id {
						t.Fatalf("wrong %s mapping", list)
					}
				}
				if got["services"].([]any)[0].(map[string]any)["url"] != want["url"] {
					t.Fatal("wrong chat destination")
				}
			} else if got["url"] != want["url"] || got["services"] != nil {
				t.Fatal("form was not restored")
			}
		}
		if owners != 1 {
			t.Fatalf("voice owners = %d", owners)
		}
		scan()
	}
	checkHeaders := func(t *testing.T) {
		for _, text := range []string{"Authorization: Bearer invalid-example", `{"X-Trace":"invalid-example",}`, "null", "[]", `"invalid-example"`} {
			body, _ := json.Marshal(map[string]any{"config": map[string]string{"chat_headers": text}})
			out := send("PUT", path+"config", string(body))
			var problem struct{ Field string }
			if out.Code != 400 || json.Unmarshal(out.Body.Bytes(), &problem) != nil || problem.Field != "chat_headers" || strings.Contains(out.Body.String(), "invalid-example") {
				t.Errorf("invalid headers accepted, echoed or missing the field error: %d", out.Code)
			}
		}
		for _, name := range []string{"Authorization", "Proxy-Authorization", "Cookie", "X-Api-Key", "ACCESS-TOKEN", "X-Secret", "X-Auth-User"} {
			headers, _ := json.Marshal(map[string]string{name: "example"})
			body, _ := json.Marshal(map[string]any{"config": map[string]string{"chat_headers": string(headers)}})
			out := send("PUT", path+"config", string(body))
			if out.Code != 400 || !strings.Contains(out.Body.String(), "secret field") {
				t.Errorf("credential header %s: %d", name, out.Code)
			}
		}
		rows, err := d.Extensions(ctx)
		must(err)
		for _, row := range rows {
			if row.ID != m.ID {
				continue
			}
			var cfg map[string]any
			must(json.Unmarshal(row.Config, &cfg))
			for _, text := range []any{"", "  \t", "{}", `{"X-Trace":"example"}`, cfg["chat_headers"]} {
				cfg["chat_headers"] = text
				raw, err := json.Marshal(cfg)
				must(err)
				save(string(raw))
			}
		}
	}
	// Already filled advanced options require a package that declares both.
	if got := call("POST", "-/catalog/preview", request, 400); !strings.Contains(fmt.Sprint(got), "newer package") {
		t.Fatalf("old package: %v", got)
	}
	owner(false)
	var plain map[string]any
	must(json.Unmarshal([]byte(fixed), &plain))
	delete(plain, "chat_headers")
	delete(plain, "chat_extra")
	withoutOptions, err := json.Marshal(plain)
	must(err)
	save(string(withoutOptions))
	preview() // A hub with the save check can still offer 1.5.1 without either new field.
	save(fixed)
	publish(raw)
	restart()
	// Loading an invalid saved manifest disables the runtime. It does not
	// establish that the owner switched the service off.
	t.Run("failed source load", func(t *testing.T) {
		row := retiredMarketRow("volc", []byte(`{"id":"other"}`))
		row.Source, row.Origin = extension.SourceBuiltin, ""
		must(d.PutExtension(ctx, row))
		restart()
		out := send("POST", "-/catalog/preview", request)
		if out.Code != 400 || !strings.Contains(out.Body.String(), "verify the services") {
			t.Errorf("broken source treated as disabled: %d", out.Code)
		}
		_, err := sql.Exec(ctx, "DELETE FROM plugins WHERE id='volc'")
		must(err)
		restart()
	})
	t.Run("unrelated quota", func(t *testing.T) {
		const id = "quota-only"
		manifest := strings.ReplaceAll(string(gateway), "quota-relay", id)
		manifest = strings.Replace(manifest, `,"secrets":[{"name":"gateway_key","title":"Key"}]`, "", 1)
		row := retiredMarketRow(id, []byte(manifest))
		parsed, err := extension.Parse(row.Manifest)
		must(err)
		row.Granted, row.GrantedDigest = parsed.Permissions, extension.Digest(parsed)
		row.Config = []byte(`{"gateway_url":42}`)
		dir := filepath.Join(home, "extensions", "installed", id, row.Version)
		must(os.MkdirAll(dir, 0700))
		must(os.WriteFile(filepath.Join(dir, extension.ManifestFile), row.Manifest, 0600))
		must(d.PutExtension(ctx, row))
		sourceKey("quota-relay", "")
		restart()
		if out := send("POST", "-/catalog/preview", request); out.Code != 200 {
			t.Errorf("quota without gateway_key blocked the form: %d", out.Code)
		}
		_, err = sql.Exec(ctx, "DELETE FROM plugins WHERE id=$1", id)
		must(err)
		restart()
		sourceKey("quota-relay", origin)
	})
	t.Run("disabled incompatible quota", func(t *testing.T) {
		_, err := sql.Exec(ctx, `UPDATE plugins SET enabled=false,manifest=jsonb_set(manifest::jsonb,'{engines,persona}','">=209912310000"') WHERE id='a-relay'`)
		must(err)
		restart()
		if out := send("POST", "-/catalog/preview", request); out.Code != 200 {
			t.Errorf("disabled source blocked preview: %d", out.Code)
		}
		_, err = sql.Exec(ctx, `UPDATE plugins SET enabled=true,manifest=$1 WHERE id='a-relay'`, strings.ReplaceAll(string(gateway), "quota-relay", "a-relay"))
		must(err)
		restart()
	})
	purpose := "plugin." + m.ID
	setChoice := func(model string) {
		must(d.PutSetting(ctx, models.ModelRecordKey(purpose), models.ModelRecord{Binding: assistantwire.ModelBinding{Provider: purpose, Model: model}}))
	}
	preview() // no saved model
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("selected model enabled=%t", enabled), func(t *testing.T) {
			call("PUT", path+"enabled", fmt.Sprintf(`{"enabled":%t}`, enabled), 200)
			setChoice("custom/custom-chat")
			pv := preview()
			setChoice("gateway/chat")
			if out := send("POST", path+"upgrade", consent(pv)); out.Code != 400 || !strings.Contains(out.Body.String(), "Model settings") {
				t.Fatalf("commit missed a changed choice: %d", out.Code)
			}
			for _, model := range []string{"gateway/chat", "legacy", "retired/chat"} {
				setChoice(model)
				if out := send("POST", "-/catalog/preview", request); out.Code != 400 || !strings.Contains(out.Body.String(), "Model settings") {
					t.Errorf("lost model %s offered: %d", model, out.Code)
				}
			}
			setChoice("custom/custom-chat")
			preview()
		})
	}
	t.Run("unreadable selection", func(t *testing.T) {
		must(d.PutSetting(ctx, models.ModelRecordKey(purpose), map[string]int{"binding": 1}))
		if out := send("POST", "-/catalog/preview", request); out.Code != 400 || !strings.Contains(out.Body.String(), "verify the services") {
			t.Errorf("unreadable model treated as empty: %d", out.Code)
		}
		sourceKey("quota-relay", "")
		call("POST", "-/catalog/preview", request, 200)
		sourceKey("quota-relay", origin)
		setChoice("")
		preview()
	})
	pv := preview()
	call("DELETE", "-/operations/"+pv["operation_id"].(string), "", http.StatusNoContent)
	call("POST", path+"upgrade", consent(pv), http.StatusForbidden)
	owner(false)
	pv = preview()
	restart()
	call("POST", path+"upgrade", consent(pv), http.StatusForbidden)
	owner(false)

	t.Run("built-in header names", checkHeaders)
	owner(false)
	// The new gateway sorts first. The old gateway and its epoch did not change.
	pv = preview()
	sourceKey("a-relay", origin+"-other")
	call("POST", path+"upgrade", consent(pv), 400)
	owner(false)
	pv = preview()
	if strings.Count(fmt.Sprint(pv["warnings"]), "Relay") != 2 {
		t.Fatal("incomplete gateway list")
	}
	sourceKey("a-relay", "")
	call("POST", path+"upgrade", consent(pv), 400)
	pv = preview()
	save(strings.Replace(fixed, "team", "other", 1))
	call("POST", path+"upgrade", consent(pv), 400)
	save(fixed)
	pv = preview()
	sourceKey("quota-relay", origin+"-new")
	call("POST", path+"upgrade", consent(pv), 400)
	pv = preview()
	sourceKey("quota-relay", "")
	call("POST", path+"upgrade", consent(pv), 400)
	pv = call("POST", "-/catalog/preview", request, 200)
	sourceKey("quota-relay", origin)
	call("POST", path+"upgrade", consent(pv), 400)
	owner(false)
	setSourceConfig := func(raw string) {
		_, err := sql.Exec(ctx, `UPDATE plugins SET config=$1::jsonb WHERE id='quota-relay'`, raw)
		must(err)
		restart()
	}
	setSourceConfig(`{"gateway_url":42,"key_kind":"api"}`)
	if out := call("POST", "-/catalog/preview", request, 400); !strings.Contains(fmt.Sprint(out), "verify the services") {
		t.Fatal("ignored unreadable gateway")
	}
	owner(false)
	setSourceConfig(string(gw.Config))
	for _, id := range []string{"a-relay", "quota-relay"} {
		name := filepath.Join(home, "extensions", "installed", id, gw.Version, extension.ManifestFile)
		must(os.Rename(name, name+".held"))
		restart()
		call("POST", "-/catalog/preview", request, 400)
		must(os.Rename(name+".held", name))
	}
	restart()
	// The two installations must survive faults before the database commits.
	for _, timing := range []string{"BEFORE", "AFTER"} {
		constraint, deferred := "", ""
		if timing == "AFTER" {
			constraint = "CONSTRAINT "
			deferred = "DEFERRABLE INITIALLY DEFERRED"
		}
		_, err = sql.Exec(ctx, fmt.Sprintf(`CREATE FUNCTION fail_switch() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'interrupted'; END $$;
  CREATE %sTRIGGER fail_switch %s UPDATE ON plugins %s FOR EACH ROW WHEN (NEW.id='voice') EXECUTE FUNCTION fail_switch()`, constraint, timing, deferred))
		must(err)
		pv = preview()
		call("POST", path+"upgrade", consent(pv), 400)
		_, err = sql.Exec(ctx, "DROP TRIGGER fail_switch ON plugins; DROP FUNCTION fail_switch()")
		must(err)
		restart()
		owner(false)
	}
	_, err = sql.Exec(ctx, "ALTER TABLE plugin_secrets RENAME TO unavailable_secrets")
	must(err)
	call("POST", "-/catalog/preview", request, 400)
	_, err = sql.Exec(ctx, "ALTER TABLE unavailable_secrets RENAME TO plugin_secrets")
	must(err)
	owner(false)
	// Each trace starts and ends with the same owner. Exercise actual
	// preview and upgrade operations, including stale source sets and failed
	// reads. A successful switch requires a new confirmation after any edit.
	var switches, rollbacks, reviews int
	rapid.Check(t, func(rt *rapid.T) {
		actions := rapid.SliceOfN(rapid.SampledFrom([]string{"add", "revoke", "edit", "cancel", "restart", "rotate", "unknown", "digest"}), 1, 3).Draw(rt, "before confirmation")
		for _, action := range actions {
			pv := preview()
			body := consent(pv)
			status := 400
			switch action {
			case "add":
				sourceKey("a-relay", origin+"-other")
			case "revoke":
				sourceKey("quota-relay", "")
			case "edit":
				save(strings.Replace(fixed, "team", "edit", 1))
			case "cancel":
				call("DELETE", "-/operations/"+pv["operation_id"].(string), "", 204)
				status = 403
			case "restart":
				restart()
				status = 403
			case "rotate":
				sourceKey("quota-relay", origin+"-changed")
			case "unknown":
				_, err = sql.Exec(ctx, "ALTER TABLE plugin_secrets RENAME TO hidden_keys")
				must(err)
			case "digest":
				body = strings.Replace(body, pv["permissions_digest"].(string), "wrong", 1)
			}
			call("POST", path+"upgrade", body, status)
			switch action {
			case "add":
				sourceKey("a-relay", "")
			case "revoke", "rotate":
				sourceKey("quota-relay", origin)
			case "edit":
				save(fixed)
			case "unknown":
				_, err = sql.Exec(ctx, "ALTER TABLE hidden_keys RENAME TO plugin_secrets")
				must(err)
			}
			owner(false)
			reviews++
		}
		pv := preview()
		call("POST", path+"upgrade", consent(pv), 200)
		switches++
		if rapid.Bool().Draw(rt, "restart after commit") {
			restart()
		}
		owner(true)
		call("POST", path+"rollback", "{}", 200)
		rollbacks++
		owner(false)
	})
	t.Logf("switches=%d rollbacks=%d renewed confirmations=%d", switches, rollbacks, reviews)
	if switches == 0 || rollbacks == 0 || reviews == 0 {
		t.Fatal("incomplete transition coverage")
	}
	originalSource, err := d.ExtensionSecrets(ctx, "quota-relay")
	must(err)
	pv = preview()
	call("POST", path+"upgrade", consent(pv), 200)
	owner(true)
	restart()
	owner(true)
	t.Run("package header names", checkHeaders)
	owner(true)
	// The previous package is the first rollback target. Its own
	// predecessor remains the built-in even after two further updates.
	// The two published releases must stay above the manifest under test.
	for _, version := range []string{"1.6.3", "1.6.4"} {
		publish([]byte(strings.Replace(string(raw), m.Version, version, 1)))
		restart()
		pv := call("POST", "-/catalog/preview", request, 200)
		call("POST", path+"upgrade", consent(pv), 200)
		owner(true)
	}
	restart()
	call("POST", path+"rollback", "{}", 200)
	owner(true)
	call("PUT", path+"secrets/key", fmt.Sprintf(`{"value":%q}`, key+"-rotated"), 200)
	next, err := d.ExtensionSecrets(ctx, m.ID)
	must(err)
	if next["key"] == sealed["key"] {
		t.Fatal("key rotation was lost")
	}
	sealed["key"] = next["key"]
	call("POST", path+"rollback", "{}", 200)
	restart()
	owner(false)
	after, err := d.ExtensionSecrets(ctx, "quota-relay")
	must(err)
	if !maps.Equal(originalSource, after) {
		t.Fatal("source changed during handoff")
	}
	preview()
}
