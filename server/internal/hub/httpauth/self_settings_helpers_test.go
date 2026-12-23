package httpauth_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestAccountLanguageSelfSettingHelpers(t *testing.T) {
	current := i18n.En
	configured := false
	var updated int
	read := func(context.Context) (i18n.Lang, bool, error) { return current, configured, nil }
	write := func(_ context.Context, next i18n.Lang) (bool, error) {
		if configured && current == next {
			return false, nil
		}
		current = next
		configured = true
		return true, nil
	}
	get := httpauth.AccountLanguageGet(read)
	set := httpauth.AccountLanguageSet(func() i18n.Lang { return i18n.En }, read, write, func() { updated++ })

	if got, err := get(t.Context()); err != nil || got != "en" {
		t.Fatalf("get = %q, %v", got, err)
	}
	if _, _, err := set(t.Context(), json.RawMessage(`"fr"`)); err == nil {
		t.Fatal("unsupported locale should fail closed")
	}
	// When configured=false and effective locale already equals next, set MUST still persist it.
	_, apply, err := set(t.Context(), json.RawMessage(`"en"`))
	if err != nil || apply == nil {
		t.Fatalf("unconfigured matching locale must still persist: applyNil=%v err=%v", apply == nil, err)
	}
	if _, err := apply(t.Context()); err != nil || !configured || updated != 1 {
		t.Fatalf("apply unconfigured matching locale = %v configured=%v updated=%d", err, configured, updated)
	}
	// Once configured=true, setting the same locale is a no-op.
	_, apply, err = set(t.Context(), json.RawMessage(`"en"`))
	if err != nil || apply != nil {
		t.Fatalf("configured unchanged locale = applyNil:%v, %v", apply == nil, err)
	}
	summary, apply, err := set(t.Context(), json.RawMessage(`"zh-Hans"`))
	if err != nil || apply == nil || !strings.Contains(summary, "zh-Hans") {
		t.Fatalf("set zh-Hans = %q, %v", summary, err)
	}
	if _, err := apply(t.Context()); err != nil || current != i18n.ZhHans || updated != 2 {
		t.Fatalf("apply = %v current=%s updated=%d", err, current, updated)
	}
}

func TestManualReadSelfSettingHelpers(t *testing.T) {
	manual := false
	read := func(context.Context) (bool, error) { return manual, nil }
	write := func(_ context.Context, next bool) error { manual = next; return nil }
	get := httpauth.ManualReadGet(read)
	set := httpauth.ManualReadSet(func() i18n.Lang { return i18n.En }, read, write)

	if got, err := get(t.Context()); err != nil || got != "false" {
		t.Fatalf("get = %q, %v", got, err)
	}
	if _, _, err := set(t.Context(), json.RawMessage(`"yes"`)); err == nil {
		t.Fatal("non-boolean should fail closed")
	}
	_, apply, err := set(t.Context(), json.RawMessage(`true`))
	if err != nil || apply == nil {
		t.Fatalf("set true = applyNil:%v, %v", apply == nil, err)
	}
	if _, err := apply(t.Context()); err != nil || !manual {
		t.Fatalf("apply = %v manual=%v", err, manual)
	}
}
