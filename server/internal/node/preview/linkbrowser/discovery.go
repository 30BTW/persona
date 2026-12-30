// Package linkbrowser discovers installed desktop browsers and their profiles on the node machine and opens a URL in
// one of them with an argv array (never a shell). It reads only browser/profile metadata: executable locations and
// profile directory/index names. It never reads cookies, saved passwords or other credential files.
//
//persona:layer application
package linkbrowser

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"sort"
	"strings"
)

// Vendor values mirror schema/wire/link-routing.schema.json BrowserVendor.
const (
	VendorChromium = "chromium"
	VendorFirefox  = "firefox"
	VendorOther    = "other"
)

// profile is one discovered browser profile. ID is opaque and stable for the machine; Dir/LaunchName are local launch
// details and never cross the wire.
type profile struct {
	ID         string
	Name       string
	IsDefault  bool
	Dir        string // Chromium profile directory name (Default, profile 1)
	LaunchName string // Firefox -P profile name
}

// browser is an installed browser and its profiles.
type browser struct {
	ID       string
	Name     string
	Vendor   string
	Exe      string
	DataDir  string // Chromium user-data-dir
	Firefox  bool
	Profiles []profile
}

// homeDir is overridable by tests through HOME on Unix and USERPROFILE on Windows.
func homeDir() string {
	if runtime.GOOS == "windows" {
		if h := os.Getenv("USERPROFILE"); h != "" {
			return h
		}
	}
	h, err := os.UserHomeDir()
	if err == nil {
		return h
	}
	return ""
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func executable(path string) bool {
	if path == "" {
		return false
	}
	st, err := os.Stat(path)
	if err != nil {
		return false
	}
	// The doctor helper accepts Windows .exe candidates whose mode carries no POSIX execute bits.
	return doctor.IsExecutableFileInfo(st)
}

// lookPath resolves a command name, accepting only executables.
func lookPath(names ...string) string {
	for _, name := range names {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

type chromiumSpec struct {
	slug     string
	name     string
	exeNames []string // PATH lookup on Linux
	exePaths []string // absolute candidates on macOS/Windows
	dataDirs []string // candidate user-data directories
}

// chromiumSpecs lists Chromium-family browsers in first-match preference order.
func chromiumSpecs() []chromiumSpec {
	home := homeDir()
	switch runtime.GOOS {
	case "darwin":
		apps := []string{"/Applications", filepath.Join(home, "Applications")}
		specs := []chromiumSpec{
			{"google-chrome", "Google Chrome", nil,
				joinApps(apps, "Google Chrome.app/Contents/MacOS/Google Chrome"),
				[]string{filepath.Join(home, "Library", "Application Support", "Google", "Chrome")}},
			{"chromium", "Chromium", nil,
				joinApps(apps, "Chromium.app/Contents/MacOS/Chromium"),
				[]string{filepath.Join(home, "Library", "Application Support", "Chromium")}},
			{"microsoft-edge", "Microsoft Edge", nil,
				joinApps(apps, "Microsoft Edge.app/Contents/MacOS/Microsoft Edge"),
				[]string{filepath.Join(home, "Library", "Application Support", "Microsoft Edge")}},
			{"brave", "Brave", nil,
				joinApps(apps, "Brave browser.app/Contents/MacOS/Brave browser"),
				[]string{filepath.Join(home, "Library", "Application Support", "BraveSoftware", "Brave-browser")}},
		}
		return specs
	case "windows":
		local := os.Getenv("LOCALAPPDATA")
		pf := os.Getenv("ProgramFiles")
		pf86 := os.Getenv("ProgramFiles(x86)")
		return []chromiumSpec{
			{"google-chrome", "Google Chrome", nil,
				[]string{filepath.Join(pf, "Google", "Chrome", "Application", "chrome.exe"),
					filepath.Join(pf86, "Google", "Chrome", "Application", "chrome.exe"),
					filepath.Join(local, "Google", "Chrome", "Application", "chrome.exe")},
				[]string{filepath.Join(local, "Google", "Chrome", "User Data")}},
			{"chromium", "Chromium", nil,
				[]string{filepath.Join(local, "Chromium", "Application", "chrome.exe")},
				[]string{filepath.Join(local, "Chromium", "User Data")}},
			{"microsoft-edge", "Microsoft Edge", nil,
				[]string{filepath.Join(pf, "Microsoft", "Edge", "Application", "msedge.exe"),
					filepath.Join(pf86, "Microsoft", "Edge", "Application", "msedge.exe")},
				[]string{filepath.Join(local, "Microsoft", "Edge", "User Data")}},
			{"brave", "Brave", nil,
				[]string{filepath.Join(pf, "BraveSoftware", "Brave-browser", "Application", "brave.exe"),
					filepath.Join(pf86, "BraveSoftware", "Brave-browser", "Application", "brave.exe"),
					filepath.Join(local, "BraveSoftware", "Brave-browser", "Application", "brave.exe")},
				[]string{filepath.Join(local, "BraveSoftware", "Brave-browser", "User Data")}},
		}
	default: // linux and other unix-like
		return []chromiumSpec{
			{"google-chrome", "Google Chrome", []string{"google-chrome-stable", "google-chrome"},
				nil, []string{filepath.Join(home, ".config", "google-chrome")}},
			{"chromium", "Chromium", []string{"chromium", "chromium-browser"},
				nil, []string{filepath.Join(home, ".config", "chromium")}},
			{"microsoft-edge", "Microsoft Edge", []string{"microsoft-edge", "microsoft-edge-stable"},
				nil, []string{filepath.Join(home, ".config", "microsoft-edge")}},
			{"brave", "Brave", []string{"brave-browser", "brave-browser-stable"},
				nil, []string{filepath.Join(home, ".config", "BraveSoftware", "Brave-browser")}},
		}
	}
}

func joinApps(apps []string, rel string) []string {
	out := make([]string, 0, len(apps))
	for _, a := range apps {
		out = append(out, filepath.Join(a, rel))
	}
	return out
}

// firefoxExe finds the Firefox executable.
func firefoxExe() string {
	home := homeDir()
	switch runtime.GOOS {
	case "darwin":
		for _, p := range []string{"/Applications/Firefox.app/Contents/MacOS/firefox",
			filepath.Join(home, "Applications", "Firefox.app/Contents/MacOS/firefox")} {
			if executable(p) {
				return p
			}
		}
		return lookPath("firefox", "firefox-bin")
	case "windows":
		for _, base := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)")} {
			p := filepath.Join(base, "Mozilla Firefox", "firefox.exe")
			if executable(p) {
				return p
			}
		}
		return lookPath("firefox.exe", "firefox")
	default:
		return lookPath("firefox", "firefox-esr", "firefox-bin")
	}
}

func firefoxProfilesIni() string {
	home := homeDir()
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "Firefox", "profiles.ini")
	case "windows":
		return filepath.Join(env("APPDATA", filepath.Join(home, "AppData", "Roaming")), "Mozilla", "Firefox", "profiles.ini")
	default:
		return filepath.Join(home, ".mozilla", "firefox", "profiles.ini")
	}
}

