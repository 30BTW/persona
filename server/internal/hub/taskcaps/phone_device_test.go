package taskcaps

import (
	"maps"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestDeviceBooksKeepWhatNamesADevice(t *testing.T) {
	apps := AppsOS(map[string]assistantwire.ClientApp{"a": {OS: " iPadOS 26.0 "}, "b": {OS: "iOS 26.0"}, "blank": {OS: " "}})
	if !maps.Equal(apps, map[string]string{"a": "iPadOS 26.0", "b": "iOS 26.0"}) {
		t.Errorf("AppsOS = %v", apps)
	}
	pads := PushIPads(map[string]db.Device{"1": {Kind: " iPad ", DeviceID: "push-1", CredentialID: "p"}, "2": {Kind: "iphone", DeviceID: "push-2", CredentialID: "q"}, "3": {Kind: "ipad"}})
	if !maps.Equal(pads, map[string]bool{"push-1": true, "p": true}) {
		t.Errorf("PushIPads = %v", pads)
	}
}

// Which kind a device is, from what it said itself, the last hello of its credential, the apps' list and the kind it
// registered for pushes.
func TestDeviceKind(t *testing.T) {
	apps := map[string]string{"a": "iPadOS 26.0", "b": "iOS 26.0"}
	hellos := map[string]string{"b": "iPadOS", "c": "Android"}
	pads := map[string]bool{"push-1": true, "p": true}
	for _, c := range []struct {
		said, credential, device, os string
		iPad                         bool
	}{
		{"iOS", "a", "", "iOS", false},            // its own word first
		{"", "b", "", "iPadOS", true},             // then the last hello
		{"", "a", "", "iPadOS 26.0", true},        // then the apps' list
		{"", "c", "", "Android", false},           //
		{"", "", "", "", false},                   // nothing known
		{"", "nobody", "", "", false},             //
		{"iOS", "p", "", "iOS", true},             // the push kind overrules, by credential
		{"iOS", "x", "push-1", "iOS", true},       // and by push id
		{"iOS", "q", "push-2", "iOS", false},      //
		{"iPadOSish", "", "", "iPadOSish", false}, //
	} {
		os := DeviceOS(c.said, c.credential, hellos, apps)
		if iPad := IsIPad(os, pads, c.device, c.credential); os != c.os || iPad != c.iPad {
			t.Errorf("%+v: %q %v", c, os, iPad)
		}
	}
}

func TestOSNames(t *testing.T) {
	for osName, want := range map[string]string{
		"iOS": "ios", " ios 26": "ios", "iPadOS": "ipados", "IPADOS 26.1 ": "ipados", "Android 16": "android",
		"": "", "iPadOSish": "", "iOSx": "", "macOS": "", "Androids": "", "the iOS": "",
	} {
		got := ""
		for name, is := range map[string]func(string) bool{"ios": IsIOSPhoneOSName, "ipados": IsIPadOSName, "android": IsAndroidOSName} {
			if is(osName) {
				got += name
			}
		}
		if got != want {
			t.Errorf("%q is %q, want %q", osName, got, want)
		}
	}
}

func TestKnowsPhone(t *testing.T) {
	revoked := func(credential string) bool { return credential == "gone" }
	for _, c := range []struct {
		credential, os string
		want           bool
	}{{"x", "iOS 26.0", true}, {"x", "Android 16", true}, {"x", "iPadOS", false}, {"x", "macOS", false}, {"gone", "iOS", false}} {
		if got := KnowsPhone(map[string]string{"pad": "iPadOS", c.credential: c.os}, revoked); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
	if KnowsPhone(nil, revoked) {
		t.Error("a phone is known without any device")
	}
}

func TestDropReplacedRegistrationsKeepsCredentialless(t *testing.T) {
	registrations := map[string]db.PhoneToolRegistration{
		"legacy": {DeviceID: "legacy"},
		"old":    {DeviceID: "old", CredentialID: "dev_a"},
		"other":  {DeviceID: "other", CredentialID: "dev_b"},
		"new":    {DeviceID: "new", CredentialID: "dev_a"},
	}
	DropReplacedRegistrations(registrations, registrations["new"])
	if _, ok := registrations["old"]; ok || len(registrations) != 3 {
		t.Fatalf("registrations = %v", registrations)
	}
	DropReplacedRegistrations(registrations, db.PhoneToolRegistration{DeviceID: "x"}) // no credential: nothing goes
	if len(registrations) != 3 {
		t.Fatalf("a registration without a credential dropped others: %v", registrations)
	}
}
