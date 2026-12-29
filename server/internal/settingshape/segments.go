package settingshape

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// Segment is the part of a flat settings object that one feature owns. Its values stay private to the feature; its
// codec reads and writes only the feature's own members, and SegmentKeys names them. The settings struct holds the
// segment in a named field tagged `json:"-"`, never embedded: an embedded codec would replace the struct's own.
type Segment interface {
	json.Marshaler
	json.Unmarshaler
	SegmentKeys() []string
}

// Segmented is a settings struct that lists its segments. The segments point into the receiver.
type Segmented interface {
	SettingSegments() []Segment
}

// Keys lists the JSON member names struct type T declares, for a segment's SegmentKeys.
func Keys[T any]() []string { return declaredNames(reflect.TypeFor[T]()) }

// Image is a segment's saved value as an undo compares it: null tells "never set" from a saved default.
func Image[T any](saved *T) json.RawMessage {
	raw, _ := json.Marshal(saved)
	return raw
}

// Take saves patch's value over dst if patch has one.
func Take[T any](dst **T, patch *T) {
	if patch != nil {
		*dst = patch
	}
}

// MarshalFlat encodes fields, a struct without a codec of its own, and appends the members of each segment. A name fields
// declares hides the segment's member, even when it is left out as empty: a view shows the effective value under the
// stored one's name, as it does over an embedded field. CheckRoundTrip refuses such a clash in a settings type.
func MarshalFlat(fields any, segments []Segment) ([]byte, error) {
	out, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	declared := declaredNames(reflect.TypeOf(fields))
	for _, seg := range segments {
		raw, err := json.Marshal(seg)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(seg.SegmentKeys(), func(key string) bool { return slices.Contains(declared, key) }) {
			var members map[string]json.RawMessage
			if err := json.Unmarshal(raw, &members); err != nil {
				return nil, err
			}
			for _, name := range declared {
				delete(members, name)
			}
			if raw, err = json.Marshal(members); err != nil {
				return nil, err
			}
		}
		if !isObject(out) || !isObject(raw) {
			return nil, fmt.Errorf("settingshape: %T does not encode to a JSON object", seg)
		}
		if members := raw[1 : len(raw)-1]; len(members) > 0 {
			out = out[:len(out)-1]
			if len(out) > 1 {
				out = append(out, ',')
			}
			out = append(append(out, members...), '}')
		}
	}
	return out, nil
}

// UnmarshalFlat decodes data into fields, a pointer to a struct without a codec of its own, and into each segment.
// Each takes the members it declares, so an absent member leaves its value as it was. A member of the wrong type does not
// stop the others: they are decoded and the first error is returned, as encoding/json does for a single struct.
func UnmarshalFlat(data []byte, fields any, segments []Segment) error {
	first := json.Unmarshal(data, fields)
	for _, seg := range segments {
		if err := unmarshalSegment(data, seg); first == nil {
			first = err
		}
	}
	return first
}

// UnmarshalSegments decodes data into the segments alone, for a request type fields that already decoded its own members. A
// name fields declares is left to it, as MarshalFlat does.
func UnmarshalSegments(data []byte, fields any, segments []Segment) error {
	declared := declaredNames(reflect.TypeOf(fields))
	hidden := func(name string) bool {
		return slices.ContainsFunc(declared, func(d string) bool { return strings.EqualFold(d, name) })
	}
	for _, seg := range segments {
		data := data
		if slices.ContainsFunc(seg.SegmentKeys(), hidden) {
			var err error
			if data, err = dropMembers(data, hidden); err != nil {
				return err
			}
		}
		if err := unmarshalSegment(data, seg); err != nil {
			return err
		}
	}
	return nil
}

// dropMembers copies the object data without the members drop names. The others keep their order and their repeats, so
// they decode as they would from data itself. Data that is no object is returned as it is.
func dropMembers(data []byte, drop func(string) bool) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return data, err
	}
	out := []byte{'{'}
	for dec.More() {
		name, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		if drop(name.(string)) {
			continue
		}
		key, err := json.Marshal(name)
		if err != nil {
			return nil, err
		}
		if len(out) > 1 {
			out = append(out, ',')
		}
		out = append(append(append(out, key...), ':'), value...)
	}
	return append(out, '}'), nil
}

func unmarshalSegment(data []byte, seg Segment) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	return json.Unmarshal(data, seg)
}

// segmentKeys lists the members v's segments own, or nil when v has none.
func segmentKeys(v any) []string {
	owner, ok := v.(Segmented)
	if !ok {
		return nil
	}
	var keys []string
	for _, seg := range owner.SettingSegments() {
		keys = append(keys, seg.SegmentKeys()...)
	}
	return keys
}

// checkSegmentKeys refuses a member of T that two segments, or a segment and a field, both claim. Names compare
// without case, as encoding/json matches them.
func checkSegmentKeys[T any]() error {
	keys := segmentKeys(new(T))
	if len(keys) == 0 {
		return nil
	}
	seen := map[string]bool{}
	for _, name := range declaredNames(reflect.TypeFor[T]()) {
		seen[strings.ToLower(name)] = true
	}
	for _, key := range keys {
		lower := strings.ToLower(key)
		if seen[lower] {
			return fmt.Errorf("JSON member %q is declared twice", key)
		}
		seen[lower] = true
	}
	return nil
}
