package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestRedactionEncodedAndCorruptDelimitersAcrossAllSurfaces(t *testing.T) {
	cases := []struct {
		name    string
		hubURL  string
		secrets []string
	}{
		{
			name:    "invalid utf8 inside encoded at sign",
			hubURL:  "https://alice:Pass77%4\xff0hub.example.com",
			secrets: []string{"alice", "Pass77"},
		},
		{
			name:    "invalid utf8 after percent in encoded at sign",
			hubURL:  "https://alice:Pass77%\xff40hub.example.com",
			secrets: []string{"alice", "Pass77"},
		},
		{
			name:    "replacement char inside encoded at sign",
			hubURL:  "https://alice:Pass77%4\uFFFD0hub.example.com",
			secrets: []string{"alice", "Pass77"},
		},
		{
			name:    "invalid utf8 inside scheme and encoded at sign",
			hubURL:  "https\xff://alice:Pass77%4\xff0hub.example.com",
			secrets: []string{"alice", "Pass77"},
		},
		{
			name:    "double-encoded at sign",
			hubURL:  "https://alice:Pass77%2540hub.example.com",
			secrets: []string{"alice", "Pass77"},
		},
		{
			name:    "obfuscated double-encoded at sign",
			hubURL:  "https://alice:Pass77%25\u202e40hub.example.com",
			secrets: []string{"alice", "Pass77"},
		},
		{
			name:    "encoded applink query payload",
			hubURL:  "https%3A%2F%2Fhub.example.com%2F%3Ftoken%3DQTok77",
			secrets: []string{"QTok77"},
		},
		{
			name:    "encoded applink lowercase query payload",
			hubURL:  "https%3a%2f%2fhub.example.com%2f%3ftoken%3dQTok77",
			secrets: []string{"QTok77"},
		},
		{
			name:    "encoded applink fragment payload",
			hubURL:  "https%3A%2F%2Fhub.example.com%2F%23access%3DFTok77",
			secrets: []string{"FTok77"},
		},
		{
			name:    "encoded userinfo and encoded query payload",
			hubURL:  "https%3A%2F%2Falice%3APass77%40hub.example.com%2F%3Ftoken%3DQTok77",
			secrets: []string{"alice", "Pass77", "QTok77"},
		},
		{
			name:    "userinfo followed by obfuscated encoded query",
			hubURL:  "https://alice:Pass77@hub.example.com/%3\u202eFtoken=QTok77",
			secrets: []string{"alice", "Pass77", "QTok77"},
		},
		{
			name:    "userinfo followed by obfuscated encoded fragment",
			hubURL:  "https://alice:Pass77@hub.example.com/%2\u200b3frag=FTok77",
			secrets: []string{"alice", "Pass77", "FTok77"},
		},
		{
			name:    "unicode dotted capital I before userinfo and query",
			hubURL:  "https://\u0130alice:Pass77@hub.example.com/?tok=QTok77",
			secrets: []string{"alice", "Pass77", "QTok77"},
		},
		{
			name:    "trailing encoded at sign with empty host",
			hubURL:  "https://alice:Pass77%40",
			secrets: []string{"alice", "Pass77"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := normalizeBase(tc.hubURL)
			if err == nil {
				t.Fatalf("normalizeBase(%q) succeeded, want error", tc.hubURL)
			}
			for _, locale := range []string{"zh-Hans", "en-US"} {
				// Use raw app state assignment when tc.hubURL contains invalid UTF-8
				// (JSON marshaling replaces invalid UTF-8 with U+FFFD).
				a := newApp()
				a.mu.Lock()
				a.cfg = Config{HubURL: tc.hubURL, Path: "/"}
				a.hubURL = strings.TrimSpace(tc.hubURL)
				a.locale = locale
				a.mu.Unlock()

				st := a.status()
				if st["state"] != "error" {
					t.Fatalf("status(%s) state = %v, want error", locale, st["state"])
				}
				statusErr, _ := st["error"].(string)

				view, renderErr := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale}})
				if renderErr != nil {
					t.Fatalf("render(%s): %v", locale, renderErr)
				}
				if checkErr := wire.CheckView(view); checkErr != nil {
					t.Fatalf("CheckView(%s): %v", locale, checkErr)
				}
				viewText := flattenView(view)

				_, toolErr := a.callTool(context.Background(), "feishu_sidebar_link", json.RawMessage(`{}`))
				if toolErr == nil {
					t.Fatalf("callTool(%s) succeeded, want error", locale)
				}

				for _, msg := range []string{err.Error(), statusErr, toolErr.Error()} {
					if !utf8.ValidString(msg) || hasControlChar(msg) {
						t.Errorf("unsafe text in error surface: %q", msg)
					}
				}
				for _, secret := range tc.secrets {
					if strings.Contains(err.Error(), secret) {
						t.Errorf("normalizeBase error leaked %q in %q", secret, err.Error())
					}
					if strings.Contains(statusErr, secret) {
						t.Errorf("status(%s) error leaked %q in %q", locale, secret, statusErr)
					}
					if strings.Contains(viewText, secret) {
						t.Errorf("page(%s) leaked %q in %q", locale, secret, viewText)
					}
					if strings.Contains(toolErr.Error(), secret) {
						t.Errorf("tool(%s) error leaked %q in %q", locale, secret, toolErr.Error())
					}
				}
			}
		})
	}

	// Ordinary invalid URLs without credentials or query/fragment payloads stay intact.
	for _, raw := range []string{
		"ftp://example.com/a",
		"notaurl",
		"https://persona.example.com:0",
		"https://persona.example.com:99999",
	} {
		if got := sanitizeBadBase(raw); got != raw {
			t.Errorf("sanitizeBadBase(%q) = %q, want unchanged", raw, got)
		}
	}
}

