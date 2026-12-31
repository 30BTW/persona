package linkbrowser

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/netaddr"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestMain keeps Open's required-resolution lookups offline and stable; individual tests replace lookupHostIP.
func TestMain(m *testing.M) {
	old := lookupHostIP
	lookupHostIP = func(_ context.Context, _ string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
	}
	code := m.Run()
	lookupHostIP = old
	os.Exit(code)
}

func withFakeHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return home
}

func makeExecutable(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverChromiumProfiles(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux path discovery fixture")
	}
	home := withFakeHome(t)
	makeExecutable(t, filepath.Join(home, "bin", "google-chrome"))
	ud := filepath.Join(home, ".config", "google-chrome")
	for _, p := range []string{"Default", "Profile 1"} {
		if err := os.MkdirAll(filepath.Join(ud, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	bs := discover()
	var chrome *browser
	for i := range bs {
		if bs[i].ID == "chromium-google-chrome" {
			chrome = &bs[i]
		}
	}
	if chrome == nil {
		t.Fatalf("chrome not discovered: %+v", bs)
	}
	if chrome.Vendor != VendorChromium || chrome.DataDir != ud {
		t.Fatalf("unexpected browser: %+v", chrome)
	}
	if len(chrome.Profiles) != 2 {
		t.Fatalf("want 2 profiles, got %+v", chrome.Profiles)
	}
	if !chrome.Profiles[0].IsDefault || chrome.Profiles[0].Dir != "Default" {
		t.Fatalf("first profile should be Default: %+v", chrome.Profiles[0])
	}
	if chrome.Profiles[1].ID != "chromium-google-chrome:profile-1" {
		t.Fatalf("unexpected second id %q", chrome.Profiles[1].ID)
	}

	// List wire DTOs carry opaque ids and no paths.
	reply := List()
	if len(reply.Browsers) != 1 {
		t.Fatalf("want one browser, got %d", len(reply.Browsers))
	}
	for _, p := range reply.Browsers[0].Profiles {
		if strings.Contains(string(p.ID), "/") || strings.Contains(string(p.ID), "\\") {
			t.Fatalf("profile id must be opaque: %q", p.ID)
		}
	}
}

func TestDiscoverFirefoxProfilesIni(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux path discovery fixture")
	}
	home := withFakeHome(t)
	makeExecutable(t, filepath.Join(home, "bin", "firefox"))
	dir := filepath.Join(home, ".mozilla", "firefox")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ini := "[Install1]\nDefault=abcd.default\n\n[Profile0]\nName=Work\nPath=abcd.default\nIsRelative=1\n\n[Profile1]\nName=Other\nPath=ef01.other\n"
	if err := os.WriteFile(filepath.Join(dir, "profiles.ini"), []byte(ini), 0o644); err != nil {
		t.Fatal(err)
	}

	var ff *browser
	for _, b := range discover() {
		if b.Vendor == VendorFirefox {
			ff = &b
		}
	}
	if ff == nil {
		t.Fatal("firefox not discovered")
	}
	if len(ff.Profiles) != 2 {
		t.Fatalf("want 2 profiles: %+v", ff.Profiles)
	}
	if !ff.Profiles[0].IsDefault || ff.Profiles[0].LaunchName != "Work" {
		t.Fatalf("default profile wrong: %+v", ff.Profiles[0])
	}
}

func TestOpenLaunchesArgvAndEnforcesWhitelist(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux path discovery fixture")
	}
	home := withFakeHome(t)
	makeExecutable(t, filepath.Join(home, "bin", "google-chrome"))
	ud := filepath.Join(home, ".config", "google-chrome")
	if err := os.MkdirAll(filepath.Join(ud, "Default"), 0o755); err != nil {
		t.Fatal(err)
	}

	var gotExe string
	var gotArgs []string
	old := launchBrowser
	launchBrowser = func(_ context.Context, exe string, args []string) error {
		gotExe, gotArgs = exe, args
		return nil
	}
	t.Cleanup(func() { launchBrowser = old })

	const url = "https://example.com/a?b=1#c"
	err := Open(context.Background(), request{
		URL:       url,
		RequestID: "req_unique_0001",
		BrowserID: "chromium-google-chrome",
		ProfileID: "chromium-google-chrome:default",
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if filepath.Base(gotExe) != "google-chrome" {
		t.Fatalf("exe=%q", gotExe)
	}
	if len(gotArgs) != 3 {
		t.Fatalf("args=%v", gotArgs)
	}
	if gotArgs[0] != "--user-data-dir="+ud || gotArgs[1] != "--profile-directory=Default" || gotArgs[2] != url {
		t.Fatalf("unexpected args %v", gotArgs)
	}
	// URL is one argv element: no shell metacharacter splicing.
	for _, a := range gotArgs {
		if strings.Contains(a, ";") || strings.Contains(a, "|") {
			t.Fatalf("shell metacharacter in argv %q", a)
		}
	}
}

func TestOpenRejectsUnknownBrowserAndPrivate(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux path discovery fixture")
	}
	withFakeHome(t)
	called := false
	old := launchBrowser
	launchBrowser = func(context.Context, string, []string) error { called = true; return nil }
	t.Cleanup(func() { launchBrowser = old })

	err := Open(context.Background(), request{URL: "https://example.com/", RequestID: "req_unique_0002", BrowserID: "chromium-missing"})
	if codeOf(err) != nodeproto.CodeBrowserUnknown {
		t.Fatalf("want browser_unknown, got %v", err)
	}
	if called {
		t.Fatal("launcher must not run for unknown browser")
	}

	err = Open(context.Background(), request{URL: "http://10.0.0.9/", RequestID: "req_unique_0003"})
	if codeOf(err) != nodeproto.CodeLinkPrivateNetwork {
		t.Fatalf("want private block, got %v", err)
	}

	err = Open(context.Background(), request{URL: "http://169.254.169.254/", RequestID: "req_unique_0004", AllowPrivateNetwork: true})
	if codeOf(err) != nodeproto.CodeLinkMetadataBlocked {
		t.Fatalf("metadata hard block even with consent, got %v", err)
	}
}

func TestRequestIDDedup(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux path discovery fixture")
	}
	withFakeHome(t)
	launches := 0
	old := launchBrowser
	launchBrowser = func(context.Context, string, []string) error { launches++; return nil }
	t.Cleanup(func() { launchBrowser = old })

	for i := 0; i < 2; i++ {
		err := Open(context.Background(), request{URL: "https://example.com/", RequestID: "req_dedup_0001"})
		if err != nil {
			t.Fatal(err)
		}
	}
	if launches != 1 {
		t.Fatalf("want one launch for repeated request_id, got %d", launches)
	}

	if err := Open(context.Background(), request{URL: "https://example.com/", RequestID: "short"}); codeOf(err) != nodeproto.CodeLinkRequestInvalid {
		t.Fatalf("short request id should be invalid, got %v", err)
	}
}

// TestRequestIDReleasedOnFailure verifies a failed validation/launch releases the id so the same id can be retried.
func TestRequestIDReleasedOnFailure(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux path discovery fixture")
	}
	withFakeHome(t)
	launches := 0
	failNext := false
	old := launchBrowser
	launchBrowser = func(context.Context, string, []string) error {
		launches++
		if failNext {
			return errors.New("spawn failed")
		}
		return nil
	}
	t.Cleanup(func() { launchBrowser = old })

	// Unknown browser fails after reserving the id; retry with the default browser must run again.
	err := Open(context.Background(), request{URL: "https://example.com/", RequestID: "req_release_0001", BrowserID: "chromium-missing"})
	if codeOf(err) != nodeproto.CodeBrowserUnknown {
		t.Fatalf("want browser_unknown, got %v", err)
	}
	if err := Open(context.Background(), request{URL: "https://example.com/", RequestID: "req_release_0001"}); err != nil {
		t.Fatalf("retry after unknown browser should succeed: %v", err)
	}

	// Launch failure releases too.
	failNext = true
	err = Open(context.Background(), request{URL: "https://example.com/", RequestID: "req_release_0002"})
	if codeOf(err) != nodeproto.CodeBrowserLaunchFailed {
		t.Fatalf("want launch_failed, got %v", err)
	}
	failNext = false
	if err := Open(context.Background(), request{URL: "https://example.com/", RequestID: "req_release_0002"}); err != nil {
		t.Fatalf("retry after launch failure should succeed: %v", err)
	}
	if launches != 3 {
		t.Fatalf("want three launcher attempts, got %d", launches)
	}
}

