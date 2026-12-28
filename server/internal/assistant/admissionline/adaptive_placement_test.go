package admissionline

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestValidateAdaptivePlacement(t *testing.T) {
	const gib = int64(1) << 30
	for _, tc := range []struct {
		name    string
		cfg     *assistantwire.AdaptivePlacementConfig
		wantErr bool
	}{
		{"nil default off", nil, false},
		{"zero value", &assistantwire.AdaptivePlacementConfig{}, false},
		{"enabled zero-config pure relative", &assistantwire.AdaptivePlacementConfig{Enabled: true}, false},
		{"min only", &assistantwire.AdaptivePlacementConfig{Enabled: true, HeavyMinTotalBytes: 16 * gib}, false},
		{"preferred only", &assistantwire.AdaptivePlacementConfig{Enabled: true, HeavyPreferredTotalBytes: 32 * gib}, false},
		{"equal min and preferred", &assistantwire.AdaptivePlacementConfig{Enabled: true, HeavyMinTotalBytes: 32 * gib, HeavyPreferredTotalBytes: 32 * gib}, false},
		{"valid tiers and headroom", &assistantwire.AdaptivePlacementConfig{Enabled: true, HeavyMinTotalBytes: 16 * gib, HeavyPreferredTotalBytes: 48 * gib, HeavyMinHeadroomBytes: 8 * gib}, false},
		{"negative heavy_min_total_bytes", &assistantwire.AdaptivePlacementConfig{Enabled: true, HeavyMinTotalBytes: -1}, true},
		{"negative heavy_preferred_total_bytes", &assistantwire.AdaptivePlacementConfig{Enabled: true, HeavyPreferredTotalBytes: -1}, true},
		{"negative heavy_min_headroom_bytes", &assistantwire.AdaptivePlacementConfig{Enabled: true, HeavyMinHeadroomBytes: -1}, true},
		{"preferred below min rejected even when disabled", &assistantwire.AdaptivePlacementConfig{Enabled: false, HeavyMinTotalBytes: 32 * gib, HeavyPreferredTotalBytes: 16 * gib}, true},
		{"preferred 1 byte below min rejected", &assistantwire.AdaptivePlacementConfig{Enabled: true, HeavyMinTotalBytes: 32 * gib, HeavyPreferredTotalBytes: 32*gib - 1}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateSettings(assistantwire.AdmissionSettings{AdaptivePlacement: tc.cfg})
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateSettings(%+v) err=%v, wantErr=%v", tc.cfg, err, tc.wantErr)
			}
		})
	}
}