func TestStrictJSONRejectsSurrogatesInvalidUTF8DuplicatesAndCaseFold(t *testing.T) {
	a := testApp(t, `{"hub_url":"https://persona.example.com","path":"/j/default"}`)

	t.Run("callTool rejects malformed strict JSON inputs", func(t *testing.T) {
		badArgs := []struct {
			name string
			raw  []byte
		}{
			{"lone high surrogate", []byte(`{"path":"/j/\uD800"}`)},
			{"lone low surrogate", []byte(`{"path":"/j/\uDC00"}`)},
			{"reversed surrogate pair", []byte(`{"path":"/j/\uDC00\uD800"}`)},
			{"high surrogate followed by ascii", []byte(`{"path":"/j/\uD800abc"}`)},
			{"raw invalid utf8", []byte("{\"path\":\"/j/\xff\"}")},
			{"duplicate path key", []byte(`{"path":"/j/safe","path":"/j/other"}`)},
			{"case-folded Path key", []byte(`{"Path":"/j/other"}`)},
			{"case-folded PATH key", []byte(`{"PATH":"/j/other"}`)},
			{"unknown field", []byte(`{"path":"/j/safe","extra":"x"}`)},
			{"non-object array", []byte(`[]`)},
			{"trailing json value", []byte(`{"path":"/j/safe"} {}`)},
		}
		for _, tc := range badArgs {
			t.Run(tc.name, func(t *testing.T) {
				if text, err := a.callTool(context.Background(), "feishu_sidebar_link", json.RawMessage(tc.raw)); err == nil {
					t.Errorf("callTool(%s) succeeded with %q, want error", tc.name, text)
				}
			})
		}
	})

	t.Run("callTool accepts valid surrogate pair and escaped literal backslash", func(t *testing.T) {
		// Valid surrogate pair \uD83D\uDE00 (grinning face emoji)
		text, err := a.callTool(context.Background(), "feishu_sidebar_link", json.RawMessage(`{"path":"/j/\uD83D\uDE00"}`))
		if err != nil || !strings.Contains(text, "%F0%9F%98%80") {
			t.Fatalf("callTool valid surrogate pair = (%q, %v)", text, err)
		}
		// Unknown tool checked before args decoding.
		_, err = a.callTool(context.Background(), "nope", json.RawMessage(`"not-an-object"`))
		if err == nil || !strings.Contains(err.Error(), "没有工具") {
			t.Fatalf("unknown tool with bad args err = %v, want unknown-tool error", err)
		}
	})

	t.Run("connector rejects duplicates, case-fold, surrogates, invalid utf8, and deep nesting", func(t *testing.T) {
		deep := strings.Repeat(`{"a":`, 70) + `1` + strings.Repeat(`}`, 70)
		badParams := []struct {
			name   string
			method string
			raw    []byte
		}{
			{"duplicate contribution bypass", "status", []byte(`{"contribution":"other","contribution":"feishu"}`)},
			{"case-folded Contribution", "status", []byte(`{"Contribution":"other"}`)},
			{"case-folded Name", "tools.call", []byte(`{"Name":"feishu_sidebar_link"}`)},
			{"case-folded Args", "tools.call", []byte(`{"name":"feishu_sidebar_link","Args":{}}`)},
			{"duplicate name", "tools.call", []byte(`{"name":"nope","name":"feishu_sidebar_link"}`)},
			{"lone surrogate in args", "tools.call", []byte(`{"contribution":"feishu","name":"feishu_sidebar_link","args":{"path":"/j/\uD800"}}`)},
			{"raw invalid utf8 in contribution", "status", []byte("{\"contribution\":\"feishu\xff\"}")},
			{"excessive nesting depth", "status", []byte(`{"contribution":"feishu","extra":` + deep + `}`)},
			{"trailing token", "status", []byte(`{"contribution":"feishu"} true`)},
		}
		for _, tc := range badParams {
			t.Run(tc.name, func(t *testing.T) {
				if res, err := a.connector(context.Background(), tc.method, json.RawMessage(tc.raw)); err == nil {
					t.Errorf("connector(%s, %s) succeeded with %#v, want error", tc.method, tc.name, res)
				}
			})
		}

		// Additive unknown envelope field and escaped literal backslash before uD800 remain allowed.
		res, err := a.connector(context.Background(), "status", json.RawMessage(`{"contribution":"feishu","future_field":{"k":"v","escaped":"\\uD800"}}`))
		if err != nil {
			t.Fatalf("connector additive unknown field failed: %v", err)
		}
		if m, _ := res.(map[string]any); m["state"] != "ok" {
			t.Fatalf("connector additive status = %#v", res)
		}
	})

	t.Run("init enforces strict JSON config and accepts whitespace/null/additive fields", func(t *testing.T) {
		badConfigs := []struct {
			name string
			raw  []byte
		}{
			{"lone high surrogate in hub_url", []byte(`{"hub_url":"https://persona.example.com/\uD800"}`)},
			{"lone low surrogate in path", []byte(`{"hub_url":"https://persona.example.com","path":"/j/\uDC00"}`)},
			{"raw invalid utf8 in hub_url", []byte("{\"hub_url\":\"https://persona.example.com/\xff\"}")},
			{"duplicate hub_url", []byte(`{"hub_url":"https://a.example.com","hub_url":"https://b.example.com"}`)},
			{"case-folded Hub_Url", []byte(`{"Hub_Url":"https://b.example.com"}`)},
			{"case-folded Path", []byte(`{"hub_url":"https://persona.example.com","Path":"/j/a"}`)},
			{"non-object array", []byte(`[]`)},
			{"trailing token", []byte(`{"hub_url":"https://persona.example.com"} {}`)},
		}
		for _, tc := range badConfigs {
			t.Run(tc.name, func(t *testing.T) {
				b := testApp(t, `{"hub_url":"https://keep.example.com","path":"/j/keep"}`)
				_, err := b.init(context.Background(), &ext.Init{
					InitializeParams: wire.InitializeParams{Config: json.RawMessage(tc.raw)},
				}, nil)
				if err == nil {
					t.Errorf("init(%s) succeeded, want error", tc.name)
				}
				if hubURL, path, _ := b.snapshot(); hubURL != "https://keep.example.com" || path != "/j/keep" {
					t.Errorf("failed init(%s) mutated state to (%q, %q)", tc.name, hubURL, path)
				}
			})
		}

		// Whitespace-only, padded null, escaped literal backslash before uD800, and additive future keys work.
		for _, tc := range []struct {
			name    string
			raw     string
			wantHub string
		}{
			{"whitespace config", "   ", ""},
			{"padded null config", " null ", ""},
			{"additive config key", `{"hub_url":"https://persona.example.com","future_flag":true}`, "https://persona.example.com"},
			{"valid surrogate pair in path", `{"hub_url":"https://persona.example.com","path":"/j/\uD83D\uDE00"}`, "https://persona.example.com"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				b := newApp()
				if _, err := b.init(context.Background(), &ext.Init{
					InitializeParams: wire.InitializeParams{Config: json.RawMessage(tc.raw)},
				}, nil); err != nil {
					t.Fatalf("init(%s) failed: %v", tc.name, err)
				}
				if hubURL, _, _ := b.snapshot(); hubURL != tc.wantHub {
					t.Fatalf("init(%s) hubURL = %q, want %q", tc.name, hubURL, tc.wantHub)
				}
			})
		}
	})
}

