package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
)

func speedUpSelfTest(t *testing.T) {
	t.Helper()
	old := selfTestFrames
	selfTestFrames = 1
	t.Cleanup(func() { selfTestFrames = old })
}

// withTinyPlaceholder swaps the embedded placeholder pack for a 64x64
// synthetic one so tests that load packs stay quick under the race detector.
func withTinyPlaceholder(t *testing.T) {
	t.Helper()
	old := placeholder
	placeholder = tinyPlaceholderZip(t)
	t.Cleanup(func() { placeholder = old })
}

func tinyPlaceholderZip(t *testing.T) []byte {
	t.Helper()
	return tinyPackZip(t, "placeholder", 1)
}

func tinyPackZip(t *testing.T, id string, variants int) []byte {
	t.Helper()
	variantList := []any{map[string]any{"id": "base", "label": "Day", "base": "base.png"}}
	if variants > 1 {
		variantList = make([]any, 0, variants)
		for i := 0; i < variants; i++ {
			variantList = append(variantList, map[string]any{
				"id": fmt.Sprintf("v%d", i), "label": fmt.Sprintf("V%d", i), "base": "base.png",
			})
		}
	}
	pack := map[string]any{
		"format":   "rig2d-pack",
		"version":  1,
		"id":       id,
		"label":    "Tiny",
		"size":     []int{64, 64},
		"variants": variantList,
		"parts": map[string]any{
			"eyes": map[string]any{
				"rect": []int{8, 16, 16, 8},
				"states": map[string]any{
					"open": "eyes/open.png", "half": "eyes/half.png", "closed": "eyes/closed.png",
				},
			},
			"mouth": map[string]any{
				"rect": []int{24, 40, 16, 8},
				"shapes": map[string]any{
					"X": "mouth/X.png", "A": "mouth/A.png", "I": "mouth/I.png",
					"U": "mouth/U.png", "E": "mouth/E.png", "O": "mouth/O.png",
				},
			},
		},
		"rig": map[string]any{
			"regions": map[string]any{
				"head": map[string]any{"ellipse": []float64{32, 30, 20, 20}},
			},
		},
	}
	packJSON, err := json.Marshal(pack)
	if err != nil {
		t.Fatal(err)
	}
	pngBytes := func(w, h int) []byte {
		img := image.NewNRGBA(image.Rect(0, 0, w, h))
		for i := 0; i < len(img.Pix); i += 4 {
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = 120, 130, 140, 255
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, data []byte) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	add("pack.json", packJSON)
	add("base.png", pngBytes(64, 64))
	for _, st := range []string{"open", "half", "closed"} {
		add("eyes/"+st+".png", pngBytes(16, 8))
	}
	for _, sh := range []string{"X", "A", "I", "U", "E", "O"} {
		add("mouth/"+sh+".png", pngBytes(16, 8))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestLibraryErrorsRedactHostPaths(t *testing.T) {
	speedUpSelfTest(t)
	withTinyPlaceholder(t)
	t.Run("store error", func(t *testing.T) {
		svc := testService(t)
		activeID := svc.active.Load().pack.ID
		statePath := filepath.Join(svc.app.data, "state.json")
		if err := os.Remove(statePath); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(statePath, 0o700); err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(Doc{"pack": activeID, "when": "next_call"})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		svc.library(w, httptest.NewRequest("PUT", "/active", strings.NewReader(string(body))))
		if w.Code < 400 {
			t.Fatalf("PUT /active unexpectedly succeeded: %d %s", w.Code, w.Body.String())
		}
		out := w.Body.String()
		for _, leak := range []string{svc.app.data, filepath.Base(svc.app.data)} {
			if strings.Contains(out, leak) {
				t.Fatalf("library error exposed host path %q: %s", leak, out)
			}
		}
		if !strings.Contains(out, "rename") {
			t.Fatalf("library error lost its operation: %s", out)
		}
	})

	t.Run("settings check", func(t *testing.T) {
		cfg, err := parseSettings(nil)
		if err != nil {
			t.Fatal(err)
		}
		app := &app{data: t.TempDir(), cfg: cfg}
		packDir := filepath.Join(t.TempDir(), "localavatars")
		if err := os.MkdirAll(packDir, 0o700); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(Doc{"config": Doc{"pack_path": packDir}})
		if err != nil {
			t.Fatal(err)
		}
		res, err := app.namespace("settings")(t.Context(), "check", raw)
		if err != nil {
			t.Fatal(err)
		}
		doc := res.(Doc)
		if doc["ok"] != false {
			t.Fatalf("settings check accepted an empty pack directory: %v", doc)
		}
		msg, _ := doc["error"].(string)
		for _, leak := range []string{packDir, filepath.Dir(packDir), filepath.Base(packDir)} {
			if strings.Contains(msg, leak) {
				t.Fatalf("settings error exposed host path %q: %s", leak, msg)
			}
		}
		if !strings.Contains(msg, "no pack.json") {
			t.Fatalf("settings error lost its reason: %s", msg)
		}
	})

	t.Run("resolved symlink data dir", func(t *testing.T) {
		base := t.TempDir()
		realData := filepath.Join(base, "realdata")
		if err := os.MkdirAll(realData, 0o700); err != nil {
			t.Fatal(err)
		}
		linkData := filepath.Join(base, "linkdata")
		if err := os.Symlink(realData, linkData); err != nil {
			t.Skipf("symlinks unsupported: %v", err)
		}
		st, err := store.New(linkData, "")
		if err != nil {
			t.Fatal(err)
		}
		res := st.InstallPlaceholder(placeholder)
		if res["ok"] != true {
			t.Fatalf("placeholder install failed: %v", res["errors"])
		}
		statePath := filepath.Join(realData, "state.json")
		if err := os.Remove(statePath); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(statePath, 0o700); err != nil {
			t.Fatal(err)
		}
		cfg, err := parseSettings(nil)
		if err != nil {
			t.Fatal(err)
		}
		a := &app{ctx: t.Context(), cfg: cfg, data: linkData}
		svc := &service{app: a, store: st, calls: map[string]*session{}}
		body, err := json.Marshal(Doc{"pack": "placeholder", "when": "next_call"})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		svc.library(w, httptest.NewRequest("PUT", "/active", strings.NewReader(string(body))))
		if w.Code < 400 {
			t.Fatalf("PUT /active unexpectedly succeeded: %d %s", w.Code, w.Body.String())
		}
		out := w.Body.String()
		for _, leak := range []string{base, realData, linkData, "realdata", "linkdata"} {
			if strings.Contains(out, leak) {
				t.Fatalf("library error exposed resolved host path %q: %s", leak, out)
			}
		}
	})
}

func TestDeleteActivePackWithDifferentCaseRefreshes(t *testing.T) {
	speedUpSelfTest(t)
	withTinyPlaceholder(t)
	svc := testService(t)
	packID := svc.active.Load().pack.ID
	upper := strings.ToUpper(packID)
	r := httptest.NewRequest("DELETE", "/packs/"+upper, nil)
	r.SetPathValue("id", upper)
	w := httptest.NewRecorder()
	svc.library(w, r)
	if w.Code != 200 {
		t.Fatalf("delete status = %d %s", w.Code, w.Body.String())
	}
	dir, meta, err := svc.store.Active()
	if err != nil || dir == "" || meta["pack"] != packID {
		t.Fatalf("store was not refreshed after deleting the active pack: dir=%q meta=%v err=%v", dir, meta, err)
	}
}

func TestRefreshReplacesPendingSessionSwap(t *testing.T) {
	speedUpSelfTest(t)
	withTinyPlaceholder(t)
	dataDir := filepath.Join(t.TempDir(), "data")
	st, err := store.New(dataDir, "")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := parseSettings(nil)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{ctx: t.Context(), cfg: cfg, data: dataDir}
	svc := &service{app: a, store: st, calls: map[string]*session{}, started: time.Now()}
	if _, err := svc.refresh(false); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"beta", "gamma"} {
		res := st.ImportZip(placeholder, id+".zip", "new_pack", id, false)
		if res["ok"] != true {
			t.Fatalf("import %s: %v", id, res["errors"])
		}
	}
	v0, err := svc.active.Load().view(160, 240)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	call := &session{ctx: ctx, cancel: cancel, stats: &svc.stats, started: time.Now(), limiter: rate.NewLimiter(10, 10), swaps: make(chan change, 1)}
	call.current.Store(v0)
	svc.calls["room"] = call
	for _, id := range []string{"beta", "gamma"} {
		if _, err := st.SetActive(id, 0, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.refresh(true); err != nil {
			t.Fatal(err)
		}
	}
	p := newPlayer(call, func(string, string) {})
	p.frame()
	if call.current.Load().pack.ID != "gamma" {
		t.Fatalf("session view = %s, want the latest active pack gamma", call.current.Load().pack.ID)
	}
}

func TestInitRedactsTempDirCreationError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("TMPDIR is not used on Windows")
	}
	for _, k := range []string{"PERSONA_EXTENSION_DATA", "PERSONA_PLUGIN_DATA", "JARVIS_EXTENSION_DATA", "JARVIS_PLUGIN_DATA"} {
		t.Setenv(k, "")
	}
	hidden := filepath.Join(t.TempDir(), "hiddenroot")
	missing := filepath.Join(hidden, "missing", "tmp")
	t.Setenv("TMPDIR", missing)
	_, err := programFor(&app{}).Init(t.Context(), &ext.Init{}, nil)
	if err == nil {
		t.Fatal("Init accepted an unusable temp directory")
	}
	msg := err.Error()
	for _, leak := range []string{hidden, missing, "hiddenroot"} {
		if strings.Contains(msg, leak) {
			t.Fatalf("Init error exposed host path %q: %s", leak, msg)
		}
	}
	if !strings.Contains(msg, "no such file") && !strings.Contains(msg, "cannot find") {
		t.Fatalf("Init error lost its reason: %s", msg)
	}
}

func TestLaunchSerializesWithActiveSwitch(t *testing.T) {
	speedUpSelfTest(t)
	withTinyPlaceholder(t)
	dataDir := filepath.Join(t.TempDir(), "data")
	st, err := store.New(dataDir, "")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := parseSettings(nil)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{ctx: t.Context(), cfg: cfg, data: dataDir}
	svc := &service{app: a, store: st, calls: map[string]*session{}, started: time.Now()}
	if _, err := svc.refresh(false); err != nil {
		t.Fatal(err)
	}
	res := st.ImportZip(placeholder, "beta.zip", "new_pack", "beta", false)
	if res["ok"] != true {
		t.Fatalf("import beta: %v", res["errors"])
	}
	url, arrived, release := fakeRoom(t)
	defer release()
	launchDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		body, _ := json.Marshal(Doc{
			"room_name": "room-race", "url": url, "token": "t", "agent_identity": "voice",
			"video": Doc{"width": 1024, "height": 1024},
		})
		w := httptest.NewRecorder()
		svc.launch(w, httptest.NewRequest("POST", "/launch", bytes.NewReader(body)))
		launchDone <- w
	}()
	time.Sleep(20 * time.Millisecond)
	activate, err := json.Marshal(Doc{"pack": "beta", "when": "now"})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	svc.library(w, httptest.NewRequest("PUT", "/active", bytes.NewReader(activate)))
	if w.Code != 200 {
		t.Fatalf("activate status = %d %s", w.Code, w.Body.String())
	}
	if out := <-launchDone; out.Code != 201 {
		t.Fatalf("launch status = %d %s", out.Code, out.Body.String())
	}
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("launch did not reach the room")
	}
	svc.mu.Lock()
	call := svc.calls["room-race"]
	svc.mu.Unlock()
	if call == nil {
		t.Fatal("launched session was not registered")
	}
	got := call.current.Load().pack.ID
	if got != "beta" {
		select {
		case ch := <-call.swaps:
			got = ch.view.pack.ID
		default:
		}
	}
	if got != "beta" {
		t.Fatalf("session is on %q while active pack is beta", got)
	}
}

