package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

type trustSettingInput struct {
	Machine   string `json:"machine"`
	Directory string `json:"directory"`
	Access    string `json:"access"`
}

// ParseTrustSettingValue decodes and validates the JSON payload for tasks.trust add/remove.
func ParseTrustSettingValue(raw json.RawMessage) (machine, directory, access string, err error) {
	var v trustSettingInput
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", "", "", errors.New(`value must be {"machine", "directory", "access"}`)
	}
	switch access = strings.TrimSpace(v.Access); access {
	case "":
		access = "edit"
	case "edit", "read":
	default:
		return "", "", "", errors.New(`access must be "edit" or "read"`)
	}
	return strings.TrimSpace(v.Machine), strings.TrimSpace(v.Directory), access, nil
}

// NormalizeOfflineTrustDir lexically normalizes a POSIX absolute path, Windows drive path, or ~/... path
// without requiring a live machine's Home directory.
func NormalizeOfflineTrustDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	if isWindowsDrivePath(dir) {
		return proto.NodeClean(dir)
	}
	if dir == "~" {
		return "~"
	}
	if strings.HasPrefix(dir, "~/") && !strings.Contains(dir, "\\") {
		cleaned := path.Clean(dir)
		if cleaned == "~" || strings.HasPrefix(cleaned, "~/") {
			return cleaned
		}
		return ""
	}
	if !path.IsAbs(dir) || strings.Contains(dir, "\\") {
		return ""
	}
	return path.Clean(dir)
}

// ResolveStoredTrustMachine matches query against machine IDs present in tasks.trust,
// preferring an exact ID match and falling back to a unique case-insensitive match.
func ResolveStoredTrustMachine(have map[string]bool, query string) (string, bool, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return "", false, nil
	}
	var ciMatches []string
	seen := map[string]bool{}
	for k := range have {
		km, _, _, ok := splitTrustSettingKey(k)
		if !ok {
			continue
		}
		if km == query {
			return km, true, nil
		}
		if strings.EqualFold(km, query) && !seen[km] {
			seen[km] = true
			ciMatches = append(ciMatches, km)
		}
	}
	switch len(ciMatches) {
	case 0:
		return "", false, nil
	case 1:
		return ciMatches[0], true, nil
	default:
		slices.Sort(ciMatches)
		return "", false, fmt.Errorf("ambiguous offline machine %q in tasks.trust (matches: %s); specify exact casing",
			query, strings.Join(ciMatches, ", "))
	}
}