func TestDecodeAdmissionSettingsAdaptivePlacementStrictAndOuterCompat(t *testing.T) {
	const gib = int64(1) << 30
	for _, tc := range []struct {
		name     string
		raw      string
		wantErr  bool
		wantOn   bool
		wantMin  int64
		wantPref int64
		wantHead int64
	}{
		{
			name: "omitted with unknown legacy outer field stays compatible",
			raw:  `{"max_claude_procs":4,"legacy_unknown_outer":"kept"}`,
		},
		{
			name: "null adaptive_placement accepted",
			raw:  `{"adaptive_placement":null}`,
		},
		{
			name:   "zero-config enabled adaptive_placement with unknown outer field accepted",
			raw:    `{"legacy_outer":true,"adaptive_placement":{"enabled":true}}`,
			wantOn: true,
		},
		{
			name:     "explicit overrides with unknown outer field accepted",
			raw:      `{"legacy_outer":true,"adaptive_placement":{"enabled":true,"heavy_min_total_bytes":17179869184,"heavy_preferred_total_bytes":34359738368,"heavy_min_headroom_bytes":8589934592}}`,
			wantOn:   true,
			wantMin:  16 * gib,
			wantPref: 32 * gib,
			wantHead: 8 * gib,
		},
		{
			name:    "unknown field inside adaptive_placement rejected",
			raw:     `{"adaptive_placement":{"enabeld":true}}`,
			wantErr: true,
		},
		{
			name:    "unprefixed min_total_bytes rejected inside adaptive_placement",
			raw:     `{"adaptive_placement":{"enabled":true,"min_total_bytes":17179869184}}`,
			wantErr: true,
		},
		{
			name:    "wrong type for adaptive_placement rejected",
			raw:     `{"adaptive_placement":true}`,
			wantErr: true,
		},
		{
			name:    "wrong field type inside adaptive_placement rejected",
			raw:     `{"adaptive_placement":{"enabled":"yes"}}`,
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeAdmissionSettings(json.RawMessage(tc.raw))
			if (err != nil) != tc.wantErr {
				t.Fatalf("DecodeAdmissionSettings(%s) err=%v, wantErr=%v", tc.raw, err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if tc.wantOn {
				ap := got.AdaptivePlacement
				if ap == nil || !ap.Enabled || ap.HeavyMinTotalBytes != tc.wantMin || ap.HeavyPreferredTotalBytes != tc.wantPref || ap.HeavyMinHeadroomBytes != tc.wantHead {
					t.Fatalf("decoded AdaptivePlacement = %+v", ap)
				}
			}
		})
	}
}

func TestAdmissionChangeCardAdaptivePlacement(t *testing.T) {
	const (
		gib       = int64(1) << 30
		sameLines = "No line changes its value; only the way the setting is written does"
	)

	// Changing only adaptive_placement.enabled must never collapse into same_lines and must show "auto"
	// (never a hardcoded 6.0 GiB value).
	onlyEnable := NamedChangeCard(i18n.En,
		assistantwire.AdmissionSettings{},
		assistantwire.AdmissionSettings{AdaptivePlacement: &assistantwire.AdaptivePlacementConfig{Enabled: true}},
		"", nil, nil, nil)
	if strings.Contains(onlyEnable, sameLines) {
		t.Fatalf("enabled-only adaptive_placement proposal collapsed into same_lines:\n%s", onlyEnable)
	}
	for _, want := range []string{"Adaptive workload placement", "off", "on", "auto"} {
		if !strings.Contains(onlyEnable, want) {
			t.Fatalf("approval card missing %q:\n%s", want, onlyEnable)
		}
	}
	if strings.Contains(onlyEnable, "6.0 GiB") {
		t.Fatalf("zero-config adaptive_placement card must not hardcode 6.0 GiB:\n%s", onlyEnable)
	}

	// Changing explicit byte overrides renders both old and new values clearly.
	before := assistantwire.AdmissionSettings{
		AdaptivePlacement: &assistantwire.AdaptivePlacementConfig{Enabled: true, HeavyMinTotalBytes: 16 * gib, HeavyPreferredTotalBytes: 32 * gib, HeavyMinHeadroomBytes: 5 * gib},
	}
	after := assistantwire.AdmissionSettings{
		AdaptivePlacement: &assistantwire.AdaptivePlacementConfig{Enabled: true, HeavyMinTotalBytes: 24 * gib, HeavyPreferredTotalBytes: 64 * gib, HeavyMinHeadroomBytes: 8 * gib},
	}
	paramDiff := NamedChangeCard(i18n.En, before, after, "", nil, nil, nil)
	for _, want := range []string{"16.0 GiB", "32.0 GiB", "5.0 GiB", "24.0 GiB", "64.0 GiB", "8.0 GiB"} {
		if !strings.Contains(paramDiff, want) {
			t.Fatalf("parameter diff card missing %q:\n%s", want, paramDiff)
		}
	}

	// Unchanged adaptive_placement produces no diff line.
	unchanged := NamedChangeCard(i18n.En, after, after, "", nil, nil, nil)
	if strings.Contains(unchanged, "Adaptive workload placement") {
		t.Fatalf("unchanged adaptive_placement rendered as diff:\n%s", unchanged)
	}

	// All three locales render cleanly without placeholders, key leaks, or underscores.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		card := NamedChangeCard(lang, assistantwire.AdmissionSettings{}, after, "", nil, nil, nil)
		if strings.ContainsAny(card, "{}") || strings.Contains(card, "assistant-settings_tool.") || strings.Contains(card, "_") {
			t.Fatalf("locale %s has unfinished adaptive-placement card:\n%s", lang, card)
		}
		for _, tok := range []string{"24.0 GiB", "64.0 GiB", "8.0 GiB"} {
			if !strings.Contains(card, tok) {
				t.Fatalf("locale %s card missing %q:\n%s", lang, tok, card)
			}
		}
		autoCard := NamedChangeCard(lang, assistantwire.AdmissionSettings{},
			assistantwire.AdmissionSettings{AdaptivePlacement: &assistantwire.AdaptivePlacementConfig{Enabled: true}},
			"", nil, nil, nil)
		if strings.ContainsAny(autoCard, "{}") || strings.Contains(autoCard, "assistant-settings_tool.") || strings.Contains(autoCard, "_") {
			t.Fatalf("locale %s has unfinished zero-config adaptive card:\n%s", lang, autoCard)
		}
	}
}

func TestAdaptiveMemoryTotalRefusalClassificationAndLocalization(t *testing.T) {
	const key = "assistant-tasks.admission_memory_total"
	if IsMemoryPressureRefusal(key) {
		t.Fatalf("%s must not be classified as transient memory pressure for idle reclamation", key)
	}
	if !ResourceRefusal(key) {
		t.Fatalf("%s must be classified as a resource refusal", key)
	}
	args := i18n.Args{"total": "16.0 GiB", "limit": "24.0 GiB"}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		got := i18n.T(lang, key, args)
		if got == "" || strings.ContainsAny(got, "{}") || !strings.Contains(got, "16.0 GiB") || !strings.Contains(got, "24.0 GiB") {
			t.Fatalf("locale %s rendered invalid %s text: %q", lang, key, got)
		}
	}
}
