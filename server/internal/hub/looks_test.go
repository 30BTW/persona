package hub

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/personas"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

func exampleLooksDir(t *testing.T) string {
	to := t.TempDir()
	if err := os.CopyFS(to, os.DirFS(filepath.Join("..", "..", "..", "schema", "extension", "examples", "example-looks"))); err != nil {
		t.Fatal(err)
	}
	return to
}

func lookByID(_ *testing.T, out map[string]any, id string) map[string]any {
	for _, l := range out["looks"].([]any) {
		if m := l.(map[string]any); m["id"] == compat.LegacyLook(id) {
			return m
		}
	}
	return nil
}

func customLooksDir() string { return filepath.Join("..", "..", "..", "extensions", "custom-looks") }

func lookReport(t *testing.T, dir string, ids ...string) []extwire.LookPackage {
	raw, _ := os.ReadFile(filepath.Join(dir, extension.ManifestFile))
	m, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(extension.BuildLookPackages(&extension.Extension{Dir: dir, Record: extension.Record{ID: m.ID, Version: m.Version}, Full: m, Manifest: m}, nil), func(lp extwire.LookPackage) bool {
		var item struct{ ID string }
		_ = json.Unmarshal(lp.Item, &item)
		return len(ids) > 0 && !slices.Contains(ids, item.ID)
	})
}

func reportLooks(h *Hub, looks []extwire.LookPackage) {
	r, was := extwire.Report{Looks: looks}, extwire.Report{}
	if old := h.ext.report.Swap(&r); old != nil {
		was = *old
	}
	h.looksReported(was, r)
}

func waitExtReportBytes(t *testing.T, s *settingsStore) int {
	var n int
	eventually(t, 3*time.Second, "ext report persisted", func() bool { s.mu.Lock(); n = len(s.vals[extReportKey]); s.mu.Unlock(); return n > 0 })
	return n
}

