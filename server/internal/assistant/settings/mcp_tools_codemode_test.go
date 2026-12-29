package settings

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestMCPToolSettingsCodeModeRotatesCursor(t *testing.T) {
	base := NewMCPToolSettings(false, false, true, false, nil, false, false,
		"m", "main", "m", "bg", "m", nil)
	if base.codeModeLevel != assistantwire.CodeModeLevelOff {
		t.Fatal("code mode must default off")
	}
	on := base.WithCodeModeLevel(assistantwire.CodeModeLevelRead)
	if on.codeModeLevel != assistantwire.CodeModeLevelRead || !base.Changed(on) {
		t.Fatal("enabling code_mode must be recorded and change the discovery cursor")
	}
	if base.Changed(base.WithCodeModeLevel(assistantwire.CodeModeLevelOff)) {
		t.Fatal("same effective value must not change the cursor")
	}
	write := on.WithCodeModeLevel(assistantwire.CodeModeLevelWrite)
	primary := write.WithCodeModeLevel(assistantwire.CodeModeLevelPrimary)
	if !on.Changed(write) || !write.Changed(primary) || !primary.Changed(base) || on.Changed(on.WithCodeModeLevel(assistantwire.CodeModeLevelRead)) {
		t.Fatal("each enabled capability level must have its own discovery cursor")
	}
}
