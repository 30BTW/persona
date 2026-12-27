package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestNewUserCopyHasThreeLanguages(t *testing.T) {
	for _, locale := range []string{"zh-Hans", "en", "ja"} {
		c := copyFor(locale)
		values := []string{
			c.configInvalid,
			c.configUnsafeText,
			c.configTooManyPlaces,
			c.keyInvalidInit,
			c.keyInvalidSettings,
			c.settingsInvalid,
			c.paramsInvalid,
			c.argsInvalid,
		}
		for i, value := range values {
			if strings.TrimSpace(value) == "" {
				t.Fatalf("%s copy %d is empty", locale, i)
			}
			if hasUnsafeText(value) {
				t.Fatalf("%s copy %d contains unsafe text: %q", locale, i, value)
			}
		}
	}

	cases := map[string]string{
		"":      "zh-Hans",
		"zh-CN": "zh-Hans",
		"en-US": "en",
		"ja-JP": "ja",
		"fr-FR": "en",
	}
	for input, want := range cases {
		if got := normalizeLocale(input); got != want {
			t.Fatalf("normalizeLocale(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestNewValidationMessagesFollowHubLocale(t *testing.T) {
	for _, locale := range []string{"en", "ja"} {
		t.Run(locale+" init config", func(t *testing.T) {
			a := newApp()
			a.probe = false
			in := auditInitParams(testKey, t.TempDir())
			in.Hub.Locale = locale
			in.InitializeParams.Config = json.RawMessage(`{"home":"a\u0000b"}`)

			_, err := a.init(context.Background(), in, nil)
			if err == nil {
				t.Fatal("unsafe config was accepted")
			}
			if !strings.Contains(err.Error(), copyFor(locale).configUnsafeText) {
				t.Fatalf("error %q does not contain %q", err.Error(), copyFor(locale).configUnsafeText)
			}
		})

		t.Run(locale+" settings key", func(t *testing.T) {
			a := newApp()
			a.probe = false
			in := auditInitParams(testKey, t.TempDir())
			in.Hub.Locale = locale
			if _, err := a.init(context.Background(), in, nil); err != nil {
				t.Fatal(err)
			}

			out, err := a.settings(context.Background(), "check", json.RawMessage(
				`{"secrets":{"api_key":"bad key"}}`))
			if err != nil {
				t.Fatal(err)
			}
			result, ok := out.(map[string]any)
			if !ok || result["ok"] != false {
				t.Fatalf("settings result = %#v", out)
			}
			if got := result["error"]; got != copyFor(locale).keyInvalidSettings {
				t.Fatalf("error = %v, want %q", got, copyFor(locale).keyInvalidSettings)
			}
		})
	}
}

func TestToolValidationMessagesFollowClientLocaleAndViewChecks(t *testing.T) {
	f := newFake(t)
	a, _ := testApp(t, f)
	a.client.locale = "en"

	_, err := a.callTool(context.Background(), "amap_search", []byte(`{"keywords":"x\u0000"}`))
	if err == nil || !strings.Contains(err.Error(), copyFor("en").argsInvalid) {
		t.Fatalf("control character error = %v, want localized args error", err)
	}

	a.client.locale = "ja"
	_, err = a.callTool(context.Background(), "amap_search", []byte(`{"unknown":1}`))
	if err == nil || !strings.Contains(err.Error(), copyFor("ja").paramsInvalid) {
		t.Fatalf("unknown key error = %v, want localized parameter error", err)
	}

	view, err := a.renderCard(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(view); err != nil {
		t.Fatalf("rendered card failed view check: %v", err)
	}
}
