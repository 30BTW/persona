package proto

import (
	"bytes"
	"encoding/json"
)

// HasEncodedMemoryInjectionsKey reports whether raw JSON might contain a
// memory_injections key, including unicode-escaped JSON object keys.
func HasEncodedMemoryInjectionsKey(raw json.RawMessage) bool {
	return bytes.Contains(raw, []byte("memory_injections")) || bytes.Contains(raw, []byte(`\u`))
}

// StripItemMemoryInjectionsJSON removes any memory_injections property from a
// JSON-encoded transcript item object.
func StripItemMemoryInjectionsJSON(raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) == 0 || !HasEncodedMemoryInjectionsKey(raw) {
		return raw, false
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return raw, false
	}
	if _, has := obj["memory_injections"]; !has {
		return raw, false
	}
	delete(obj, "memory_injections")
	out, err := json.Marshal(obj)
	if err != nil {
		return raw, false
	}
	return out, true
}

func stripItemArrayMemoryInjectionsJSON(raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) == 0 || !HasEncodedMemoryInjectionsKey(raw) {
		return raw, false
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil || len(list) == 0 {
		return raw, false
	}
	changed := false
	for i, elem := range list {
		if stripped, ok := StripItemMemoryInjectionsJSON(elem); ok {
			list[i] = stripped
			changed = true
		}
	}
	if !changed {
		return raw, false
	}
	out, err := json.Marshal(list)
	if err != nil {
		return raw, false
	}
	return out, true
}

// StripTurnOriginMemoryInjectionsJSON removes any memory_injections property
// from opening, user_items, and brief_items inside a JSON-encoded TurnOrigin.
func StripTurnOriginMemoryInjectionsJSON(raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) == 0 || !HasEncodedMemoryInjectionsKey(raw) {
		return raw, false
	}
	var origin map[string]json.RawMessage
	if json.Unmarshal(raw, &origin) != nil || origin == nil {
		return raw, false
	}
	changed := false
	if opening, ok := origin["opening"]; ok {
		if stripped, strippedOK := StripItemMemoryInjectionsJSON(opening); strippedOK {
			origin["opening"] = stripped
			changed = true
		}
	}
	for _, field := range [...]string{"user_items", "brief_items"} {
		if arr, ok := origin[field]; ok {
			if stripped, strippedOK := stripItemArrayMemoryInjectionsJSON(arr); strippedOK {
				origin[field] = stripped
				changed = true
			}
		}
	}
	if !changed {
		return raw, false
	}
	out, err := json.Marshal(origin)
	if err != nil {
		return raw, false
	}
	return out, true
}

// StripSessionItemsPayloadMemoryInjectionsJSON removes memory_injections from
// both top-level items and nested turn_origin (opening, user_items, brief_items)
// inside a JSON-encoded session.items / session.items_window payload.
func StripSessionItemsPayloadMemoryInjectionsJSON(raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) == 0 || !HasEncodedMemoryInjectionsKey(raw) {
		return raw, false
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		return raw, false
	}
	changed := false
	if itemsRaw, ok := doc["items"]; ok {
		if stripped, strippedOK := stripItemArrayMemoryInjectionsJSON(itemsRaw); strippedOK {
			doc["items"] = stripped
			changed = true
		}
	}
	if originRaw, ok := doc["turn_origin"]; ok {
		if stripped, strippedOK := StripTurnOriginMemoryInjectionsJSON(originRaw); strippedOK {
			doc["turn_origin"] = stripped
			changed = true
		}
	}
	if !changed {
		return raw, false
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return raw, false
	}
	return out, true
}
