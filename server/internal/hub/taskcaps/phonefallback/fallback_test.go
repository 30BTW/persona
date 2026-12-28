package phonefallback

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestActiveIOSFallbackCredsFiltersNonIPhoneAndRevoked(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	revokedAt := now.Add(-time.Minute)
	expiredAt := now.Add(-time.Second)
	futureAt := now.Add(time.Hour)

	tokens := []db.DeviceToken{
		{ID: "dev_iphone_1", Role: "full", ExpiresAt: &futureAt},
		{ID: "dev_iphone_legacy", Role: "full"},
		{ID: "dev_ipad", Role: "full"},
		{ID: "dev_ipad_push", Role: "full"},
		{ID: "dev_android", Role: "full"},
		{ID: "dev_revoked_db", Role: "full", RevokedAt: &revokedAt},
		{ID: "dev_revoked_mem", Role: "full"},
		{ID: "dev_expired", Role: "full", ExpiresAt: &expiredAt},
		{ID: "dev_answer", Role: "answer"},
		{ID: "dev_readonly", Role: "readonly"},
		{ID: "dev_web", Role: "full"},
	}

	clientOS := map[string]string{
		"dev_iphone_1":    "iOS",
		"dev_ipad":        "iPadOS",
		"dev_android":     "Android",
		"dev_revoked_db":  "iOS",
		"dev_revoked_mem": "iOS",
		"dev_expired":     "iOS",
		"dev_answer":      "iOS",
		"dev_readonly":    "iOS",
		"dev_web":         "macOS",
	}
	pushPad := map[string]bool{"dev_ipad_push": true}
	regs := []db.PhoneToolRegistration{
		{CredentialID: "dev_iphone_legacy", Tools: []proto.Tool{{Name: "phone_health_summary"}}},
		{CredentialID: "dev_ipad_push", Tools: []proto.Tool{{Name: "phone_health_summary"}}},
	}

	records := CollectDeviceRecords(
		tokens, true, now,
		func(id string) bool { return id == "dev_revoked_mem" },
		clientOS, nil, pushPad, regs, nil,
	)
	got := ActiveIOSFallbackCreds(records)
	want := []string{"dev_iphone_1", "dev_iphone_legacy"}
	if !slices.Equal(got, want) {
		t.Fatalf("ActiveIOSFallbackCreds = %v, want %v", got, want)
	}
}

func TestFailureEnvelopesAndProtoToolResultIsolation(t *testing.T) {
	pResp := PrimaryOfflineResponse("primary away", "dev_primary", []string{"dev_primary"}, true)
	if pResp.Fallback == nil || pResp.Fallback.FailureKind != assistantwire.PhoneFallbackPrimaryOffline || pResp.Fallback.PrimaryCred != "dev_primary" {
		t.Fatalf("unexpected primary offline envelope: %+v", pResp.Fallback)
	}

	tResp := TimeoutResponse("phone_health_summary", nil, false, "dev_primary", []string{"dev_primary", "dev_backup"}, true)
	if tResp.Fallback == nil || tResp.Fallback.FailureKind != assistantwire.PhoneFallbackTimeout || tResp.Fallback.PrimaryCred != "dev_primary" {
		t.Fatalf("primary timeout must propagate PrimaryCred: %+v", tResp.Fallback)
	}

	// Verify proto.ToolResult carries zero fallback/internal diagnostic fields when marshaled for nodes/transcripts.
	raw, err := json.Marshal(pResp.Result)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"fallback", "failure_kind", "primary_cred", "active_ios_fallback_creds"} {
		if _, exists := decoded[forbidden]; exists {
			t.Fatalf("proto.ToolResult leaked private field %q: %s", forbidden, string(raw))
		}
	}

	if d := DisabledResponse("off"); d.Fallback.FailureKind != assistantwire.PhoneFallbackDisabled {
		t.Fatalf("disabled kind = %q", d.Fallback.FailureKind)
	}
	if n := NotOfferedResponse("off"); n.Fallback.FailureKind != assistantwire.PhoneFallbackNotOffered {
		t.Fatalf("not_offered kind = %q", n.Fallback.FailureKind)
	}
	if i := NoIOSDeviceResponse("ipad"); i.Fallback.FailureKind != assistantwire.PhoneFallbackNoIOSDevice {
		t.Fatalf("no_ios_device kind = %q", i.Fallback.FailureKind)
	}
}

