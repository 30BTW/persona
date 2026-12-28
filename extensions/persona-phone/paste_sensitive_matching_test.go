package main

import (
	"strings"
	"testing"
)

func TestPasteElementSensitiveIdentifierBoundaries(t *testing.T) {
	sensitive := []screenElement{
		{ResourceID: "com.shop:id/etPinCode"},
		{ResourceID: "com.shop:id/et_pin"},
		{ResourceID: "com.shop:id/pwdEdit"},
		{ResourceID: "com.shop:id/et_pwd"},
		{ResourceID: "com.shop:id/cvvCode"},
		{ResourceID: "com.shop:id/cvc_field"},
		{ResourceID: "com.shop:id/secretInput"},
		{ResourceID: "com.shop:id/otpCode"},
		{ResourceID: "com.shop:id/otp_input"},
		{ResourceID: "com.shop:id/otpcode"},
		{ResourceID: "com.shop:id/otpinput"},
		{Name: "Enter PIN"},
		{Name: "PIN码"},
		{Name: "CVV"},
		{Name: "输入otp"},
		{Name: "短信验证码"},
	}
	for _, el := range sensitive {
		if !pasteElementSensitive(el) {
			t.Errorf("sensitive field not detected: %+v", el)
		}
	}
	plain := []screenElement{
		{Name: "Hotpot"},
		{Name: "Footpath"},
		{Placeholder: "Search hotpot restaurants"},
		{ResourceID: "com.shop:id/slotPicker"},
		{ResourceID: "com.shop:id/description_edit"},
		{Name: "Spinner"},
		{Name: "Shopping cart"},
	}
	for _, el := range plain {
		if pasteElementSensitive(el) {
			t.Errorf("plain field falsely treated as sensitive: %+v", el)
		}
	}
}

func TestInferRequiresForegroundCamelCaseFaceUnlock(t *testing.T) {
	for _, tc := range []struct {
		waitingFor, reason, pkg string
		want                    bool
	}{
		{"hand_to_user", "FaceUnlock required", "com.example.bank", true},
		{"hand_to_user", "需要 FaceUnlock 验证", "com.example.bank", true},
		{"hand_to_user", "surface problem", "com.example.shop", false},
		{"screen_locked", "", "", true},
		{"hand_to_user", "完成滑块验证", "com.example.shop", false},
	} {
		if got := inferRequiresForeground(tc.waitingFor, tc.reason, tc.pkg); got != tc.want {
			t.Errorf("inferRequiresForeground(%q, %q, %q) = %t, want %t", tc.waitingFor, tc.reason, tc.pkg, got, tc.want)
		}
	}
}

// Bounded property test for identifier-aware sensitive field matching across
// snake_case, camelCase, upper case, digit suffixes and CJK adjacency.
func TestPropertyPasteSensitiveClassification(t *testing.T) {
	checked := 0
	sensitiveWords := []string{"pin", "pwd", "cvv", "cvc", "secret", "otp"}
	plainWords := []string{"hotpot", "footpath", "hotplate", "slotpicker", "spinner", "shopping", "description", "surface"}
	prefixes := []string{"", "et", "edit", "input", "login", "app", "field"}
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		word := sensitiveWords[r.IntN(len(sensitiveWords))]
		prefix := prefixes[r.IntN(len(prefixes))]
		upperWord := strings.ToUpper(word)
		titleWord := upperWord[:1] + word[1:]
		forms := []string{
			prefix + "_" + word + "_input",
			prefix + titleWord + "Field",
			upperWord + "Edit",
			word + "码",
			"输入" + word,
			word + "2",
		}
		if word == "otp" {
			forms = append(forms, "otpcode", "otpinput", "otpfield")
		}
		for _, form := range forms {
			el := screenElement{ResourceID: "com.shop:id/" + form}
			if !pasteElementSensitive(el) {
				t.Fatalf("seed %d: sensitive form %q not detected", seed, form)
			}
			checked++
		}
		plain := plainWords[r.IntN(len(plainWords))]
		plainTitle := strings.ToUpper(plain[:1]) + plain[1:]
		for _, form := range []string{plain, plainTitle, "et" + plainTitle, "Search " + plain + " restaurants"} {
			el := screenElement{Name: form}
			if pasteElementSensitive(el) {
				t.Fatalf("seed %d: plain form %q falsely treated as sensitive", seed, form)
			}
			checked++
		}
		if !inferRequiresForeground("hand_to_user", "FaceUnlock required", "com.example.bank") {
			t.Fatalf("seed %d: FaceUnlock not routed to foreground", seed)
		}
		checked++
		if !inferRequiresForeground("hand_to_user", "需要 FaceAuth 验证", "com.example.bank") {
			t.Fatalf("seed %d: mixed-case FaceAuth not routed to foreground", seed)
		}
		checked++
		for _, plainFace := range []string{"surface", "interface", "preface", "facet"} {
			if inferRequiresForeground("hand_to_user", plainFace+" detail", "com.example.shop") {
				t.Fatalf("seed %d: plain word %q treated as face biometric", seed, plainFace)
			}
			checked++
		}
	}
	if checked < propertySeeds*12 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*12)
	}
}