// discover returns every installed browser with metadata profiles. A browser whose executable cannot be found is
// skipped; a missing profile directory still yields a synthetic default profile so the default browser profile works.
func discover() []browser {
	var out []browser
	for _, spec := range chromiumSpecs() {
		exe := ""
		if len(spec.exeNames) > 0 {
			exe = lookPath(spec.exeNames...)
		}
		if exe == "" {
			for _, p := range spec.exePaths {
				if executable(p) {
					exe = p
					break
				}
			}
		}
		if exe == "" {
			continue
		}
		dataDir := firstExistingDir(spec.dataDirs)
		b := browser{
			ID:      "chromium-" + spec.slug,
			Name:    spec.name,
			Vendor:  VendorChromium,
			Exe:     exe,
			DataDir: dataDir,
		}
		b.Profiles = chromiumProfiles(b.ID, dataDir)
		out = append(out, b)
	}
	if exe := firefoxExe(); exe != "" {
		b := browser{
			ID:      "firefox-default",
			Name:    "Firefox",
			Vendor:  VendorFirefox,
			Exe:     exe,
			Firefox: true,
		}
		b.Profiles = firefoxProfiles(firefoxProfilesIni())
		out = append(out, b)
	}
	return out
}

func firstExistingDir(candidates []string) string {
	for _, d := range candidates {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			return d
		}
	}
	return ""
}

