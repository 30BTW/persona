package volcvideo

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/volc-video/internal/ark"
	"github.com/nwverse/persona-extensions/extensions/volc-video/internal/i18n"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestStrictJSONRejectsNullDuplicatesCaseFoldSurrogatesAndInvalidUTF8(t *testing.T) {
	var creates atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		creates.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"cgt-1","status":"queued"}`))
	}))
	t.Cleanup(srv.Close)

	pl := newDirectPlugin(t, srv.URL, t.TempDir(), 0)

	badGenerateArgs := []struct {
		name string
		raw  string
	}{
		{"bare null", `null`},
		{"array instead of object", `["a kite"]`},
		{"duplicate prompt key", `{"prompt":"safe","prompt":"different"}`},
		{"escaped duplicate prompt key", `{"prompt":"safe","\u0070rompt":"different"}`},
		{"ASCII case-folded key", `{"PROMPT":"a kite"}`},
		{"ASCII case-folded duplicate", `{"duration":5,"Duration":10,"prompt":"a kite"}`},
		{"Unicode SimpleFold key long-s", `{"prompt":"a kite","\u017feed":1}`},
		{"Unicode SimpleFold duplicate", `{"prompt":"a kite","seed":1,"\u017feed":2}`},
		{"lone high UTF-16 surrogate", `{"prompt":"hi \uD800"}`},
		{"lone low UTF-16 surrogate", `{"prompt":"hi \uDC00"}`},
		{"reversed UTF-16 surrogate pair", `{"prompt":"hi \uDC00\uD800"}`},
		{"invalid raw UTF-8", "{\"prompt\":\"hi \xff\"}"},
		{"explicit null optional field", `{"prompt":"a kite","duration":null}`},
		{"trailing garbage", `{"prompt":"a kite"} {}`},
	}

	for i, tc := range badGenerateArgs {
		t.Run("generate/"+tc.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{
				"contribution": ToolGenerate,
				"request_id":   fmt.Sprintf("req-strict-%d", i),
				"args":         json.RawMessage(tc.raw),
			})
			if err != nil {
				// Raw invalid UTF-8 cannot be marshaled via json.RawMessage; construct envelope manually.
				raw = []byte(`{"contribution":"` + ToolGenerate + `","request_id":"req-strict-utf8","args":` + tc.raw + `}`)
			}
			_, err = pl.mcpTools(context.Background(), "do", raw)
			if codeOf(err) != "invalid_params" {
				t.Fatalf("generate(%s) err = %v (code %q), want invalid_params", tc.name, err, codeOf(err))
			}
		})
	}

	badCheckArgs := []struct {
		name string
		raw  string
	}{
		{"bare null", `null`},
		{"duplicate id", `{"id":"cgt-1","id":"cgt-2"}`},
		{"case-folded ID", `{"ID":"cgt-1"}`},
		{"lone surrogate in id", `{"id":"\uD800"}`},
		{"explicit null id", `{"id":null}`},
	}
	for _, tc := range badCheckArgs {
		t.Run("check/"+tc.name, func(t *testing.T) {
			raw := []byte(`{"contribution":"` + ToolCheck + `","args":` + tc.raw + `}`)
			_, err := pl.mcpTools(context.Background(), "call", raw)
			if codeOf(err) != "invalid_params" {
				t.Fatalf("check(%s) err = %v (code %q), want invalid_params", tc.name, err, codeOf(err))
			}
		})
	}

	if got := creates.Load(); got != 0 {
		t.Fatalf("invalid strict JSON inputs reached upstream %d times", got)
	}

	// Valid surrogate pair (emoji) and escaped literal backslash-uD800 must remain accepted.
	for i, good := range []string{
		`{"prompt":"kite \uD83D\uDE00"}`,
		`{"prompt":"literal \\uD800 text"}`,
	} {
		text, err := callDoDirect(context.Background(), pl, fmt.Sprintf("req-valid-unicode-%d", i), good)
		if err != nil || !strings.Contains(text, "cgt-1") {
			t.Fatalf("valid JSON %s rejected: text=%q err=%v", good, text, err)
		}
	}
}

func TestStrictJSONConfigAndRPCEnevelopeValidation(t *testing.T) {
	badConfigs := []struct {
		name string
		raw  string
	}{
		{"bare null config", `null`},
		{"duplicate config key", `{"duration":5,"duration":10}`},
		{"case-folded config key", `{"MODEL":"doubao-seedance-2-5-260628"}`},
		{"lone surrogate config", `{"service_url":"https://ark.example/\uD800"}`},
		{"invalid UTF-8 config", "{\"service_url\":\"https://ark.example/\xff\"}"},
	}
	for _, tc := range badConfigs {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseConfig(json.RawMessage(tc.raw)); err == nil {
				t.Fatalf("parseConfig(%s) succeeded, want error", tc.name)
			}
		})
	}

	pl := newDirectPlugin(t, "http://127.0.0.1:1", t.TempDir(), 0)
	if _, err := pl.settings(context.Background(), "check", json.RawMessage(`null`)); codeOf(err) != "invalid_params" {
		t.Fatalf("settings.check(null) = %v, want invalid_params", err)
	}
	if _, err := pl.mcpTools(context.Background(), "do", json.RawMessage(`null`)); codeOf(err) != "invalid_params" {
		t.Fatalf("mcp_tools.do(null) = %v, want invalid_params", err)
	}
	if _, err := pl.mcpTools(context.Background(), "do", json.RawMessage(`{"contribution":"volcvideo_generate_video","request_id":"a","request_id":"b","args":{"prompt":"x"}}`)); codeOf(err) != "invalid_params" {
		t.Fatalf("mcp_tools.do(duplicate request_id) = %v, want invalid_params", err)
	}
}

func TestConcurrentInitAndHandlersRaceFreeAndPreserveInflight(t *testing.T) {
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var creates atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == tasksPath:
			id := creates.Add(1)
			if id == 1 {
				select {
				case entered <- struct{}{}:
				default:
				}
				<-release
			}
			_, _ = fmt.Fprintf(w, `{"id":"cgt-%d","status":"queued"}`, id)
		case r.Method == http.MethodGet && r.URL.Path == modelsPath:
			_, _ = w.Write([]byte(`{"items":[],"total":0}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, tasksPath+"/"):
			id := strings.TrimPrefix(r.URL.Path, tasksPath+"/")
			_, _ = fmt.Fprintf(w, `{"id":%q,"model":"doubao-seedance-2-5-260628","status":"running"}`, id)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	dataDir := t.TempDir()
	pl := newDirectPlugin(t, srv.URL, dataDir, 0)

	// Start an in-flight generate call.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = callDoDirect(context.Background(), pl, "req-reinit-flight", `{"prompt":"waves"}`)
	}()
	<-entered

	// Concurrently re-initialize and invoke UI render, describe, and settings.check.
	cfgRaw, _ := json.Marshal(map[string]any{"wait_seconds": 0, "service_url": srv.URL})
	for i := 0; i < 6; i++ {
		locale := "en"
		if i%2 == 1 {
			locale = ""
		}
		wg.Add(4)
		go func(loc string) {
			defer wg.Done()
			pl.start(&ext.Init{
				InitializeParams: wire.InitializeParams{
					Config:  cfgRaw,
					Secrets: map[string]string{SecretKey: testKey},
					Hub:     wire.HubInfo{Locale: loc},
				},
			}, dataDir)
		}(locale)
		go func() {
			defer wg.Done()
			_, _ = pl.renderStatus(context.Background(), &ext.UIRequest{Locale: "ja"})
		}()
		go func() {
			defer wg.Done()
			raw := []byte(`{"contribution":"` + ToolGenerate + `","args":{"prompt":"waves"}}`)
			_, _ = pl.mcpTools(context.Background(), "describe", raw)
		}()
		go func() {
			defer wg.Done()
			raw, _ := json.Marshal(map[string]any{"config": map[string]any{"service_url": srv.URL}, "secrets": map[string]string{SecretKey: testKey}})
			_, _ = pl.settings(context.Background(), "check", raw)
		}()
	}

	// Send a duplicate request_id while the first CreateTask is still blocked; re-init must NOT have wiped inflight.
	dupDone := make(chan string, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		txt, _ := callDoDirect(context.Background(), pl, "req-reinit-flight", `{"prompt":"waves"}`)
		dupDone <- txt
	}()

	time.Sleep(25 * time.Millisecond)
	close(release)
	wg.Wait()

	if got := creates.Load(); got != 1 {
		t.Fatalf("duplicate request during concurrent re-init created %d tasks, want 1", got)
	}
	if txt := <-dupDone; !strings.Contains(txt, "cgt-1") {
		t.Fatalf("duplicate caller got %q, want cgt-1", txt)
	}
}