func TestFailedRefreshRestoresActiveSelection(t *testing.T) {
	speedUpSelfTest(t)
	withTinyPlaceholder(t)
	svc := testService(t)
	res := svc.store.ImportZip(placeholder, "beta.zip", "new_pack", "beta", false)
	if res["ok"] != true {
		t.Fatalf("import beta: %v", res["errors"])
	}
	betaPack := filepath.Join(svc.app.data, "packs", "beta", "1", "pack.json")
	if err := os.WriteFile(betaPack, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(Doc{"pack": "beta", "when": "next_call"})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	svc.library(w, httptest.NewRequest("PUT", "/active", strings.NewReader(string(body))))
	if w.Code < 400 {
		t.Fatalf("corrupt pack activation succeeded: %d %s", w.Code, w.Body.String())
	}
	_, meta, err := svc.store.Active()
	if err != nil {
		t.Fatal(err)
	}
	if meta["pack"] != svc.active.Load().pack.ID || meta["pack"] != "placeholder" {
		t.Fatalf("store active = %v, service active = %s, want placeholder", meta["pack"], svc.active.Load().pack.ID)
	}
}

func TestImportActivationPreservesActiveOnRefreshFailure(t *testing.T) {
	speedUpSelfTest(t)
	withTinyPlaceholder(t)
	svc := testService(t)
	res := svc.store.ImportZip(tinyPackZip(t, "alpha", 1), "alpha.zip", "new_pack", "alpha", true)
	if res["ok"] != true {
		t.Fatalf("import alpha v1: %v", res["errors"])
	}
	if _, err := svc.refresh(false); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{2, 3, 4} {
		res = svc.store.ImportZip(tinyPackZip(t, "alpha", 1), fmt.Sprintf("alpha-v%d.zip", n), "new_version", "alpha", false)
		if res["ok"] != true {
			t.Fatalf("import alpha v%d: %v", n, res["errors"])
		}
	}
	// A valid pack with 200 variants exceeds the 720p view memory budget.
	bad := tinyPackZip(t, "alpha", 200)
	w := httptest.NewRecorder()
	svc.library(w, httptest.NewRequest("POST", "/packs?as=new_version&activate=1&name=alpha-v5.zip", bytes.NewReader(bad)))
	if w.Code < 400 {
		t.Fatalf("activation of an over-budget pack succeeded: %d %s", w.Code, w.Body.String())
	}
	_, meta, err := svc.store.Active()
	if err != nil {
		t.Fatal(err)
	}
	if meta["pack"] != "alpha" || meta["version"] != 1 {
		t.Fatalf("store active after failed activation = %v, want alpha version 1", meta)
	}
	pk, err := svc.store.Pack("alpha", 0)
	if err != nil {
		t.Fatal(err)
	}
	foundV1 := false
	for _, v := range pk["versions"].([]any) {
		if vm := v.(map[string]any); vm["version"] == 1 {
			foundV1 = true
		}
	}
	if !foundV1 {
		t.Fatalf("previous active version 1 was pruned: %v", pk["versions"])
	}
	if cur := svc.active.Load(); cur.pack.ID != "alpha" || cur.meta["version"] != 1 {
		t.Fatalf("running engine active = %s v%v, want alpha v1", cur.pack.ID, cur.meta["version"])
	}
	var out Doc
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["activated"] != false {
		t.Fatalf("failed activation reported activated=%v", out["activated"])
	}
	// A fresh service initialized from the same data directory starts cleanly.
	freshStore, err := store.New(svc.app.data, "")
	if err != nil {
		t.Fatal(err)
	}
	freshApp := &app{ctx: t.Context(), cfg: svc.app.cfg, data: svc.app.data}
	fresh := &service{app: freshApp, store: freshStore, calls: map[string]*session{}, started: time.Now()}
	if _, err := fresh.refresh(false); err != nil {
		t.Fatalf("fresh service restart failed: %v", err)
	}
	if cur := fresh.active.Load(); cur.pack.ID != "alpha" || cur.meta["version"] != 1 {
		t.Fatalf("restarted active = %s v%v, want alpha v1", cur.pack.ID, cur.meta["version"])
	}
}

func TestImportActivationPrunesOldVersionsAfterRefresh(t *testing.T) {
	speedUpSelfTest(t)
	withTinyPlaceholder(t)
	svc := testService(t)
	res := svc.store.ImportZip(tinyPackZip(t, "alpha", 1), "alpha.zip", "new_pack", "alpha", true)
	if res["ok"] != true {
		t.Fatalf("import alpha v1: %v", res["errors"])
	}
	if _, err := svc.refresh(false); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{2, 3, 4} {
		res = svc.store.ImportZip(tinyPackZip(t, "alpha", 1), fmt.Sprintf("alpha-v%d.zip", n), "new_version", "alpha", false)
		if res["ok"] != true {
			t.Fatalf("import alpha v%d: %v", n, res["errors"])
		}
	}
	w := httptest.NewRecorder()
	svc.library(w, httptest.NewRequest("POST", "/packs?as=new_version&activate=1&name=alpha-v5.zip", bytes.NewReader(tinyPackZip(t, "alpha", 1))))
	if w.Code != 201 {
		t.Fatalf("activation status = %d %s", w.Code, w.Body.String())
	}
	var out Doc
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["activated"] != true {
		t.Fatalf("activation did not report activated=true: %v", out)
	}
	removed := map[float64]bool{}
	for _, v := range out["removed"].([]any) {
		removed[v.(float64)] = true
	}
	if !removed[1] || !removed[2] || len(removed) != 2 {
		t.Fatalf("removed versions = %v, want [1 2]", out["removed"])
	}
	_, meta, err := svc.store.Active()
	if err != nil {
		t.Fatal(err)
	}
	if meta["pack"] != "alpha" || meta["version"] != 5 {
		t.Fatalf("store active = %v, want alpha version 5", meta)
	}
	pk, err := svc.store.Pack("alpha", 0)
	if err != nil {
		t.Fatal(err)
	}
	var kept []int
	for _, v := range pk["versions"].([]any) {
		kept = append(kept, v.(map[string]any)["version"].(int))
	}
	slices.Sort(kept)
	if len(kept) != 3 || kept[0] != 3 || kept[1] != 4 || kept[2] != 5 {
		t.Fatalf("kept versions = %v, want [3 4 5]", kept)
	}
	if cur := svc.active.Load(); cur.pack.ID != "alpha" || cur.meta["version"] != 5 {
		t.Fatalf("running engine active = %s v%v, want alpha v5", cur.pack.ID, cur.meta["version"])
	}
}

func TestRollbackFailureIsReportedAndRedacted(t *testing.T) {
	speedUpSelfTest(t)
	withTinyPlaceholder(t)
	breakStateVariant := func(t *testing.T, dataDir string) {
		t.Helper()
		path := filepath.Join(dataDir, "state.json")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var st Doc
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatal(err)
		}
		active, ok := st["active"].(map[string]any)
		if !ok {
			t.Fatalf("state has no active entry: %v", st)
		}
		active["variant"] = "ghost"
		b, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("PUT rollback failure", func(t *testing.T) {
		svc := testService(t)
		res := svc.store.ImportZip(tinyPackZip(t, "beta", 1), "beta.zip", "new_pack", "beta", false)
		if res["ok"] != true {
			t.Fatalf("import beta: %v", res["errors"])
		}
		betaPack := filepath.Join(svc.app.data, "packs", "beta", "1", "pack.json")
		if err := os.WriteFile(betaPack, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		breakStateVariant(t, svc.app.data)
		body, err := json.Marshal(Doc{"pack": "beta", "when": "next_call"})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		svc.library(w, httptest.NewRequest("PUT", "/active", bytes.NewReader(body)))
		if w.Code < 400 {
			t.Fatalf("PUT /active unexpectedly succeeded: %d %s", w.Code, w.Body.String())
		}
		out := w.Body.String()
		if !strings.Contains(out, "rollback failed") {
			t.Fatalf("rollback failure was swallowed: %s", out)
		}
		for _, leak := range []string{svc.app.data, filepath.Base(svc.app.data)} {
			if strings.Contains(out, leak) {
				t.Fatalf("rollback error exposed host path %q: %s", leak, out)
			}
		}
	})

	t.Run("POST rollback failure", func(t *testing.T) {
		svc := testService(t)
		breakStateVariant(t, svc.app.data)
		w := httptest.NewRecorder()
		svc.library(w, httptest.NewRequest("POST", "/packs?as=new_version&activate=1&name=placeholder-v2.zip", bytes.NewReader(tinyPackZip(t, "placeholder", 200))))
		if w.Code < 400 {
			t.Fatalf("POST activation unexpectedly succeeded: %d %s", w.Code, w.Body.String())
		}
		var out Doc
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out["activated"] != false {
			t.Fatalf("failed POST activation reported activated=%v", out["activated"])
		}
		body := w.Body.String()
		if !strings.Contains(body, "rollback failed") {
			t.Fatalf("rollback failure was swallowed: %s", body)
		}
		for _, leak := range []string{svc.app.data, filepath.Base(svc.app.data)} {
			if strings.Contains(body, leak) {
				t.Fatalf("rollback error exposed host path %q: %s", leak, body)
			}
		}
	})
}
