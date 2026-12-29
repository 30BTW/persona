package extwire

import (
	"encoding/json"
	"testing"
)

func TestUICapabilities(t *testing.T) {
	for _, test := range []struct {
		values []string
		want   UICapabilities
	}{
		{nil, ""}, {[]string{""}, UINone}, {[]string{"none"}, UINone},
		{[]string{"not_web_bundle, web_bundle_next"}, UINone},
		{[]string{"future", " web_bundle , other"}, UIWebBundle},
		{[]string{"web_bundle, none"}, UINone},
	} {
		if got := ParseUICapabilities(test.values); got != test.want {
			t.Errorf("%q: got %q, want %q", test.values, got, test.want)
		}
	}
}

func TestAuthorizedOwnerWire(t *testing.T) {
	for _, tc := range []struct {
		name      string
		reply     string
		verdict   OwnerVerdict
		roundtrip string
	}{
		{"legacy", `{"ok":true}`, OwnerUnreported, `{"ok":true}`},
		{"third party", `{"ok":true,"owner":false}`, OwnerThirdParty, `{"ok":true,"owner":false}`},
		{"owner", `{"ok":true,"owner":true}`, OwnerConfirmed, `{"ok":true,"owner":true}`},
		{"null", `{"ok":true,"owner":null}`, OwnerUnreported, `{"ok":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reply Authorized
			if err := json.Unmarshal([]byte(tc.reply), &reply); err != nil || reply.Owner != tc.verdict {
				t.Fatalf("decode %s: owner %v, want %v (%v)", tc.reply, reply.Owner, tc.verdict, err)
			}
			encoded, err := json.Marshal(reply)
			if err != nil || string(encoded) != tc.roundtrip {
				t.Errorf("encode: %s, want %s (%v)", encoded, tc.roundtrip, err)
			}
		})
	}
	var reply Authorized
	if err := json.Unmarshal([]byte(`{"owner":"true"}`), &reply); err == nil {
		t.Fatal("decoded a string as an owner verdict")
	}
}

func TestLookRefAndBundleWireRoundTrip(t *testing.T) {
	in := Report{
		LookRefs: []LookRef{{
			Extension:     "custom-looks",
			ExtensionName: "Custom Looks",
			Version:       "1.0.0",
			Item:          json.RawMessage(`{"id":"nwverse"}`),
			Digest:        "abc123",
			Tiered:        true,
		}},
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out Report
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Looks) != 0 || len(out.LookRefs) != 1 {
		t.Fatalf("got looks=%d look_refs=%d", len(out.Looks), len(out.LookRefs))
	}
	got := out.LookRefs[0]
	if got.Extension != "custom-looks" || got.Digest != "abc123" || !got.Tiered || string(got.Item) != `{"id":"nwverse"}` {
		t.Fatalf("unexpected LookRef: %+v", got)
	}

	bIn := LookBundle{
		Extension:     "custom-looks",
		ExtensionName: "Custom Looks",
		Version:       "1.0.0",
		Item:          json.RawMessage(`{"id":"nwverse"}`),
		Digest:        "abc123",
		Files:         map[string][]byte{"persona.json": []byte(`{"format":1}`)},
	}
	bRaw, err := json.Marshal(bIn)
	if err != nil {
		t.Fatal(err)
	}
	var bOut LookBundle
	if err := json.Unmarshal(bRaw, &bOut); err != nil {
		t.Fatal(err)
	}
	if bOut.Digest != "abc123" || string(bOut.Files["persona.json"]) != `{"format":1}` {
		t.Fatalf("unexpected LookBundle: %+v", bOut)
	}
	if HubLookBundle != "look.bundle" {
		t.Fatalf("HubLookBundle = %q", HubLookBundle)
	}
}
