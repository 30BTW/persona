package kbtoolstest

import (
	"encoding/json"
	"errors"
	"os"
)

// RetiredConnectorCursorOK reports whether a connector cursor left after the
// source was disabled is safe and its cursor value equals wantCursor:
// no cursor file (the read was cancelled before any marker) is accepted only
// when wantCursor is empty; otherwise the file must contain exactly the
// expected cursor and a failed-read gap record with only observed_at and
// reason keys.
func RetiredConnectorCursorOK(raw []byte, readErr error, wantCursor string) bool {
	if readErr != nil {
		return wantCursor == "" && errors.Is(readErr, os.ErrNotExist)
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil || len(top) != 2 {
		return false
	}
	var cursor string
	if json.Unmarshal(top["cursor"], &cursor) != nil || cursor != wantCursor {
		return false
	}
	var gap map[string]json.RawMessage
	if json.Unmarshal(top["gap"], &gap) != nil || len(gap) != 2 {
		return false
	}
	var reason, observedAt string
	if json.Unmarshal(gap["reason"], &reason) != nil || reason != "failed" {
		return false
	}
	if json.Unmarshal(gap["observed_at"], &observedAt) != nil || observedAt == "" {
		return false
	}
	return true
}