func chromiumProfiles(browserID, dataDir string) []profile {
	dirs := []string{}
	if dataDir != "" {
		entries, err := os.ReadDir(dataDir)
		if err == nil {
			for _, e := range entries {
				if !e.IsDir() {
					continue
				}
				name := e.Name()
				if name == "Default" || strings.HasPrefix(name, "Profile ") {
					dirs = append(dirs, name)
				}
			}
		}
	}
	sort.Strings(dirs)
	if len(dirs) == 0 {
		dirs = []string{"Default"}
	}
	used := map[string]bool{}
	profiles := make([]profile, 0, len(dirs))
	for i, dir := range dirs {
		slug := profileSlug(dir)
		id := browserID + ":" + slug
		if used[id] {
			id = browserID + ":" + slug + "-" + itoa(i)
		}
		used[id] = true
		profiles = append(profiles, profile{
			ID:        id,
			Name:      dir,
			IsDefault: dir == "Default" || (i == 0 && !hasDefault(dirs)),
			Dir:       dir,
		})
	}
	return profiles
}

func hasDefault(dirs []string) bool {
	for _, d := range dirs {
		if d == "Default" {
			return true
		}
	}
	return false
}

// firefoxProfile is one [ProfileN] section.
type firefoxProfile struct {
	Name      string
	Path      string
	IsDefault bool
}

// firefoxProfiles parses profiles.ini without touching any profile data files.
func firefoxProfiles(iniPath string) []profile {
	sections := map[string]map[string]string{}
	order := []string{}
	defaultPath := ""
	f, err := os.Open(iniPath)
	if err == nil {
		defer f.Close()
		scanner := bufio.NewScanner(f)
		section := ""
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
				section = strings.TrimSpace(line[1 : len(line)-1])
				if _, ok := sections[section]; !ok {
					sections[section] = map[string]string{}
					order = append(order, section)
				}
				continue
			}
			if i := strings.IndexByte(line, '='); i > 0 && section != "" {
				k := strings.TrimSpace(line[:i])
				v := strings.TrimSpace(line[i+1:])
				sections[section][strings.ToLower(k)] = v
			}
		}
		// [Install*] sections name the default profile path.
		for _, name := range order {
			if strings.HasPrefix(name, "Install") {
				if p := sections[name]["default"]; p != "" {
					defaultPath = p
				}
			}
		}
	}

	var out []profile
	usedIDs := map[string]bool{}
	for _, name := range order {
		if !strings.HasPrefix(name, "Profile") {
			continue
		}
		vals := sections[name]
		dir := vals["path"]
		profileName := vals["name"]
		if profileName == "" {
			profileName = filepath.Base(dir)
		}
		isDefault := vals["default"] == "1" || (defaultPath != "" && sameProfilePath(defaultPath, dir))
		baseID := "firefox-default:" + profileSlug(profileName)
		id := baseID
		for suffix := 2; usedIDs[id]; suffix++ {
			id = fmt.Sprintf("%s-%d", baseID, suffix)
		}
		usedIDs[id] = true
		out = append(out, profile{
			ID:         id,
			Name:       profileName,
			IsDefault:  isDefault,
			LaunchName: profileName,
			Dir:        dir,
		})
	}
	if len(out) == 0 {
		// Firefox installed but never launched: opening without -P uses its default profile.
		out = []profile{{ID: "firefox-default:default", Name: "Default", IsDefault: true}}
	}
	// If no section was marked default, the first listed profile is the default.
	marked := false
	for _, p := range out {
		if p.IsDefault {
			marked = true
			break
		}
	}
	if !marked {
		out[0].IsDefault = true
	}
	return out
}

func sameProfilePath(a, b string) bool {
	a = strings.TrimPrefix(filepath.ToSlash(a), "./")
	b = strings.TrimPrefix(filepath.ToSlash(b), "./")
	return strings.EqualFold(a, b) || filepath.Base(a) == filepath.Base(b)
}

func profileSlug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "profile"
	}
	return out
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var buf [20]byte
	n := len(buf)
	for i > 0 {
		n--
		buf[n] = byte('0' + i%10)
		i /= 10
	}
	return string(buf[n:])
}