type cancelAfterFirstCheckCtx struct {
	context.Context
	checkedOnce sync.Once
	checkedCh   chan struct{}
	canceled    atomic.Bool
}

func (c *cancelAfterFirstCheckCtx) Err() error {
	if c.canceled.Load() {
		return context.Canceled
	}
	c.checkedOnce.Do(func() { close(c.checkedCh) })
	return nil
}

func TestInitLockWaitCancellationDoesNotOverwriteState(t *testing.T) {
	a := testApp(t, `{"hub_url":"https://persona.example.com","path":"/j/keep"}`)
	fCtx := &cancelAfterFirstCheckCtx{
		Context:   context.Background(),
		checkedCh: make(chan struct{}),
	}
	other := &ext.Init{InitializeParams: wire.InitializeParams{
		Config: json.RawMessage(`{"hub_url":"https://changed.example.com","path":"/j/changed"}`),
		Hub:    wire.HubInfo{Locale: "en-US"},
	}}

	a.mu.Lock()
	errCh := make(chan error, 1)
	go func() {
		_, err := a.init(fCtx, other, nil)
		errCh <- err
	}()

	<-fCtx.checkedCh
	fCtx.canceled.Store(true)
	a.mu.Unlock()

	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("init after lock-wait cancellation = %v, want context.Canceled", err)
	}
	if hubURL, path, locale := a.snapshot(); hubURL != "https://persona.example.com" || path != "/j/keep" || locale != "" {
		t.Fatalf("lock-wait cancelled init mutated snapshot to (%q, %q, %q)", hubURL, path, locale)
	}
}