func TestPhotosConfirmedToolsAndAutonomyDenied(t *testing.T) {
	confirmedPhotos := []string{
		"phone_photos_favorite",
		"phone_photos_album_create",
		"phone_photos_album_add",
		"phone_photos_album_remove",
		"phone_photos_delete",
	}
	for _, name := range confirmedPhotos {
		if !ConfirmedTools[name] {
			t.Errorf("%s must be in ConfirmedTools for 30-minute confirmation wait and queue_if_offline", name)
		}
		if AutonomousEligible(name, json.RawMessage(`{}`), ConfirmedTools) {
			t.Errorf("AutonomousEligible(%s) = true, want false", name)
		}
	}

	nonConfirmedPhotos := []string{
		"phone_photos_recent",
		"phone_photo_get",
		"phone_photos_albums",
		"phone_photos_contact_sheet",
		"phone_photos_review_status",
		"phone_photos_review_create",
	}
	for _, name := range nonConfirmedPhotos {
		if ConfirmedTools[name] {
			t.Errorf("%s must not be in ConfirmedTools", name)
		}
		if AutonomousEligible(name, json.RawMessage(`{}`), ConfirmedTools) {
			t.Errorf("AutonomousEligible(%s) = true, want false", name)
		}
	}

	// Even if a future phone_photos_* tool is placed in confirmedTools, AutonomousEligible must still return false.
	customConfirmed := map[string]bool{
		"phone_photos_review_create": true,
		"phone_photos_future_write":  true,
	}
	for name := range customConfirmed {
		if AutonomousEligible(name, json.RawMessage(`{}`), customConfirmed) {
			t.Errorf("AutonomousEligible(%s) = true with custom confirmed map, want false", name)
		}
	}
}