func TestExtensionLooks(t *testing.T) {
	h, store := newTestHub(t), &settingsStore{vals: map[string][]byte{}}
	h.store = store
	mux, master, app := h.routes(), h.cfg.Token, appClient(h)
	_, out := call(t, mux, "GET", "/api/v1/looks", master, "")
	if len(out["looks"].([]any)) != 1 || lookByID(t, out, "persona")["source"] != "builtin" || lookByID(t, out, "persona")["app_icon"] != "persona" || lookByID(t, out, "persona")["name"] != "团子" || out["current"].(map[string]any)["effective"] != "persona" {
		t.Fatalf("before: %v", out)
	}
	dir := exampleLooksDir(t)
	both := lookReport(t, dir)
	reportLooks(h, both)
	h.queueExtReportSave(extwire.Report{Looks: both})
	waitExtReportBytes(t, store)
	var persisted extwire.Report
	if ok, err := store.Setting(context.Background(), extReportKey, &persisted); err != nil || !ok || len(persisted.Looks) != 2 || len(persisted.Looks[0].Files) != 0 || len(persisted.Looks[1].Files) != 0 || broadcasts(app, "personas") == 0 {
		t.Fatalf("reported/persisted legacy: %v %+v", err, persisted.Looks)
	}
	_, out = call(t, mux, "GET", "/api/v1/looks", master, "")
	aurora := lookByID(t, out, "aurora")
	raw, _ := json.Marshal(lookByID(t, out, "pebble")["manifest"])
	if aurora == nil || aurora["source"] != "extension" || aurora["extension"] != "example-looks" || aurora["app_icon"] != "persona" || aurora["names"].(map[string]any)["en"] != "Aurora" || aurora["rev"] == "" || lookByID(t, out, "pebble")["app_icon"] != "persona" || !strings.Contains(string(raw), `"format":1`) || !strings.Contains(string(raw), `"looks/pebble/avatar-256.png"`) || !strings.Contains(string(raw), `"example-looks"`) {
		t.Fatalf("looks/manifest: %v %s", aurora, raw)
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ps := getPersonas(t, srv, master)
	codeSVG, bodySVG := getPersonaFile(t, srv, master, "aurora/looks/aurora/avatar.svg")
	req := httptest.NewRequest("GET", "/api/v1/personas/aurora/looks/aurora/avatar.svg?rev="+aurora["rev"].(string), nil)
	req.RemoteAddr, req.Header = "127.0.0.1:12345", http.Header{"Authorization": {"Bearer " + master}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	c1, _ := getPersonaFile(t, srv, master, "aurora/persona-extension.json")
	c2, _ := getPersonaFile(t, srv, master, "aurora/persona.json")
	codeNope, _ := call(t, mux, "PUT", "/api/v1/looks/current", master, `{"id": "nope"}`)
	if len(ps) != 2 || ps[0].ID != "aurora" || ps[1].ID != "pebble" || codeSVG != 200 || strings.Contains(bodySVG, "script") || !strings.Contains(bodySVG, "<svg") || !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'none'") || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") || c1 != 404 || c2 != 200 || codeNope != 404 {
		t.Fatalf("personas/headers/files/nope: %+v %d %v %d %d %d", ps, codeSVG, w.Header(), c1, c2, codeNope)
	}
	codeChoose, cur := call(t, mux, "PUT", "/api/v1/looks/current", master, `{"id": "aurora"}`)
	_, curKeep := call(t, mux, "PUT", "/api/v1/looks/current", master, `{"id": "persona", "if_unset": true}`)
	if codeChoose != 200 || cur["id"] != "aurora" || cur["effective"] != "aurora" || cur["updated_at"] == nil || curKeep["id"] != "aurora" || broadcasts(app, "look") != 1 {
		t.Fatalf("choose/if_unset: %d %v %v", codeChoose, cur, curKeep)
	}
	reportLooks(h, lookReport(t, dir, "pebble"))
	_, outOff := call(t, mux, "GET", "/api/v1/looks", master, "")
	reportLooks(h, both)
	_, outOn := call(t, mux, "GET", "/api/v1/looks", master, "")
	_ = broadcasts(app, "look")
	reportLooks(h, nil)
	h.looksGone(context.Background(), []string{"aurora", "pebble"})
	_, outGone := call(t, mux, "GET", "/api/v1/looks", master, "")
	if outOff["current"].(map[string]any)["effective"] != "persona" || lookByID(t, outOff, "aurora") != nil || outOn["current"].(map[string]any)["effective"] != "aurora" || outGone["current"].(map[string]any)["id"] != "persona" || len(outGone["looks"].([]any)) != 1 || broadcasts(app, "look") != 1 {
		t.Fatalf("toggle/gone: off=%v on=%v gone=%v", outOff, outOn, outGone)
	}
}

func TestExtensionLookRefsPullCacheTieredAndPersistence(t *testing.T) {
	if !(assistantLink{h: newTestHub(t)}).helloBase().LookBundles {
		t.Fatal("helloBase().LookBundles = false")
	}
	ctx, store, board, wake, h := context.Background(), &settingsStore{vals: map[string][]byte{}}, newTestBoard(t), make(chan struct{}, 1), newTestHub(t)
	h.store, h.tiers.http, h.cfg.Personas.GitHubLogin, h.tiers.wake = store, board.srv.Client(), "me", wake
	app, bundles, fetches, mu := appClient(h), map[string]extwire.LookBundle{}, map[string]int{}, sync.Mutex{}
	var allRefs []extwire.LookRef
	for _, lp := range append(lookReport(t, exampleLooksDir(t)), lookReport(t, customLooksDir(), "nwverse")...) {
		var l extension.LookItem
		_ = json.Unmarshal(lp.Item, &l)
		if l.ID == "nwverse" {
			lp.Files["persona.json"] = []byte(strings.Replace(string(lp.Files["persona.json"]), "https://nwverse.github.io/contribution/data/board.json", board.url(), 1))
		}
		d := extension.LookPackageDigest(lp.Files)
		allRefs = append(allRefs, extwire.LookRef{Extension: lp.Extension, ExtensionName: lp.ExtensionName, Version: lp.Version, Item: lp.Item, Digest: d, Tiered: lp.Files["persona.json"] != nil})
		bundles[lp.Extension+"/"+l.ID] = extwire.LookBundle{Extension: lp.Extension, ExtensionName: lp.ExtensionName, Version: lp.Version, Item: lp.Item, Digest: d, Files: lp.Files}
	}
	extTokensOf(t, h).on(extwire.HubLookBundle, func(raw json.RawMessage) (any, error) {
		var p struct{ Extension, ID string }
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		defer mu.Unlock()
		fetches[p.Extension+"/"+p.ID]++
		return bundles[p.Extension+"/"+p.ID], nil
	})
	reportRefs := func(rs []extwire.LookRef) {
		r, before := extwire.Report{LookRefs: rs}, h.extReport()
		h.keepExtReport(assistantwire.AssistantID, &r)
		h.looksReported(before, h.extReport())
		h.queueExtReportSave(r)
	}
	reportRefs(allRefs)
	if broadcasts(app, "personas") != 1 || len(wake) != 1 || len(fetches) != 0 {
		t.Fatalf("report side-effects: wake=%d fetches=%v", len(wake), fetches)
	}
	mux := h.routes()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	if code, body := getPersonaFile(t, srv, h.cfg.Token, "aurora/looks/aurora/avatar.svg"); code != 200 || !strings.Contains(body, "<svg") || fetches["example-looks/aurora"] != 1 || fetches["example-looks/pebble"] != 0 {
		t.Fatalf("single-look fetch: %d %v", code, fetches)
	}
	board.set(`{"login":"me","level":4,"newbie":{"status":"passed"}}`)
	h.refreshPersonaTiers(ctx)
	tier, _ := shownTier(t, srv, h.cfg.Token, "nwverse")
	petCode, petBody := getPersonaFile(t, srv, h.cfg.Token, "nwverse/pet/pet.json")
	_, out := call(t, mux, "GET", "/api/v1/looks", h.cfg.Token, "")
	if tier != "宇宙奶蛙" || petCode != 200 || !strings.Contains(petBody, `"clips"`) || lookByID(t, out, "aurora") == nil || lookByID(t, out, "pebble") == nil || fetches["example-looks/aurora"] != 1 || fetches["example-looks/pebble"] != 1 || fetches["custom-looks/nwverse"] != 1 {
		t.Fatalf("tiered/cache: tier=%q pet=%d fetches=%v", tier, petCode, fetches)
	}
	bA := bundles["example-looks/aurora"]
	bA.Files = maps.Clone(bA.Files)
	bA.Files["looks/aurora/avatar.svg"] = []byte(strings.Replace(string(bA.Files["looks/aurora/avatar.svg"]), "</svg>", `<circle r="2"/></svg>`, 1))
	bA.Digest = extension.LookPackageDigest(bA.Files)
	mu.Lock()
	bundles["example-looks/aurora"] = bA
	mu.Unlock()
	upd := slices.Clone(allRefs)
	upd[0].Digest = bA.Digest
	reportRefs(upd)
	code2, body2 := getPersonaFile(t, srv, h.cfg.Token, "aurora/looks/aurora/avatar.svg")
	upd[0].Digest = strings.Repeat("0", 64)
	reportRefs(upd)
	codeBad, _ := getPersonaFile(t, srv, h.cfg.Token, "aurora/looks/aurora/avatar.svg")
	if code2 != 200 || !strings.Contains(body2, `<circle r="2"`) || broadcasts(app, "personas") != 2 || fetches["example-looks/aurora"] != 3 || codeBad != 404 {
		t.Fatalf("digest update/mismatch: code2=%d codeBad=%d fetches=%v", code2, codeBad, fetches)
	}
	if n := waitExtReportBytes(t, store); n >= 16<<10 {
		t.Fatalf("persisted LookRefs too large: %d", n)
	}
	h2 := newTestHub(t)
	h2.store = store
	h2.loadExtReport(ctx)
	extTokensOf(t, h2).on(extwire.HubLookBundle, func(json.RawMessage) (any, error) { return bundles["custom-looks/nwverse"], nil })
	if p, err := h2.personaPackage("nwverse"); err != nil || p.files["pet/pet.json"] == 0 {
		t.Fatalf("reloaded LookRefs: %v", err)
	}
}

func TestManagerHelloWithColdExtensionLookRefDoesNotDeadlock(t *testing.T) {
	ctx, h, st := t.Context(), newTestHub(t), newSignInTestStore()
	h.store, h.bus.idents = st, st
	tok, err := h.createBusToken(ctx, assistantwire.AssistantID, defaultBuiltinMgrName)
	if err != nil {
		t.Fatal(err)
	}
	lp := lookReport(t, exampleLooksDir(t), "aurora")[0]
	digest := extension.LookPackageDigest(lp.Files)
	ref := extwire.LookRef{Extension: lp.Extension, ExtensionName: lp.ExtensionName, Version: lp.Version, Item: lp.Item, Digest: digest}
	bundle := extwire.LookBundle{Extension: lp.Extension, ExtensionName: lp.ExtensionName, Version: lp.Version, Item: lp.Item, Digest: digest, Files: lp.Files}
	_ = st.PutSetting(ctx, extReportKey, extwire.Report{LookRefs: []extwire.LookRef{ref}})
	_ = st.PutSetting(ctx, lookKey, lookChoice{ID: "aurora", UpdatedAt: time.Now().UTC()})
	h.loadExtReport(ctx)
	srv := serveTestBusHub(t, h)
	helloed := make(chan struct{})
	var helloOnce sync.Once
	var hubCallsDuringHello, totalBundleCalls atomic.Int32
	hellos, updates := make(chan busHelloReply, 4), make(chan assistantwire.Hello, 8)
	waitHello := func(reqCtx context.Context, count bool) error {
		select {
		case <-helloed:
			return nil
		default:
			if count {
				hubCallsDuringHello.Add(1)
			}
			select {
			case <-helloed:
				return nil
			case <-reqCtx.Done():
				return reqCtx.Err()
			}
		}
	}
	client := &bus.Client{
		Hub: srv.URL, Token: tok, HelloMethod: assistantwire.MethodHello, Backoff: 20 * time.Millisecond, MaxBackoff: 100 * time.Millisecond,
		HelloParams: func() any {
			return map[string]any{"id": assistantwire.AssistantID, "host": "box", "os": "linux", "arch": "amd64", "deploy": "service", "version": "test", "capabilities": []string{assistantwire.CapabilityConfigOwn}}
		},
		OnHello: func(res json.RawMessage) error {
			var reply busHelloReply
			if err := json.Unmarshal(res, &reply); err != nil {
				return err
			}
			helloOnce.Do(func() { close(helloed) })
			hellos <- reply
			return nil
		},
		OnRequest: func(reqCtx context.Context, method string, params json.RawMessage) (any, error) {
			if err := waitHello(reqCtx, method == extwire.MethodHubCall); err != nil {
				return nil, err
			}
			var hc extwire.HubCall
			if method == extwire.MethodHubCall && json.Unmarshal(params, &hc) == nil && hc.Method == extwire.HubLookBundle {
				totalBundleCalls.Add(1)
				return bundle, nil
			}
			if method == assistantwire.MethodTools {
				return assistantwire.ToolsResult{}, nil
			}
			return nil, &rpc.Error{Code: bus.CodeUnknownMethod, Message: method}
		},
		OnEvent: func(event string, params json.RawMessage) {
			var u assistantwire.Hello
			if event == assistantwire.EventUpdated && json.Unmarshal(params, &u) == nil {
				updates <- u
			}
		},
	}
	runCtx, cancel := context.WithCancel(ctx)
	runDone, start := make(chan struct{}), time.Now()
	go func() { _ = client.Run(runCtx); close(runDone) }()
	t.Cleanup(func() { cancel(); <-runDone })
	var reply busHelloReply
	select {
	case reply = <-hellos:
	case <-time.After(2 * time.Second):
		t.Fatalf("manager.hello deadlocked (during=%d)", hubCallsDuringHello.Load())
	}
	var item extension.LookItem
	_ = json.Unmarshal(lp.Item, &item)
	if want := personas.LocalizedLookName(item.Name, item.Names, h.userLang()); time.Since(start) > time.Second || hubCallsDuringHello.Load() != 0 || totalBundleCalls.Load() != 0 || reply.Hello.AssistantName != want {
		t.Fatalf("hello took=%v during=%d bundles=%d name=%q want=%q", time.Since(start), hubCallsDuringHello.Load(), totalBundleCalls.Load(), reply.Hello.AssistantName, want)
	}
	item.Name, item.Names = "极光新版", map[string]string{"en": "Aurora Next", "ja": "オーロラ新"}
	updatedRef := ref
	updatedRef.Item, _ = json.Marshal(item)
	if err := client.Notify(extwire.EventReport, extwire.Report{LookRefs: []extwire.LookRef{updatedRef}}); err != nil {
		t.Fatalf("send extensions.report: %v", err)
	}
	wantUpdated := personas.LocalizedLookName(item.Name, item.Names, h.userLang())
	for deadline := time.After(3 * time.Second); ; {
		select {
		case u := <-updates:
			if u.AssistantName == wantUpdated {
				goto updatedOK
			}
		case <-deadline:
			t.Fatalf("missing manager.updated AssistantName=%q", wantUpdated)
		}
	}
updatedOK:
	// While managerHello reply is pending with cold LookCache, concurrent look fetches and resolveSignInIdentity degrade promptly without extensions.hub_call.
	conn, pendingAt := h.busConnOf(assistantwire.AssistantID), time.Now()
	conn.helloReplyPending.Store(1)
	if _, err := h.fetchExtensionLookBundle(assistantwire.AssistantID, updatedRef, "aurora"); err == nil || !strings.Contains(err.Error(), errLookManagerHandshakePending.Error()) {
		t.Fatalf("fetchExtensionLookBundle during pending hello = %v", err)
	}
	if res := h.resolveSignInIdentity(ctx, i18n.En, ""); res.identity.LookID != extension.DefaultLook || res.identity.AssistantName != defaultBrandName || totalBundleCalls.Load() != 0 || time.Since(pendingAt) > 200*time.Millisecond {
		t.Fatalf("resolveSignInIdentity during pending hello = %+v bundles=%d elapsed=%v", res.identity, totalBundleCalls.Load(), time.Since(pendingAt))
	}
	conn.helloReplyPending.Store(0)
	if res := h.resolveSignInIdentity(ctx, i18n.En, ""); res.identity.LookID != "aurora" || res.identity.AssistantName != "Aurora Next" || totalBundleCalls.Load() != 1 {
		t.Fatalf("post-hello signIn=%+v bundles=%d", res.identity, totalBundleCalls.Load())
	}
}
