package assistantwire

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// CodeModeLevel is the closed wire set for assistant.code_mode_level.
type CodeModeLevel string

const (
	CodeModeLevelOff     CodeModeLevel = "off"
	CodeModeLevelRead    CodeModeLevel = "read"
	CodeModeLevelWrite   CodeModeLevel = "write"
	CodeModeLevelPrimary CodeModeLevel = "primary"
)

// Short names are kept for callers from the primary-surface implementation.
const (
	CodeModeOff     = CodeModeLevelOff
	CodeModeRead    = CodeModeLevelRead
	CodeModeWrite   = CodeModeLevelWrite
	CodeModePrimary = CodeModeLevelPrimary
)

func (l CodeModeLevel) Valid() bool {
	switch l {
	case CodeModeLevelOff, CodeModeLevelRead, CodeModeLevelWrite, CodeModeLevelPrimary:
		return true
	default:
		return false
	}
}

func (l CodeModeLevel) AllowsRead() bool { return l.Valid() && l != CodeModeLevelOff }

func (l CodeModeLevel) AllowsWrite() bool {
	return l == CodeModeLevelWrite || l == CodeModeLevelPrimary
}

// ResolveCodeMode keeps profiles and discovery replies from older peers readable.
func ResolveCodeMode(level CodeModeLevel, legacy *bool) CodeModeLevel {
	if level.Valid() {
		return level
	}
	if level != "" {
		return CodeModeLevelOff
	}
	if legacy != nil && *legacy {
		return CodeModeLevelRead
	}
	return CodeModeLevelOff
}

// ResolveCodeModeLevel combines the additive level field with the legacy bool.
func ResolveCodeModeLevel(level string, legacy *bool) CodeModeLevel {
	return ResolveCodeMode(CodeModeLevel(level), legacy)
}

func ParseCodeModeLevel(raw string) CodeModeLevel {
	l := CodeModeLevel(raw)
	if !l.Valid() {
		return CodeModeLevelOff
	}
	return l
}

// UnmarshalJSON accepts the V2 string and V1 boolean representations. Null and
// unknown strings fail closed to off.
func (l *CodeModeLevel) UnmarshalJSON(raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) || len(trimmed) == 0 {
		*l = CodeModeLevelOff
		return nil
	}
	var text string
	if json.Unmarshal(trimmed, &text) == nil {
		*l = ParseCodeModeLevel(text)
		return nil
	}
	var legacy bool
	if json.Unmarshal(trimmed, &legacy) == nil {
		if legacy {
			*l = CodeModeLevelRead
		} else {
			*l = CodeModeLevelOff
		}
		return nil
	}
	return fmt.Errorf("code mode level must be off, read, write or primary")
}

func (l CodeModeLevel) MarshalJSON() ([]byte, error) {
	if l != "" && !l.Valid() {
		l = CodeModeLevelOff
	}
	return json.Marshal(string(l))
}