func TestNilContextDoesNotPanic(t *testing.T) {
	a := testApp(t, `{"hub_url":"https://persona.example.com","path":"/j/keep"}`)
	var nilCtx context.Context
	if _, err := a.init(nilCtx, &ext.Init{InitializeParams: wire.InitializeParams{
		Config: json.RawMessage(`{"hub_url":"https://persona.example.com","path":"/j/keep"}`),
	}}, nil); err != nil {
		t.Fatalf("init(nilCtx): %v", err)
	}
	if _, err := a.connector(nilCtx, "status", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("connector(nilCtx): %v", err)
	}
	if _, err := a.callTool(nilCtx, "feishu_sidebar_link", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("callTool(nilCtx): %v", err)
	}
	if v, err := a.render(nilCtx, req(3)); err != nil || v == nil {
		t.Fatalf("render(nilCtx) = (%v, %v)", v, err)
	}
	if res, err := a.action(nilCtx, req(3)); err != nil || res == nil || res.View == nil {
		t.Fatalf("action(nilCtx) = (%v, %v)", res, err)
	}
}

func TestPageFallsBackToInitHubLocaleWhenRequestLocaleEmpty(t *testing.T) {
	cfg, _ := json.Marshal(Config{HubURL: "https://persona.example.com", Path: "/j/chat-1"})
	a := newApp()
	if _, err := a.init(context.Background(), &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config: cfg,
			Hub:    wire.HubInfo{Locale: "en-US"},
		},
	}, nil); err != nil {
		t.Fatal(err)
	}

	// Empty request locale and nil request must fall back to Hub.Locale ("en-US").
	for _, r := range []*ext.UIRequest{nil, req(3)} {
		v, err := a.render(context.Background(), r)
		if err != nil {
			t.Fatalf("render(%v): %v", r, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("CheckView(%v): %v", r, err)
		}
		if v.Title != "Feishu Sidebar" || containsHan(flattenView(v)) {
			t.Fatalf("render(%v) ignored Hub.Locale en-US:\n%s", r, flattenView(v))
		}
		act, err := a.action(context.Background(), r)
		if err != nil {
			t.Fatalf("action(%v): %v", r, err)
		}
		if act.View.Title != "Feishu Sidebar" || containsHan(flattenView(act.View)) {
			t.Fatalf("action(%v) ignored Hub.Locale en-US:\n%s", r, flattenView(act.View))
		}
	}

	// Explicit request locale still overrides Hub.Locale.
	vZh, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans"}})
	if err != nil {
		t.Fatal(err)
	}
	if vZh.Title != "飞书侧边栏" {
		t.Fatalf("explicit zh-Hans request title = %q, want 飞书侧边栏", vZh.Title)
	}
}

