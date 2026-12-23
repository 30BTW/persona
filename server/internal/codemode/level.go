package codemode

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Level is the closed capability set shared by tool discovery and execution.
type Level = assistantwire.CodeModeLevel

const (
	LevelOff     = assistantwire.CodeModeLevelOff
	LevelRead    = assistantwire.CodeModeLevelRead
	LevelWrite   = assistantwire.CodeModeLevelWrite
	LevelPrimary = assistantwire.CodeModeLevelPrimary
)

func Valid(l Level) bool       { return l.Valid() }
func AllowsRead(l Level) bool  { return l.AllowsRead() }
func AllowsWrite(l Level) bool { return l.AllowsWrite() }

// Resolve combines the additive level field with the legacy bool field.
func Resolve(level string, legacy *bool) Level {
	return assistantwire.ResolveCodeModeLevel(level, legacy)
}

func Parse(raw string) Level { return assistantwire.ParseCodeModeLevel(raw) }

// ParseJSON accepts the V2 string and legacy bool/null setting values.
func ParseJSON(raw []byte) (Level, error) {
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) || len(trimmed) == 0 {
		return LevelOff, nil
	}
	var text string
	if json.Unmarshal(trimmed, &text) == nil {
		level := Level(text)
		if level.Valid() {
			return level, nil
		}
		return LevelOff, fmt.Errorf("code mode level must be off, read, write or primary")
	}
	var legacy bool
	if json.Unmarshal(trimmed, &legacy) == nil {
		if legacy {
			return LevelRead, nil
		}
		return LevelOff, nil
	}
	return LevelOff, fmt.Errorf("code mode level must be off, read, write or primary")
}

// Compatibility names used by the primary-surface implementation.
func ResolveCodeModeLevel(level string, legacy *bool) Level { return Resolve(level, legacy) }
func ParseCodeModeLevel(raw string) Level                   { return Parse(raw) }
