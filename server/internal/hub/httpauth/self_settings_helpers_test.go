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
	var updated int
	read := func(context.Context) (i18n.Lang, error) { return current, nil }
	write := func(_ context.Context, next i18n.Lang) (bool, error) {
		if current == next {
			return false, nil
		}
		current = next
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
	_, apply, err := set(t.Context(), json.RawMessage(`"en"`))
	if err != nil || apply != nil {
		t.Fatalf("unchanged locale = applyNil:%v, %v", apply == nil, err)
	}
	summary, apply, err := set(t.Context(), json.RawMessage(`"zh-Hans"`))
	if err != nil || apply == nil || !strings.Contains(summary, "zh-Hans") {
		t.Fatalf("set zh-Hans = %q, %v", summary, err)
	}
	if _, err := apply(t.Context()); err != nil || current != i18n.ZhHans || updated != 1 {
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
