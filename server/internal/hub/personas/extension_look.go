package personas

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing/fstest"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
)

const formatVersion = 1

// BuildExtensionLookFS assembles the in-memory persona package filesystem and stable cache key for an extension look.
// It keeps every declared avatar/dot file plus whitelisted optional persona.json (for tiered looks), tiers/**.{json,png}
// and pet/*.{json,png} assets, stamping the extension source and default app_icon_fallback onto the root manifest.
func BuildExtensionLookFS(lp extwire.LookPackage, l extension.LookItem) (string, fstest.MapFS, error) {
	declared := l.Files()
	allowed := map[string]bool{}
	for _, f := range declared {
		if _, ok := lp.Files[f]; !ok {
			return "", nil, fmt.Errorf("%s: missing", f)
		}
		allowed[f] = true
	}
	names := slices.Clone(declared)
	for _, f := range slices.Sorted(maps.Keys(lp.Files)) {
		if !allowed[f] && ExtensionLookExtraAllowed(f) {
			allowed[f] = true
			names = append(names, f)
		}
	}
	var key strings.Builder
	fmt.Fprintf(&key, "%s\x00%s\x00%s", lp.Extension, lp.Version, l.ID)
	key.Write(lp.Item)
	for _, f := range names {
		b := lp.Files[f]
		fmt.Fprintf(&key, "\x00%s\x00%d\x00%x", f, len(b), fnv64(b))
	}
	manifest, err := extensionLookManifest(lp, l)
	if err != nil {
		return "", nil, err
	}
	fsys := fstest.MapFS{"persona.json": &fstest.MapFile{Data: manifest, Mode: 0o644}}
	for _, f := range names {
		if f == "persona.json" {
			continue
		}
		fsys[f] = &fstest.MapFile{Data: lp.Files[f], Mode: 0o644}
	}
	return key.String(), fsys, nil
}

// ExtensionLookCacheKey returns the cache key for lp/l without constructing the filesystem.
func ExtensionLookCacheKey(lp extwire.LookPackage, l extension.LookItem) (string, error) {
	declared := l.Files()
	allowed := map[string]bool{}
	for _, f := range declared {
		if _, ok := lp.Files[f]; !ok {
			return "", fmt.Errorf("%s: missing", f)
		}
		allowed[f] = true
	}
	names := slices.Clone(declared)
	for _, f := range slices.Sorted(maps.Keys(lp.Files)) {
		if !allowed[f] && ExtensionLookExtraAllowed(f) {
			allowed[f] = true
			names = append(names, f)
		}
	}
	var key strings.Builder
	fmt.Fprintf(&key, "%s\x00%s\x00%s", lp.Extension, lp.Version, l.ID)
	key.Write(lp.Item)
	for _, f := range names {
		b := lp.Files[f]
		fmt.Fprintf(&key, "\x00%s\x00%d\x00%x", f, len(b), fnv64(b))
	}
	return key.String(), nil
}

// ExtensionLookExtraAllowed whitelists optional persona-package files carried by a LookPackage beyond l.Files():
// persona.json (for tiered looks), tiers/**.{json,png}, and pet/*.{json,png}.
func ExtensionLookExtraAllowed(name string) bool {
	clean := path.Clean(name)
	if name == "" || path.IsAbs(name) || clean != name || strings.HasPrefix(clean, "../") || clean == ".." {
		return false
	}
	for _, part := range strings.Split(clean, "/") {
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	if clean == "persona.json" {
		return true
	}
	if strings.HasPrefix(clean, "tiers/") && (strings.HasSuffix(clean, ".json") || strings.HasSuffix(clean, ".png")) {
		return true
	}
	if strings.HasPrefix(clean, "pet/") && !strings.Contains(strings.TrimPrefix(clean, "pet/"), "/") &&
		(strings.HasSuffix(clean, ".json") || strings.HasSuffix(clean, ".png")) {
		return true
	}
	return false
}

// StampExtensionManifest ensures a manifest carries the extension source and default app_icon_fallback.
func StampExtensionManifest(raw []byte, extID, extName string) []byte {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return raw
	}
	m["app_icon_fallback"] = extension.DefaultLook
	m["source"] = map[string]any{"kind": "extension", "extension": extID, "extension_name": extName}
	if out, err := json.Marshal(m); err == nil {
		return out
	}
	return raw
}

func extensionLookManifest(lp extwire.LookPackage, l extension.LookItem) ([]byte, error) {
	if raw, ok := lp.Files["persona.json"]; ok {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("persona.json: %w", err)
		}
		if m["tiers"] != nil {
			return StampExtensionManifest(raw, lp.Extension, lp.ExtensionName), nil
		}
	}
	return json.Marshal(LookManifest(lp, l))
}

// LookManifest builds the persona.json (format 1) of an extension's look. A look without a dot gets its largest
// avatar PNG as idle.
func LookManifest(lp extwire.LookPackage, l extension.LookItem) map[string]any {
	avatar := map[string]any{"sizes": l.Avatar.Sizes}
	if l.Avatar.Safe > 0 {
		avatar["safe"] = l.Avatar.Safe
	}
	if l.Avatar.SVG != "" {
		avatar["svg"] = l.Avatar.SVG
	}
	if l.Avatar.Dark != nil {
		avatar["dark"] = l.Avatar.Dark
	}
	var dot any = l.Dot
	if l.Dot == nil {
		largest, file := 0, ""
		for side, f := range l.Avatar.Sizes {
			if n, _ := strconv.Atoi(side); n > largest {
				largest, file = n, f
			}
		}
		dot = map[string]any{"size": largest, "states": map[string]any{"idle": map[string]any{"file": file}}}
	}
	m := map[string]any{
		"format": formatVersion, "id": l.ID, "name": l.Name, "avatar": avatar, "dot": dot,
		"app_icon_fallback": extension.DefaultLook,
		"source":            map[string]any{"kind": "extension", "extension": lp.Extension, "extension_name": lp.ExtensionName},
	}
	if l.Subtitle != "" {
		m["subtitle"] = l.Subtitle
	}
	if len(l.Names) > 0 {
		m["names"] = l.Names
	}
	if len(l.Subtitles) > 0 {
		m["subtitles"] = l.Subtitles
	}
	if l.Colors != nil {
		m["colors"] = l.Colors
	}
	return m
}

func fnv64(b []byte) uint64 {
	h := uint64(14695981039346656037)
	for _, c := range b {
		h ^= uint64(c)
		h *= 1099511628211
	}
	return h
}

// Rev sums the package files (and optional salt such as a tier manifest) into a 16-hex-char revision.
func Rev(fsys fs.FS, salt string, names []string) (string, error) {
	sort.Strings(names)
	sum := sha256.New()
	sum.Write([]byte(salt))
	for _, f := range names {
		b, err := fs.ReadFile(fsys, f)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(sum, "%s\x00%d\x00", f, len(b))
		sum.Write(b)
	}
	return hex.EncodeToString(sum.Sum(nil))[:16], nil
}