func TestRapidRedactionEncodedAndCorruptDelimiters(t *testing.T) {
	var hitsInvalidUTF8, hitsReplacement, hitsDoubleAt, hitsEncodedQuery, hitsEncodedFrag, hitsOrdinary int
	rapid.Check(t, func(rt *rapid.T) {
		user := "U" + rapid.StringMatching(`[A-Za-z0-9]{6,10}`).Draw(rt, "user")
		pass := "P" + rapid.StringMatching(`[A-Za-z0-9]{6,10}`).Draw(rt, "pass")
		qTok := "Q" + rapid.StringMatching(`[A-Za-z0-9]{6,10}`).Draw(rt, "qTok")
		mode := rapid.IntRange(0, 5).Draw(rt, "mode")
		br := rapid.SampledFrom([]string{"", " ", "\t", "\u202e", "\u200b", "\xff", "\uFFFD"}).Draw(rt, "br")

		var raw string
		var secrets []string
		switch mode {
		case 0:
			hitsInvalidUTF8++
			raw = "https://" + user + ":" + pass + "%4\xff0hub.example.com"
			secrets = []string{user, pass}
		case 1:
			hitsReplacement++
			raw = "https://" + user + ":" + pass + "%4\uFFFD0hub.example.com"
			secrets = []string{user, pass}
		case 2:
			hitsDoubleAt++
			raw = "https://" + user + ":" + pass + "%25" + br + "40hub.example.com"
			secrets = []string{user, pass}
		case 3:
			hitsEncodedQuery++
			qDelim := rapid.SampledFrom([]string{"%3" + br + "F", "%3" + br + "f"}).Draw(rt, "qDelim")
			raw = "https%3A%2F%2Fhub.example.com%2F" + qDelim + "token%3D" + qTok
			secrets = []string{qTok}
		case 4:
			hitsEncodedFrag++
			raw = "https://" + user + ":" + pass + "@hub.example.com/%2" + br + "3access=" + qTok
			secrets = []string{user, pass, qTok}
		default:
			hitsOrdinary++
			raw = "ftp://example.com/" + user
			if got := sanitizeBadBase(raw); got != raw {
				rt.Fatalf("ordinary invalid URL changed: got %q, want %q", got, raw)
			}
			return
		}

		_, err := normalizeBase(raw)
		if err == nil {
			rt.Fatalf("normalizeBase(%q) succeeded", raw)
		}
		got := sanitizeBadBase(raw)
		for _, out := range []string{err.Error(), got} {
			if !utf8.ValidString(out) || hasControlChar(out) {
				rt.Fatalf("unsafe output %q for raw %q", out, raw)
			}
			for _, sec := range secrets {
				if strings.Contains(out, sec) {
					rt.Fatalf("raw %q leaked %q in %q", raw, sec, out)
				}
			}
		}
	})
	if hitsInvalidUTF8 == 0 || hitsReplacement == 0 || hitsDoubleAt == 0 || hitsEncodedQuery == 0 || hitsEncodedFrag == 0 || hitsOrdinary == 0 {
		t.Fatalf("anti-vacuity failed: invalidUTF8=%d replacement=%d doubleAt=%d encodedQuery=%d encodedFrag=%d ordinary=%d",
			hitsInvalidUTF8, hitsReplacement, hitsDoubleAt, hitsEncodedQuery, hitsEncodedFrag, hitsOrdinary)
	}
}