func TestReplayRespectsCanceledContextAndControlRequestIDRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			_, _ = w.Write([]byte(`{"id":"cgt-1","status":"queued"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"cgt-1","status":"running"}`))
	}))
	t.Cleanup(srv.Close)

	pl := newDirectPlugin(t, srv.URL, t.TempDir(), 0)

	// Control characters / invalid UTF-8 in request_id must be rejected.
	for _, badID := range []string{"req\r\n1", "req\x001", "req\xff1"} {
		if _, err := pl.generate(context.Background(), badID, json.RawMessage(`{"prompt":"x"}`)); codeOf(err) != "invalid_params" {
			t.Fatalf("generate(%q) = %v, want invalid_params", badID, err)
		}
	}

	// Commit one queued task.
	if _, err := callDoDirect(context.Background(), pl, "req-cancel-replay", `{"prompt":"kite"}`); err != nil {
		t.Fatalf("initial generate: %v", err)
	}

	// Replay with an already-canceled context must fail with timeout rather than returning stale queued success.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := callDoDirect(cctx, pl, "req-cancel-replay", `{"prompt":"kite"}`); codeOf(err) != "timeout" {
		t.Fatalf("canceled replay err = %v (code %q), want timeout", err, codeOf(err))
	}
}

func TestHistoryLoadSanitizesCorruptedAndInvalidEntries(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	corrupt := []Record{
		{ID: "", Model: ark.DefaultModel, Prompt: "empty id", State: ark.StateQueued, CreatedAt: now},
		{ID: "cgt-bad-state", Model: ark.DefaultModel, Prompt: "bad state", State: ark.State("bogus"), CreatedAt: now},
		{ID: "cgt-bad-url", Model: ark.DefaultModel, Prompt: "bad url", State: ark.StateSucceeded, VideoURL: "javascript:alert(1)", CreatedAt: now},
		{ID: "cgt-userinfo-url", Model: ark.DefaultModel, Prompt: "userinfo", State: ark.StateSucceeded, VideoURL: "https://user:pass@cdn.example/v.mp4", CreatedAt: now},
		{ID: "cgt-ok", Model: ark.DefaultModel, Prompt: "first ok", State: ark.StateRunning, CreatedAt: now},
		{ID: "cgt-ok", Model: ark.DefaultModel, Prompt: "duplicate ok", State: ark.StateQueued, CreatedAt: now},
	}
	raw, err := json.Marshal(corrupt)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, historyFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	var h history
	h.load(dir)
	got := h.list()
	if len(got) != 1 || got[0].ID != "cgt-ok" || got[0].Prompt != "first ok" {
		t.Fatalf("history.load kept invalid/duplicate records: %+v", got)
	}

	// Symlinked history.json must be ignored rather than reading arbitrary files outside dataDir.
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte(`[{"id":"cgt-sym","state":"queued"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	symDir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(symDir, historyFile)); err == nil {
		var hs history
		hs.load(symDir)
		if len(hs.list()) != 0 {
			t.Fatalf("history.load followed symlink: %+v", hs.list())
		}
	}
}

func TestPageLocaleValidationMessageAndLinkSafety(t *testing.T) {
	// 1. ValidationError code "prompt_too_long" must resolve to a localized message, never raw "v_prompt_too_long".
	pl := New(log.New(&bytes.Buffer{}, "", 0))
	pl.start(&ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{"wait_seconds":0}`),
			Secrets: map[string]string{SecretKey: testKey},
			Hub:     wire.HubInfo{Locale: "zh-Hans"},
		},
	}, t.TempDir())

	_, err := callDoDirect(context.Background(), pl, "req-long", fmt.Sprintf(`{"prompt":%q}`, strings.Repeat("a", 2001)))
	if err == nil {
		t.Fatal("expected prompt_too_long error")
	}
	if strings.Contains(err.Error(), "v_prompt_too_long") {
		t.Fatalf("untranslated i18n key leaked in error: %q", err.Error())
	}

	// 2. statusView and checkAction must localize {why} in caller's UI locale, not hub's zh-Hans locale.
	plBad := New(log.New(&bytes.Buffer{}, "", 0))
	plBad.start(&ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{"model":"doubao-seedance-2-0-260128","resolution":"1080p","duration":5}`),
			Secrets: map[string]string{SecretKey: testKey},
			Hub:     wire.HubInfo{Locale: "zh-Hans"},
		},
	}, t.TempDir())

	view, err := plBad.renderStatus(context.Background(), &ext.UIRequest{Locale: "en"})
	if err != nil {
		t.Fatal(err)
	}
	viewBytes, _ := json.Marshal(view)
	if !strings.Contains(string(viewBytes), "This model does not make 1080p video.") {
		t.Fatalf("English status view used wrong locale for config_invalid why: %s", string(viewBytes))
	}

	// 3. uiLang(nil) must not panic and must fall back safely.
	if got := pl.uiLang(nil); got != i18n.ZhHans {
		t.Fatalf("uiLang(nil) = %q, want %q", got, i18n.ZhHans)
	}

	// 4. httpsLink must reject empty hostname and embedded credentials.
	for _, badURL := range []string{
		"https://:443/v.mp4",
		"https://user:pass@cdn.example/v.mp4",
		"http://cdn.example/v.mp4",
		"https://cdn.example/v.mp4\n",
	} {
		if httpsLink(badURL) {
			t.Errorf("httpsLink(%q) = true, want false", badURL)
		}
	}

	// 5. hostOf must redact credentials when URL cannot be parsed.
	if got := hostOf("https://alice:demo_pw@192.0.2.5:badport?sig=demo_sig"); strings.Contains(got, "demo_pw") || strings.Contains(got, "demo_sig") {
		t.Fatalf("hostOf leaked credentials: %q", got)
	}

	// 6. describe must not display misleading prompt from duplicate/case-folded JSON.
	dupDesc := pl.describe(json.RawMessage(`{"prompt":"safe","prompt":"evil"}`))
	if strings.Contains(dupDesc, "evil") || strings.Contains(dupDesc, "safe") {
		t.Fatalf("describe trusted duplicate JSON keys: %q", dupDesc)
	}

	// 7. historySection must redact credentials from legacy Error records on disk.
	pl.hist.add(Record{
		ID:     "cgt-legacy-err",
		Model:  ark.DefaultModel,
		Prompt: "sunset",
		State:  ark.StateFailed,
		Error:  "failed with " + testKey + " and https://tos.example/v.mp4?X-Tos-Signature=demo_hist_sig",
	})
	vHist, err := pl.renderStatus(context.Background(), &ext.UIRequest{Locale: "en"})
	if err != nil {
		t.Fatal(err)
	}
	vHistJSON, _ := json.Marshal(vHist)
	if strings.Contains(string(vHistJSON), testKey) || strings.Contains(string(vHistJSON), "demo_hist_sig") {
		t.Fatalf("status view leaked history error secret: %s", string(vHistJSON))
	}
}

func TestLegacyHistoryWithoutFingerprintStillRejectsMismatchedReuse(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	legacy := []Record{{
		ID:         "cgt-legacy-1",
		Model:      ark.DefaultModel,
		Prompt:     "original shot",
		Resolution: ark.DefaultResolution,
		Ratio:      ark.DefaultRatio,
		Duration:   ark.DefaultDuration,
		State:      ark.StateSucceeded,
		VideoURL:   "https://cdn.example/legacy.mp4",
		RequestID:  "req-legacy-1",
		CreatedAt:  now,
		UpdatedAt:  now,
	}}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, historyFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	var creates atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		creates.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	pl := newDirectPlugin(t, srv.URL, dir, 0)
	if _, err := callDoDirect(context.Background(), pl, "req-legacy-1", `{"prompt":"different shot"}`); codeOf(err) != "invalid_params" {
		t.Fatalf("mismatched reuse of legacy record = %v, want invalid_params", err)
	}
	txt, err := callDoDirect(context.Background(), pl, "req-legacy-1", `{"prompt":"original shot"}`)
	if err != nil || !strings.Contains(txt, "cgt-legacy-1") {
		t.Fatalf("matching replay of legacy record = %q, %v", txt, err)
	}
	if got := creates.Load(); got != 0 {
		t.Fatalf("legacy replay hit upstream %d times", got)
	}
}

func TestStrictJSONPropertyRapid(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	pl := newDirectPlugin(t, srv.URL, t.TempDir(), 0)

	rapid.Check(t, func(rt *rapid.T) {
		val := rapid.StringMatching(`[a-z]{1,12}`).Draw(rt, "val")
		choice := rapid.IntRange(0, 3).Draw(rt, "choice")
		var raw string
		switch choice {
		case 0:
			// Duplicate exact key
			raw = fmt.Sprintf(`{"prompt":%q,"prompt":%q}`, val, val+"2")
		case 1:
			// Uppercase/mixed-case key
			raw = fmt.Sprintf(`{"Prompt":%q}`, val)
		case 2:
			// Lone surrogate in range D800-DFFF
			code := rapid.IntRange(0xD800, 0xDFFF).Draw(rt, "surrogate")
			raw = fmt.Sprintf(`{"prompt":"%s\u%04x"}`, val, code)
		case 3:
			// Bare null
			raw = `null`
		}
		env := []byte(`{"contribution":"` + ToolGenerate + `","request_id":"req-prop","args":` + raw + `}`)
		if _, err := pl.mcpTools(context.Background(), "do", env); codeOf(err) != "invalid_params" {
			rt.Fatalf("strict JSON accepted %s: err=%v", raw, err)
		}
	})
}
