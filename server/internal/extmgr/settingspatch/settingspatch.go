// Package settingspatch holds the pure JSON setting-read and patch rules shared
// by the extension manager's settings card and its restart replay. It has no
// Manager or registry dependency so the same code runs in the root package and
// in tests without a hub.
//
//persona:layer library
package settingspatch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/proto"
)

// IsJSONNull reports whether v is a JSON null literal (surrounding whitespace allowed).
func IsJSONNull(v json.RawMessage) bool {
	return string(bytes.TrimSpace(v)) == "null"
}

// IsAssistantEditableObjectList reports whether f is a plain object list the
// assistant form may edit (flat scalar items, no secret or host-owned _id).
func IsAssistantEditableObjectList(f extension.Field) bool {
	if f.EntryList() || !f.ObjectList() || f.Secret != nil || f.ClearsSecret || proto.SecretKey(f.Name) ||
		f.MaxItems == nil || *f.MaxItems < 1 || len(f.Items.Fields) == 0 {
		return false
	}
	for _, sub := range f.Items.Fields {
		if sub.Name == "_id" || sub.Secret != nil || sub.ClearsSecret || proto.SecretKey(sub.Name) {
			return false
		}
		switch sub.Type {
		case "string", "boolean", "integer", "number":
		default:
			return false
		}
	}
	return true
}

// AssistantPreservedListFields names the list fields hidden from the assistant
// form and preserved across assistant saves.
func AssistantPreservedListFields(fields []extension.Field) map[string]bool {
	hidden := map[string]bool{}
	for _, f := range fields {
		if f.EntryList() || f.ObjectList() && !IsAssistantEditableObjectList(f) {
			hidden[f.Name] = true
		}
	}
	return hidden
}

// SavedSettings decodes a saved configuration object by field.
func SavedSettings(raw json.RawMessage) map[string]json.RawMessage {
	saved := map[string]json.RawMessage{}
	_ = json.Unmarshal(raw, &saved)
	return saved
}

// NormalizeSavedConfig reads a stored configuration in the spelling the
// executor sees after a restart: canonical keys and ordinary decimal notation.
// The stored bytes and the revision used for write protection are untouched.
func NormalizeSavedConfig(s *extension.Schema, raw json.RawMessage) (map[string]json.RawMessage, error) {
	// A value saved before a restart (for example 5e-1) must render the same way
	// as the canonical args replayed after the restart, so the card digest matches.
	raw = approval.ExecutionJSON(raw)
	normalized, _, err := s.NormalizeKVStringLists(raw)
	// Migration diagnostics can contain the original contents of a hidden row.
	if err != nil {
		return nil, errors.New("could not read saved extension settings")
	}
	saved := SavedSettings(normalized)
	// A schema downgrade must not expose undeclared columns from an older row.
	if s != nil {
		for _, f := range s.Fields {
			if !IsAssistantEditableObjectList(f) || saved[f.Name] == nil {
				continue
			}
			part, _ := json.Marshal(map[string]json.RawMessage{f.Name: saved[f.Name]})
			if s.CheckPartial(part) != nil {
				return nil, errors.New("could not read saved extension list")
			}
		}
	}
	return saved, nil
}

// NormalizeValue canonicalizes an incoming setting value to the same spelling a
// restart replays, before validation and digesting.
func NormalizeValue(v json.RawMessage) json.RawMessage {
	return approval.ExecutionJSON(v)
}

// ParsePatch canonicalizes an incoming object patch and decodes it, so the
// card digest and a restart replay see identical bytes.
func ParsePatch(v json.RawMessage) (map[string]json.RawMessage, error) {
	normalized := NormalizeValue(v)
	var patch map[string]json.RawMessage
	if err := json.Unmarshal(normalized, &patch); err != nil || patch == nil {
		return nil, errors.New(`value must be an object of the fields to change, like {"<field>": <value>}`)
	}
	return patch, nil
}

// FieldNamed returns the schema field with name, or nil.
func FieldNamed(fields []extension.Field, name string) *extension.Field {
	for i := range fields {
		if fields[i].Name == name {
			return &fields[i]
		}
	}
	return nil
}

// PatchSettings applies the fields of patch to saved (null deletes one, an
// object field takes its own fields the same way) and says which are not the
// form's.
func PatchSettings(fields []extension.Field, saved, patch map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	next := maps.Clone(saved)
	if next == nil {
		next = map[string]json.RawMessage{}
	}
	for k, v := range patch {
		f := FieldNamed(fields, k)
		if f == nil {
			return nil, fmt.Errorf("there is no setting %q (get lists them)", k)
		}
		if IsJSONNull(v) {
			delete(next, k)
			continue
		}
		if f.Type != "object" {
			next[k] = v
			continue
		}
		var sub map[string]json.RawMessage
		if json.Unmarshal(v, &sub) != nil || sub == nil {
			return nil, fmt.Errorf("%s: an object of its fields to change", k)
		}
		group := map[string]json.RawMessage{}
		if old, ok := next[k]; ok {
			_ = json.Unmarshal(old, &group)
		}
		for sk, sv := range sub {
			if FieldNamed(f.Fields, sk) == nil {
				return nil, fmt.Errorf("%s has no setting %q (get lists them)", k, sk)
			}
			if IsJSONNull(sv) {
				delete(group, sk)
			} else {
				group[sk] = sv
			}
		}
		if len(group) == 0 {
			delete(next, k)
		} else {
			next[k], _ = json.Marshal(group)
		}
	}
	return next, nil
}
