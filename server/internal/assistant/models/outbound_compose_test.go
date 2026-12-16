package models

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestOutboundComposeModelSlotInheritsFromKBAndCanOverride(t *testing.T) {
	if !OwnModelRecord(PurposeOutboundCompose) {
		t.Fatalf("OwnModelRecord(%q) = false, want true", PurposeOutboundCompose)
	}
	if got := ModelRecordKey(PurposeOutboundCompose); got != "model_config.outbound.compose" {
		t.Fatalf("ModelRecordKey(%q) = %q, want model_config.outbound.compose", PurposeOutboundCompose, got)
	}
	if slices.Contains(ModelConfigIDs, PurposeOutboundCompose) {
		t.Fatalf("%q must not be added to legacy ModelConfigIDs", PurposeOutboundCompose)
	}

	s, _, _ := modelService(t)
	ctx := context.Background()
	putLaunchers(t, s, apiProviderL1(t, s, "fast", "messages"), apiProviderL1(t, s, "compose", "messages"))
	if w := modelRequest(s, http.MethodPatch, "kb", `{"revision":0,"provider":"launcher.fast"}`); w.Code != http.StatusOK {
		t.Fatalf("Processing's provider: %d %s", w.Code, w.Body.String())
	}

	purpose := assistantwire.PurposeOutboundCompose
	provider := func(id string) string {
		t.Helper()
		b, err := s.ResolveModel(ctx, id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		return b.Provider
	}

	// Inherits from Processing (kb) by default.
	if got := provider(purpose); got != "launcher.fast" {
		t.Fatalf("with nothing saved outbound.compose runs on %q, want kb's launcher.fast", got)
	}
	if p := purposeOf(t, s, purpose); !slices.Contains(p.Fields, "provider") || !slices.Contains(p.Fields, "model") || p.CategoryID != "kb" {
		t.Fatalf("outbound.compose is not offered as an independent child under kb: %+v", p)
	}

	// Independent override does not move Processing (kb) or sibling kb uses.
	if w := modelRequest(s, http.MethodPatch, purpose, `{"revision":0,"provider":"launcher.compose","model":"compose-v1"}`); w.Code != http.StatusOK {
		t.Fatalf("outbound.compose override: %d %s", w.Code, w.Body.String())
	}
	if b, _ := s.ResolveModel(ctx, purpose); b.Provider != "launcher.compose" || b.Model != "compose-v1" {
		t.Fatalf("outbound.compose runs on %+v, want launcher.compose / compose-v1", b)
	}
	for _, sibling := range []string{"kb", "inbox.draft", PurposeSuggestNext} {
		if got := provider(sibling); got != "launcher.fast" {
			t.Fatalf("%s moved with outbound.compose: %q", sibling, got)
		}
	}

	// Resetting follows Processing (kb) again.
	if w := modelRequest(s, http.MethodPatch, purpose, `{"revision":1,"provider":null}`); w.Code != http.StatusOK {
		t.Fatalf("reset outbound.compose: %d %s", w.Code, w.Body.String())
	}
	if got := provider(purpose); got != "launcher.fast" {
		t.Fatalf("after reset outbound.compose runs on %q, want kb's launcher.fast", got)
	}
}

func TestOutboundComposeModelPurposeTrilingualI18nAndNoBrands(t *testing.T) {
	forbiddenBrands := []string{"claude", "opus", "sonnet", "haiku", "fable", "gpt", "gemini", "openai", "anthropic"}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		name := PurposeName(lang, PurposeOutboundCompose)
		desc := PurposeDescription(lang, PurposeOutboundCompose)
		if strings.TrimSpace(name) == "" || strings.Contains(name, "name_outbound_compose") {
			t.Errorf("lang=%s missing PurposeName: %q", lang, name)
		}
		if strings.TrimSpace(desc) == "" || strings.Contains(desc, "desc_outbound_compose") {
			t.Errorf("lang=%s missing PurposeDescription: %q", lang, desc)
		}
		low := strings.ToLower(name + " " + desc)
		for _, brand := range forbiddenBrands {
			if strings.Contains(low, brand) {
				t.Errorf("lang=%s outbound.compose copy must not mention model brand %q: name=%q desc=%q", lang, brand, name, desc)
			}
		}
	}
	if strings.Contains(PurposeName(i18n.Ja, PurposeOutboundCompose), "社外向け") {
		t.Errorf("ja name_outbound_compose should not restrict wording to 社外向け: %q", PurposeName(i18n.Ja, PurposeOutboundCompose))
	}
}