// TestBuildLaunchArgv covers the argv arrays for every family, including the macOS and Windows default openers.
func TestBuildLaunchArgv(t *testing.T) {
	const url = "https://example.com/a?b=1#c"

	exe, args, err := buildLaunch(&browser{
		ID: "chromium-google-chrome", Exe: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		DataDir: "/Users/u/Library/Application Support/Google/Chrome",
	}, &profile{Dir: "Profile 1"}, url)
	if err != nil {
		t.Fatal(err)
	}
	if exe != "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" {
		t.Fatalf("exe %q", exe)
	}
	want := []string{
		"--user-data-dir=/Users/u/Library/Application Support/Google/Chrome",
		"--profile-directory=Profile 1",
		url,
	}
	if !equalArgs(args, want) {
		t.Fatalf("chromium argv %v want %v", args, want)
	}

	exe, args, err = buildLaunch(&browser{
		ID: "firefox-default", Exe: "C:\\Program Files\\Mozilla Firefox\\firefox.exe", Firefox: true,
	}, &profile{LaunchName: "Work"}, url)
	if err != nil {
		t.Fatal(err)
	}
	if exe != "C:\\Program Files\\Mozilla Firefox\\firefox.exe" {
		t.Fatalf("exe %q", exe)
	}
	if !equalArgs(args, []string{"-P", "Work", url}) {
		t.Fatalf("firefox argv %v", args)
	}

	// No profile: Firefox omits -P and launches the default profile.
	_, args, err = buildLaunch(&browser{Firefox: true, Exe: "firefox"}, nil, url)
	if err != nil || !equalArgs(args, []string{url}) {
		t.Fatalf("firefox default profile argv %v err=%v", args, err)
	}

	for _, tc := range []struct {
		goos, exe string
		args      []string
	}{
		{"darwin", "open", []string{url}},
		{"windows", "rundll32.exe", []string{"url.dll,FileProtocolHandler", url}},
		{"linux", "xdg-open", []string{url}},
	} {
		exe, args, err = defaultBrowserCommandFor(tc.goos, url)
		if err != nil {
			t.Fatal(err)
		}
		if exe != tc.exe || !equalArgs(args, tc.args) {
			t.Fatalf("%s default opener: %q %v want %q %v", tc.goos, exe, args, tc.exe, tc.args)
		}
	}
}

