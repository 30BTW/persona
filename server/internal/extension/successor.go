package extension

import (
	"encoding/json"
	"reflect"
	"slices"
)

// OffersEvery reports whether next has every contribution of needed (Manifest.Contributions of what it replaces).
func OffersEvery(needed map[string][]string, next *Manifest) bool {
	for point, ids := range needed {
		offered := next.Items(point)
		for _, id := range ids {
			if !slices.Contains(offered, id) {
				return false
			}
		}
	}
	return true
}

// CoversNodeProgram reports whether next runs on computers everywhere old does and answers the same calls.
func CoversNodeProgram(old, next *Manifest) bool {
	required := old.NodeProgram()
	if required == nil {
		return true
	}
	offered := next.NodeProgram()
	if offered == nil || required.Machines != offered.Machines || !slices.Equal(required.Systems(), offered.Systems()) ||
		required.HTTP && !offered.HTTP || required.SpeaksRPC() && !offered.SpeaksRPC() {
		return false
	}
	for platform := range required.Command.ByPlatform {
		if offered.Command.ByPlatform[platform] == "" {
			return false
		}
	}
	before, after := old.NodeMachines(), next.NodeMachines()
	return before != nil && after != nil && before.Items != nil && after.Items != nil &&
		reflect.DeepEqual(before.MinItems, after.MinItems) && reflect.DeepEqual(before.MaxItems, after.MaxItems) &&
		slices.Equal(slices.Sorted(slices.Values(before.Items.OS)), slices.Sorted(slices.Values(after.Items.OS)))
}

// SingleMachinePicker reports whether manifest's only setting picks at most one computer, one running system, to run its
// program on, and saved fits it.
func SingleMachinePicker(manifest *Manifest, system string, saved json.RawMessage) bool {
	if !slices.Equal(manifest.Node.Systems(), []string{system}) {
		return false
	}
	schema, err := ParseSchema(manifest.Configuration)
	if err != nil || schema == nil || len(schema.Fields) != 1 || schema.CheckSaved(saved) != nil {
		return false
	}
	field := schema.Fields[0]
	var defaults []string
	if len(field.Default) != 0 && (json.Unmarshal(field.Default, &defaults) != nil || len(defaults) != 0) {
		return false
	}
	return field.Name == manifest.Node.Machines && field.Type == "array" && field.Items != nil && field.Items.Format == "machine" &&
		slices.Equal(field.Items.OS, []string{system}) && field.MaxItems != nil && *field.MaxItems == 1 &&
		(field.MinItems == nil || *field.MinItems == 0) && !field.Required
}

// HandoffVersionAccepted decides whether a market release may be offered for a
// slot. The first SourceBuiltin -> market handoff skips cross-source SemVer
// ordering: an equal or lower market version still replaces the compiled
// implementation. Once the row is a market installation, only NewerVersion
// accepts. A malformed version is never accepted on the market path.
func HandoffVersionAccepted(firstHandoff bool, marketVersion, installedVersion string) bool {
	if marketVersion == "" {
		return false
	}
	if firstHandoff {
		return true
	}
	return NewerVersion(marketVersion, installedVersion)
}
