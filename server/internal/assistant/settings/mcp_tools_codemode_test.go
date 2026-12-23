package settings

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestMCPToolSettingsCodeModeRotatesCursor(t *testing.T) {
	base := NewMCPToolSettings(nil, nil, nil, nil, nil, false, false,
		"m", "main", "m", "bg", "m", nil)
	if base.codeModeLevel != assistantwire.CodeModeLevelOff {
		t.Fatal("code mode must default off")
	}
	on := base.WithCodeMode(true)
	if on.codeModeLevel != assistantwire.CodeModeLevelRead || !base.Changed(on) {
		t.Fatal("enabling code_mode must be recorded and change the discovery cursor")
	}
	if base.Changed(base.WithCodeMode(false)) {
		t.Fatal("same effective value must not change the cursor")
	}
	write := on.WithCodeModeLevel(assistantwire.CodeModeLevelWrite)
	primary := write.WithCodeModeLevel(assistantwire.CodeModeLevelPrimary)
	if !on.Changed(write) || !write.Changed(primary) || !primary.Changed(base) || on.Changed(on.WithCodeModeLevel(assistantwire.CodeModeLevelRead)) {
		t.Fatal("each enabled capability level must have its own discovery cursor")
	}
}