// TestProfileParsingCrossPlatform exercises the profile parsers against macOS/Windows-style layouts without
// depending on the host OS: Chromium directory names and Firefox profiles.ini sections use the same formats.
func TestProfileParsingCrossPlatform(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{"Default", "Profile 1", "Profile 2"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	profs := chromiumProfiles("chromium-edge", dir)
	if len(profs) != 3 {
		t.Fatalf("want 3 chromium profiles, got %+v", profs)
	}
	if profs[1].Dir != "Profile 1" || profs[1].ID != "chromium-edge:profile-1" {
		t.Fatalf("unexpected profile 1: %+v", profs[1])
	}
	if !profs[0].IsDefault {
		t.Fatalf("Default must be marked default: %+v", profs[0])
	}

	iniPath := filepath.Join(t.TempDir(), "profiles.ini")
	ini := "[Install2]\nDefault=abc.default\n\n[Profile0]\nName=Work\nPath=abc.default\nDefault=1\n\n[Profile1]\nName=Personal\nPath=def.other\n"
	if err := os.WriteFile(iniPath, []byte(ini), 0o644); err != nil {
		t.Fatal(err)
	}
	ff := firefoxProfiles(iniPath)
	if len(ff) != 2 {
		t.Fatalf("want 2 firefox profiles, got %+v", ff)
	}
	if ff[0].LaunchName != "Work" || !ff[0].IsDefault {
		t.Fatalf("first profile should be default Work: %+v", ff[0])
	}
}

func equalArgs(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func codeOf(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func TestFirefoxProfileSlugCollisionDedup(t *testing.T) {
	dir := t.TempDir()
	ini := filepath.Join(dir, "profiles.ini")
	content := "[Profile0]\nName=Work\nPath=abcd.default\n\n[Profile1]\nName=work!\nPath=ef01.other\n"
	if err := os.WriteFile(ini, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	got := firefoxProfiles(ini)
	if len(got) != 2 {
		t.Fatalf("want 2 profiles, got %+v", got)
	}
	if got[0].ID == got[1].ID {
		t.Fatalf("colliding display names produced duplicate ids: %q", got[0].ID)
	}
	if got[1].ID != "firefox-default:work-2" {
		t.Fatalf("unexpected dedup id %q", got[1].ID)
	}
}

func TestOpenFailsClosedOnDNSFailureAndRebinding(t *testing.T) {
	old := lookupHostIP
	t.Cleanup(func() { lookupHostIP = old })
	lookupHostIP = func(context.Context, string) ([]net.IPAddr, error) {
		return nil, errors.New("dns unavailable")
	}
	err := Open(context.Background(), request{URL: "https://example.com/", RequestID: "req_dnsfail_0001"})
	if codeOf(err) != nodeproto.CodeLinkURLInvalid {
		t.Fatalf("want URL invalid for failed resolution, got %v", err)
	}

	calls := 0
	lookupHostIP = func(context.Context, string) ([]net.IPAddr, error) {
		calls++
		if calls == 1 {
			return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
		}
		return []net.IPAddr{{IP: net.ParseIP("93.184.216.35")}}, nil
	}
	launched := false
	oldLaunch := launchBrowser
	launchBrowser = func(context.Context, string, []string) error { launched = true; return nil }
	t.Cleanup(func() { launchBrowser = oldLaunch })

	err = Open(context.Background(), request{URL: "https://example.com/", RequestID: "req_rebind_0001"})
	if codeOf(err) != nodeproto.CodeLinkURLInvalid {
		t.Fatalf("want URL invalid for changed resolution, got %v", err)
	}
	if launched {
		t.Fatal("launcher must not run when the resolution changed")
	}
}

func TestOpenPassesCanonicalURLToLaunch(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux path discovery fixture")
	}
	withFakeHome(t)
	home := withFakeHome(t)
	makeExecutable(t, filepath.Join(home, "bin", "google-chrome"))
	ud := filepath.Join(home, ".config", "google-chrome")
	if err := os.MkdirAll(filepath.Join(ud, "Default"), 0o755); err != nil {
		t.Fatal(err)
	}

	oldLookup := lookupHostIP
	var lookedUp []string
	lookupHostIP = func(_ context.Context, host string) ([]net.IPAddr, error) {
		lookedUp = append(lookedUp, host)
		return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
	}
	t.Cleanup(func() { lookupHostIP = oldLookup })

	var gotArgs []string
	old := launchBrowser
	launchBrowser = func(_ context.Context, _ string, args []string) error {
		gotArgs = args
		return nil
	}
	t.Cleanup(func() { launchBrowser = old })

	cases := []struct {
		name      string
		raw       string
		want      string
		requestID string
	}{
		{
			name:      "unicode dot host",
			raw:       "http://face。cafe/path?q=1#f",
			want:      "http://face.cafe/path?q=1#f",
			requestID: "req_canon_0001",
		},
		{
			name:      "uppercase host keeps path query and fragment",
			raw:       "http://FACE.CAFE/Path/To?q=1&x=2#Frag",
			want:      "http://face.cafe/Path/To?q=1&x=2#Frag",
			requestID: "req_canon_0002",
		},
	}
	for _, tc := range cases {
		gotArgs = nil
		lookedUp = nil
		err := Open(context.Background(), request{
			URL:       tc.raw,
			RequestID: tc.requestID,
			BrowserID: "chromium-google-chrome",
			ProfileID: "chromium-google-chrome:default",
		})
		if err != nil {
			t.Fatalf("%s: open: %v", tc.name, err)
		}
		// launchBrowser receives the argv built by buildLaunch, so its last element is the URL handed to the browser.
		if len(gotArgs) == 0 || gotArgs[len(gotArgs)-1] != tc.want {
			t.Fatalf("%s: launch argv %v must end with canonical URL %q", tc.name, gotArgs, tc.want)
		}
		if len(lookedUp) != 2 {
			t.Fatalf("%s: want validation and pre-launch lookups, got %v", tc.name, lookedUp)
		}
		for _, host := range lookedUp {
			if host != "face.cafe" {
				t.Fatalf("%s: lookup host = %q, want lower-cased canonical face.cafe", tc.name, host)
			}
		}
	}
}

// TestOpenPassesIPv6CanonicalURLToLaunch verifies that public, loopback (with consent) and ported IPv6 literals reach
// the browser argv with their brackets intact and without DNS lookups.
func TestOpenPassesIPv6CanonicalURLToLaunch(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux path discovery fixture")
	}
	home := withFakeHome(t)
	makeExecutable(t, filepath.Join(home, "bin", "google-chrome"))
	ud := filepath.Join(home, ".config", "google-chrome")
	if err := os.MkdirAll(filepath.Join(ud, "Default"), 0o755); err != nil {
		t.Fatal(err)
	}

	oldLookup := lookupHostIP
	lookups := 0
	lookupHostIP = func(_ context.Context, _ string) ([]net.IPAddr, error) {
		lookups++
		return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
	}
	t.Cleanup(func() { lookupHostIP = oldLookup })

	var gotArgs []string
	old := launchBrowser
	launchBrowser = func(_ context.Context, _ string, args []string) error {
		gotArgs = args
		return nil
	}
	t.Cleanup(func() { launchBrowser = old })

	cases := []struct {
		name         string
		raw          string
		want         string
		requestID    string
		allowPrivate bool
	}{
		{"public IPv6 without port", "http://[2001:db8::1]/path?q=1#f", "http://[2001:db8::1]/path?q=1#f", "req_canon_ipv6_0001", false},
		{"loopback IPv6 without port", "http://[::1]/app", "http://[::1]/app", "req_canon_ipv6_0002", true},
		{"public IPv6 with port", "http://[2001:db8::1]:8443/x?q=1#f", "http://[2001:db8::1]:8443/x?q=1#f", "req_canon_ipv6_0003", false},
	}
	for _, tc := range cases {
		gotArgs = nil
		lookups = 0
		err := Open(context.Background(), request{
			URL:                 tc.raw,
			RequestID:           tc.requestID,
			BrowserID:           "chromium-google-chrome",
			ProfileID:           "chromium-google-chrome:default",
			AllowPrivateNetwork: tc.allowPrivate,
		})
		if err != nil {
			t.Fatalf("%s: open: %v", tc.name, err)
		}
		wantArgs := []string{"--user-data-dir=" + ud, "--profile-directory=Default", tc.want}
		if !equalArgs(gotArgs, wantArgs) {
			t.Fatalf("%s: launch argv %v want %v", tc.name, gotArgs, wantArgs)
		}
		if lookups != 0 {
			t.Fatalf("%s: IP literal must not trigger DNS lookups, got %d", tc.name, lookups)
		}
	}
}

// TestBuildLaunchIPv6CanonicalArgv asserts the argv handed to Chromium, Firefox and the default openers for the
// canonical IPv6 URLs: public without a port, loopback without a port (allowPrivate=true) and with a port.
func TestBuildLaunchIPv6CanonicalArgv(t *testing.T) {
	cases := []struct {
		name         string
		raw          string
		want         string
		allowPrivate bool
	}{
		{"public IPv6 without port", "http://[2001:db8::1]/path?q=1#f", "http://[2001:db8::1]/path?q=1#f", false},
		{"loopback IPv6 without port", "http://[::1]/app", "http://[::1]/app", true},
		{"public IPv6 with port", "http://[2001:db8::1]:8443/x?q=1#f", "http://[2001:db8::1]:8443/x?q=1#f", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dec, err := netaddr.Validate(tc.raw, tc.allowPrivate)
			if err != nil {
				t.Fatalf("Validate(%q): %v", tc.raw, err)
			}
			canonical := dec.CanonicalURL()
			if canonical != tc.want {
				t.Fatalf("CanonicalURL() = %q, want %q", canonical, tc.want)
			}

			chromium := &browser{
				ID: "chromium-google-chrome", Exe: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
				DataDir: "/Users/u/Library/Application Support/Google/Chrome",
			}
			exe, args, err := buildLaunch(chromium, &profile{Dir: "Profile 1"}, canonical)
			if err != nil {
				t.Fatal(err)
			}
			if exe != chromium.Exe {
				t.Fatalf("exe %q", exe)
			}
			wantChromium := []string{
				"--user-data-dir=/Users/u/Library/Application Support/Google/Chrome",
				"--profile-directory=Profile 1",
				tc.want,
			}
			if !equalArgs(args, wantChromium) {
				t.Fatalf("chromium argv %v want %v", args, wantChromium)
			}

			exe, args, err = buildLaunch(&browser{ID: "firefox-default", Exe: "firefox", Firefox: true}, &profile{LaunchName: "Work"}, canonical)
			if err != nil {
				t.Fatal(err)
			}
			if exe != "firefox" || !equalArgs(args, []string{"-P", "Work", tc.want}) {
				t.Fatalf("firefox argv %v want [%q]", args, tc.want)
			}

			for _, opener := range []struct {
				goos string
				exe  string
				args []string
			}{
				{"darwin", "open", []string{tc.want}},
				{"windows", "rundll32.exe", []string{"url.dll,FileProtocolHandler", tc.want}},
				{"linux", "xdg-open", []string{tc.want}},
			} {
				exe, args, err = defaultBrowserCommandFor(opener.goos, canonical)
				if err != nil {
					t.Fatal(err)
				}
				if exe != opener.exe || !equalArgs(args, opener.args) {
					t.Fatalf("%s default opener: %q %v want %q %v", opener.goos, exe, args, opener.exe, opener.args)
				}
			}
		})
	}
}
