package adbwire

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestValidateSerial(t *testing.T) {
	valid := []string{
		"emulator-5554",
		" 192.0.2.5:37123 ",
		"[::1]:5555",
		"adb-ABCD1234-xyz._adb-tls-connect._tcp",
		"R58M12345AB",
		"d",
	}
	for _, in := range valid {
		got, err := ValidateSerial(in)
		if err != nil {
			t.Errorf("ValidateSerial(%q) unexpected error: %v", in, err)
		}
		if got != strings.TrimSpace(in) {
			t.Errorf("ValidateSerial(%q) = %q, want %q", in, got, strings.TrimSpace(in))
		}
	}

	invalid := []string{
		"",
		"   ",
		"-H",
		"--one-device",
		".",
		"..",
		"192.0.2.1:5555; rm -rf /",
		"serial with space",
		"serial\nid",
		"serial\x00id",
		"path/traversal",
		"[::1]:0",
		"[not-an-ip]:5555",
		strings.Repeat("a", MaxSerialLength+1),
	}
	for _, in := range invalid {
		if got, err := ValidateSerial(in); err == nil {
			t.Errorf("ValidateSerial(%q) = %q, want error", in, got)
		}
	}
}

func TestValidateEndpoint(t *testing.T) {
	valid := []string{
		"198.51.100.195:34897",
		" 203.0.113.20:5555 ",
		"[::1]:5555",
		"[2001:db8::1]:37123",
		"pixel.local:5555",
		"phone-1.lan:65535",
	}
	for _, in := range valid {
		got, err := ValidateEndpoint(in)
		if err != nil {
			t.Errorf("ValidateEndpoint(%q) unexpected error: %v", in, err)
		}
		if got != strings.TrimSpace(in) {
			t.Errorf("ValidateEndpoint(%q) = %q, want %q", in, got, strings.TrimSpace(in))
		}
	}

	invalid := []string{
		"",
		"203.0.113.5",
		":5555",
		"203.0.113.5:",
		"203.0.113.5:abc",
		"203.0.113.5:0",
		"203.0.113.5:05555",
		"203.0.113.5:65536",
		"203.0.113.5:999999",
		"-H:5555",
		"bad-.host:5555",
		"192.0.2.1\n--evil:5555",
		"192.0.2.1\x00:5555",
		"192.0.2.1 2:5555",
		"192.0.2.1:5555;id",
		"bad..host:5555",
		strings.Repeat("a", 64) + ".local:5555",
	}
	for _, in := range invalid {
		if got, err := ValidateEndpoint(in); err == nil {
			t.Errorf("ValidateEndpoint(%q) = %q, want error", in, got)
		}
	}
}

func TestClipUTF8(t *testing.T) {
	if got := ClipUTF8("hello", 10, "…"); got != "hello" {
		t.Fatalf("short string changed: %q", got)
	}
	if got := ClipUTF8("你好世界", 4, "…"); !utf8.ValidString(got) || got != "你…" {
		t.Fatalf("ClipUTF8(4) = %q (valid=%v), want 你…", got, utf8.ValidString(got))
	}
	if got := ClipUTF8("你好世界", 6, "…"); !utf8.ValidString(got) || got != "你好…" {
		t.Fatalf("ClipUTF8(6) = %q, want 你好…", got)
	}
	if got := ClipUTF8("你好", 2, "…"); !utf8.ValidString(got) || got != "…" {
		t.Fatalf("ClipUTF8(2) = %q, want …", got)
	}
	if got := ClipUTF8("你好", 0, "…"); got != "" {
		t.Fatalf("ClipUTF8(0) = %q, want empty", got)
	}
	if got := ClipUTF8("ab\xffcd", 3, "…"); !utf8.ValidString(got) {
		t.Fatalf("ClipUTF8 did not sanitize invalid bytes: %q", got)
	}
}