func TestRapidStrictJSONBoundaries(t *testing.T) {
	a := testApp(t, `{"hub_url":"https://persona.example.com","path":"/j/default"}`)
	var hitsValid, hitsDup, hitsCaseFold, hitsLoneSurr, hitsValidPair, hitsInvalidUTF8, hitsAdditive int
	rapid.Check(t, func(rt *rapid.T) {
		seg := rapid.StringMatching(`[a-z0-9]{2,8}`).Draw(rt, "seg")
		mode := rapid.IntRange(0, 6).Draw(rt, "mode")
		switch mode {
		case 0:
			hitsValid++
			raw := fmt.Sprintf(`{"path":"/j/%s"}`, seg)
			if _, err := a.callTool(context.Background(), "feishu_sidebar_link", json.RawMessage(raw)); err != nil {
				rt.Fatalf("valid callTool(%s) failed: %v", raw, err)
			}
		case 1:
			hitsDup++
			raw := fmt.Sprintf(`{"path":"/j/%s","path":"/j/%s2"}`, seg, seg)
			if _, err := a.callTool(context.Background(), "feishu_sidebar_link", json.RawMessage(raw)); err == nil {
				rt.Fatalf("duplicate key callTool(%s) succeeded", raw)
			}
		case 2:
			hitsCaseFold++
			key := rapid.SampledFrom([]string{"Path", "PATH", "pAtH"}).Draw(rt, "key")
			raw := fmt.Sprintf(`{%q:"/j/%s"}`, key, seg)
			if _, err := a.callTool(context.Background(), "feishu_sidebar_link", json.RawMessage(raw)); err == nil {
				rt.Fatalf("case-folded key callTool(%s) succeeded", raw)
			}
		case 3:
			hitsLoneSurr++
			surr := rapid.SampledFrom([]string{`\uD800`, `\uDBFF`, `\uDC00`, `\uDFFF`, `\uDC00\uD800`}).Draw(rt, "surr")
			raw := fmt.Sprintf(`{"path":"/j/%s%s"}`, seg, surr)
			if _, err := a.callTool(context.Background(), "feishu_sidebar_link", json.RawMessage(raw)); err == nil {
				rt.Fatalf("lone surrogate callTool(%s) succeeded", raw)
			}
		case 4:
			hitsValidPair++
			raw := fmt.Sprintf(`{"path":"/j/%s\uD83D\uDE00"}`, seg)
			if text, err := a.callTool(context.Background(), "feishu_sidebar_link", json.RawMessage(raw)); err != nil || !strings.Contains(text, "%F0%9F%98%80") {
				rt.Fatalf("valid surrogate pair callTool(%s) = (%q, %v)", raw, text, err)
			}
		case 5:
			hitsInvalidUTF8++
			raw := []byte(fmt.Sprintf("{\"path\":\"/j/%s\xff\"}", seg))
			if _, err := a.callTool(context.Background(), "feishu_sidebar_link", json.RawMessage(raw)); err == nil {
				rt.Fatalf("invalid UTF-8 callTool(%q) succeeded", raw)
			}
		default:
			hitsAdditive++
			raw := fmt.Sprintf(`{"contribution":"feishu","extra_%s":true}`, seg)
			if _, err := a.connector(context.Background(), "status", json.RawMessage(raw)); err != nil {
				rt.Fatalf("additive connector(%s) failed: %v", raw, err)
			}
		}
	})
	if hitsValid == 0 || hitsDup == 0 || hitsCaseFold == 0 || hitsLoneSurr == 0 || hitsValidPair == 0 || hitsInvalidUTF8 == 0 || hitsAdditive == 0 {
		t.Fatalf("anti-vacuity failed: valid=%d dup=%d caseFold=%d loneSurr=%d validPair=%d invalidUTF8=%d additive=%d",
			hitsValid, hitsDup, hitsCaseFold, hitsLoneSurr, hitsValidPair, hitsInvalidUTF8, hitsAdditive)
	}
}
