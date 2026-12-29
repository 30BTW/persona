package kbtoolstest

import (
	"bytes"
	"encoding/json"
	"reflect"
)

// JSONEqual compares two JSON documents semantically with numbers decoded as
// json.Number, so integers beyond float64 precision (e.g. 9007199254740993)
// compare digit-for-digit. Key sets must match exactly.
func JSONEqual(expected string, actual json.RawMessage) bool {
	var want, got any
	dec := json.NewDecoder(bytes.NewReader([]byte(expected)))
	dec.UseNumber()
	if err := dec.Decode(&want); err != nil {
		return false
	}
	dec = json.NewDecoder(bytes.NewReader(actual))
	dec.UseNumber()
	if err := dec.Decode(&got); err != nil {
		return false
	}
	return reflect.DeepEqual(want, got)
}