func TestAutonomousEligibleRejectsJSONParserDifferentialBypasses(t *testing.T) {
	cases := []struct {
		name string
		tool string
		args string
		want bool
	}{
		// Legitimate payloads stay accepted.
		{"home_power_valid", "phone_home_control", `{"accessory_id":"lamp1","control":"power","value":true}`, true},
		{"home_brightness_valid", "phone_home_control", `{"accessory_id":"lamp1","control":"brightness","value":80}`, true},
		{"clipboard_text_valid", "phone_clipboard_set", `{"text":"hello"}`, true},
		{"clipboard_null_file_valid", "phone_clipboard_set", `{"text":"hello","file":null}`, true},
		{"clipboard_blank_file_valid", "phone_clipboard_set", `{"text":"hello","file":"   "}`, true},

		// Parser-differential bypasses on phone_home_control must fail closed.
		{"home_case_collision_lock_then_power", "phone_home_control", `{"control":"lock","Control":"power"}`, false},
		{"home_case_collision_door_then_power", "phone_home_control", `{"control":"door","CONTROL":"power"}`, false},
		{"home_case_collision_garage_then_power", "phone_home_control", `{"control":"garage_door","Control":"power"}`, false},
		{"home_case_collision_security_then_power", "phone_home_control", `{"control":"security_system","Control":"power"}`, false},
		{"home_duplicate_key_lock_then_power", "phone_home_control", `{"control":"lock","control":"power"}`, false},
		{"home_noncanonical_key_case", "phone_home_control", `{"Control":"power"}`, false},
		{"home_null_root", "phone_home_control", `null`, false},
		{"home_array_root", "phone_home_control", `[]`, false},
		{"home_null_control", "phone_home_control", `{"control":null}`, false},
		{"home_numeric_control", "phone_home_control", `{"control":1}`, false},
		{"home_trailing_object", "phone_home_control", `{"control":"power"}{"control":"lock"}`, false},

		// Parser-differential bypasses on phone_clipboard_set must fail closed.
		{"clipboard_case_collision_file_then_empty", "phone_clipboard_set", `{"file":"/etc/hosts","File":""}`, false},
		{"clipboard_case_collision_file_then_null", "phone_clipboard_set", `{"file":"/etc/hosts","File":null}`, false},
		{"clipboard_duplicate_key_file_then_empty", "phone_clipboard_set", `{"file":"/etc/hosts","file":""}`, false},
		{"clipboard_noncanonical_key_case", "phone_clipboard_set", `{"File":""}`, false},
		{"clipboard_null_root", "phone_clipboard_set", `null`, false},
		{"clipboard_array_root", "phone_clipboard_set", `[]`, false},
		{"clipboard_numeric_file", "phone_clipboard_set", `{"file":123}`, false},
		{"clipboard_trailing_object", "phone_clipboard_set", `{"text":"ok"}{"file":"/etc/hosts"}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AutonomousEligible(tc.tool, json.RawMessage(tc.args), ConfirmedTools); got != tc.want {
				t.Fatalf("AutonomousEligible(%s, %s) = %v, want %v", tc.tool, tc.args, got, tc.want)
			}
		})
	}
}

func TestPhoneMediaActsStrictJSON(t *testing.T) {
	cases := []struct {
		name string
		tool string
		args string
		want bool
	}{
		{"status_exact_readonly", "phone_media_control", `{"action":"status"}`, false},
		{"pause_acts", "phone_media_control", `{"action":"pause"}`, true},
		{"play_tool_always_acts", "phone_media_play", `{"action":"status"}`, true},
		{"other_tool_false", "phone_health_summary", `{"action":"play"}`, false},
		{"case_collision_play_then_status", "phone_media_control", `{"action":"play","Action":"status"}`, true},
		{"duplicate_play_then_status", "phone_media_control", `{"action":"play","action":"status"}`, true},
		{"noncanonical_Action_status", "phone_media_control", `{"Action":"status"}`, true},
		{"trailing_object", "phone_media_control", `{"action":"status"}{"action":"pause"}`, true},
		{"null_root", "phone_media_control", `null`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := PhoneMediaActs(tc.tool, json.RawMessage(tc.args)); got != tc.want {
				t.Fatalf("PhoneMediaActs(%s, %s) = %v, want %v", tc.tool, tc.args, got, tc.want)
			}
		})
	}
}

func TestRapidAutonomousEligibleGuardedFieldInvariants(t *testing.T) {
	guardedControls := []string{"lock", "door", "garage_door", "security_system"}
	rapid.Check(t, func(rt *rapid.T) {
		// Any duplicate or case-colliding control key with a guarded control must be refused.
		guarded := rapid.SampledFrom(guardedControls).Draw(rt, "guarded")
		benign := rapid.SampledFrom([]string{"power", "brightness", "temperature", ""}).Draw(rt, "benign")
		altKey := rapid.SampledFrom([]string{"control", "Control", "CONTROL", "cOnTrOl"}).Draw(rt, "altControlKey")
		guardedFirst := rapid.Bool().Draw(rt, "guardedFirst")
		var homeArgs string
		if guardedFirst {
			homeArgs = `{"control":` + jsonString(guarded) + `,` + jsonString(altKey) + `:` + jsonString(benign) + `}`
		} else {
			homeArgs = `{` + jsonString(altKey) + `:` + jsonString(benign) + `,"control":` + jsonString(guarded) + `}`
		}
		if AutonomousEligible("phone_home_control", json.RawMessage(homeArgs), ConfirmedTools) {
			rt.Fatalf("home control collision accepted: %s", homeArgs)
		}

		// Single canonical guarded control (with arbitrary whitespace/case) is always refused.
		padL := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "padL")
		padR := rapid.SampledFrom([]string{"", " ", "\n"}).Draw(rt, "padR")
		cased := guarded
		if rapid.Bool().Draw(rt, "upper") {
			cased = strings.ToUpper(cased)
		}
		singleGuarded := `{"control":` + jsonString(padL+cased+padR) + `}`
		if AutonomousEligible("phone_home_control", json.RawMessage(singleGuarded), ConfirmedTools) {
			rt.Fatalf("guarded control accepted: %s", singleGuarded)
		}

		// Any duplicate or case-colliding file key carrying a non-empty path must be refused.
		secretPath := "/" + rapid.StringMatching(`[a-z0-9/_.-]{1,16}`).Draw(rt, "secretPath")
		altFileKey := rapid.SampledFrom([]string{"file", "File", "FILE", "fIlE"}).Draw(rt, "altFileKey")
		var clipArgs string
		if rapid.Bool().Draw(rt, "fileFirst") {
			clipArgs = `{"file":` + jsonString(secretPath) + `,` + jsonString(altFileKey) + `:""}`
		} else {
			clipArgs = `{` + jsonString(altFileKey) + `:"", "file":` + jsonString(secretPath) + `}`
		}
		if AutonomousEligible("phone_clipboard_set", json.RawMessage(clipArgs), ConfirmedTools) {
			rt.Fatalf("clipboard file collision accepted: %s", clipArgs)
		}

		// Duplicate/case-colliding action keys on phone_media_control must fail safe (acts=true).
		altActionKey := rapid.SampledFrom([]string{"action", "Action", "ACTION"}).Draw(rt, "altActionKey")
		mediaArgs := `{"action":"play",` + jsonString(altActionKey) + `:"status"}`
		if !PhoneMediaActs("phone_media_control", json.RawMessage(mediaArgs)) {
			rt.Fatalf("media action collision treated as read-only: %s", mediaArgs)
		}
	})
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