// FormatTrustList renders the remembered tasks.trust entries for persona_settings get.
func FormatTrustList(have map[string]bool, coversTree func(machine, dir string) bool) string {
	if len(have) == 0 {
		return "No kind of task is remembered: every task that changes files waits for Start on its plan card."
	}
	keys := make([]string, 0, len(have))
	for k := range have {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	b.WriteString("Tasks that start without asking (machine, directory, access):\n")
	for _, k := range keys {
		machine, dir, mode, ok := splitTrustSettingKey(k)
		if !ok {
			fmt.Fprintf(&b, "- %q: only a task whose machine|directory|access is exactly this\n", k)
			continue
		}
		scope := "and every directory under it"
		if !coversTree(machine, dir) {
			scope = "only this exact directory"
		}
		fmt.Fprintf(&b, "- %s %s (%s), %s\n", machine, dir, scope, mode)
	}
	return strings.TrimRight(b.String(), "\n")
}

// ResolveTrustRemove resolves a tasks.trust remove request against either a known machine from the
// current device inventory or a residual machine present in tasks.trust.
func ResolveTrustRemove(
	have map[string]bool,
	known bool,
	knownID, knownName string,
	normalizeKnown func(string) string,
	machine, rawDir, access, knownMachines string,
) (name, dir string, match func(string) bool, err error) {
	if !known {
		return MatchOfflineTrustRemove(have, machine, rawDir, access, knownMachines)
	}
	name = knownName
	if name == "" {
		name = knownID
	}
	dir, match, err = MatchKnownTrustRemove(have, knownID, rawDir, access, normalizeKnown)
	if err != nil || match != nil {
		return name, dir, match, err
	}
	if knownID != machine {
		if tid, ok, rerr := ResolveStoredTrustMachine(have, machine); rerr == nil && ok && tid != knownID {
			return MatchOfflineTrustRemove(have, machine, rawDir, access, knownMachines)
		}
	}
	return name, dir, nil, nil
}

// MatchKnownTrustRemove builds a removal matcher for a machine present in the current device inventory.
// When no entry matches, match is nil and err is nil so callers can report "Not remembered".
func MatchKnownTrustRemove(have map[string]bool, machineID, rawDir, access string, normalize func(string) string) (string, func(string) bool, error) {
	norm := func(d string) string {
		if normalize != nil {
			if out := normalize(d); out != "" {
				return out
			}
		}
		return NormalizeOfflineTrustDir(d)
	}
	dir := norm(rawDir)
	match, displayDir := buildTrustRemoveMatcher(machineID, rawDir, dir, access, norm)
	n := countTrustMatches(have, match)
	if dir == "" && n == 0 {
		return "", nil, fmt.Errorf("directory %q must be an absolute path or start with ~/", rawDir)
	}
	if n == 0 {
		return displayDir, nil, nil
	}
	return displayDir, match, nil
}

// MatchOfflineTrustRemove resolves and builds an exact-entry removal matcher for an offline or
// decommissioned machine that is no longer in the current device inventory.
func MatchOfflineTrustRemove(have map[string]bool, machine, rawDir, access, knownMachines string) (string, string, func(string) bool, error) {
	targetID, found, err := ResolveStoredTrustMachine(have, machine)
	if err != nil {
		return "", "", nil, err
	}
	if !found {
		return "", "", nil, fmt.Errorf("unknown machine %q: no remembered tasks.trust entry for it (machines: %s)", machine, knownMachines)
	}
	dir := NormalizeOfflineTrustDir(rawDir)
	match, displayDir := buildTrustRemoveMatcher(targetID, rawDir, dir, access, NormalizeOfflineTrustDir)
	n := countTrustMatches(have, match)
	if dir == "" && n == 0 {
		return "", "", nil, fmt.Errorf("directory %q must be an absolute path or start with ~/", rawDir)
	}
	if n == 0 {
		return "", "", nil, fmt.Errorf("no remembered %s entry on %s for %s (get lists them)", access, targetID, displayDir)
	}
	return targetID, displayDir, match, nil
}

func buildTrustRemoveMatcher(machineID, rawDir, normDir, access string, norm func(string) string) (func(string) bool, string) {
	if normDir != "" {
		return func(k string) bool {
			km, kd, md, ok := splitTrustSettingKey(k)
			if !ok || km != machineID || md != access {
				return false
			}
			kdNorm := norm(kd)
			return kdNorm != "" && trustSettingDirEqual(kdNorm, normDir)
		}, normDir
	}
	if rawDir == "" {
		return nil, ""
	}
	return func(k string) bool {
		km, kd, md, ok := splitTrustSettingKey(k)
		return ok && km == machineID && md == access && kd == rawDir
	}, rawDir
}

func countTrustMatches(have map[string]bool, match func(string) bool) int {
	if match == nil {
		return 0
	}
	n := 0
	for k := range have {
		if match(k) {
			n++
		}
	}
	return n
}

func splitTrustSettingKey(key string) (machine, dir, mode string, ok bool) {
	parts := strings.Split(key, "|")
	if len(parts) != 3 || (parts[2] != "read" && parts[2] != "edit") {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

func isWindowsDrivePath(p string) bool {
	if len(p) < 3 || p[1] != ':' || (p[2] != '\\' && p[2] != '/') {
		return false
	}
	c := p[0] | 0x20
	return 'a' <= c && c <= 'z'
}

func trustSettingDirEqual(a, b string) bool {
	if isWindowsDrivePath(a) || isWindowsDrivePath(b) {
		return isWindowsDrivePath(a) && isWindowsDrivePath(b) && strings.EqualFold(a, b)
	}
	return a == b
}
