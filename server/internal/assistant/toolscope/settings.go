package toolscope

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// Settings holds how tools are loaded, folded and aggregated: a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape. A nil or empty member was never set and is left out. It stays unnamed (an alias), so a
// decode error reads as it did when these were profile fields.
type stored = struct {
	// LoadAllTools: every Persona tool of an assistant conversation is loaded up front, as before #7317. nil is off:
	// only the frequently used ones are, the rest wait behind ToolSearch.
	LoadAllTools *bool                         `json:"load_all_tools,omitempty"`
	ToolSurface  assistantwire.ToolSurfaceMode `json:"sota_tool_surface,omitempty"`
	// ToolFolding is the MCP tool-folding switch (#23568); nil is on, an explicit false is the rollback.
	ToolFolding *bool `json:"tool_folding,omitempty"`
	// CodeMode is the boolean older peers read; CodeModeLevel decides when it is set.
	CodeMode      *bool                       `json:"code_mode,omitempty"`
	CodeModeLevel assistantwire.CodeModeLevel `json:"code_mode_level,omitempty"`
	// ToolFoldingSensitive selects the high-sensitivity treatment: "exclude" (the default) or "fold".
	ToolFoldingSensitive string `json:"tool_folding_sensitive,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// SettingsHost reads and saves this package's settings; the rest of the profile stays with the host.
type SettingsHost interface {
	ToolSettings(context.Context) Settings
	UpdateToolSettings(context.Context, func(*Settings) error) error
}

// LoadsAll reports whether every tool is loaded up front.
func (s Settings) LoadsAll() bool { return s.v.LoadAllTools != nil && *s.v.LoadAllTools }

// Folds reports whether tools are folded.
func (s Settings) Folds() bool { return toolfold.ToolFoldingEnabled(s.v.ToolFolding) }

// SensitiveMode is the high-sensitivity treatment in effect.
func (s Settings) SensitiveMode() string {
	return toolfold.SensitiveModeOrDefault(s.v.ToolFoldingSensitive)
}

// CodeMode is the code-mode level in effect.
func (s Settings) CodeMode() assistantwire.CodeModeLevel {
	return assistantwire.ResolveCodeMode(s.v.CodeModeLevel, s.v.CodeMode)
}

// Surface is the tool surface in effect, given the mode manager.json sets, if any.
func (s Settings) Surface(file assistantwire.ToolSurfaceMode) assistantwire.ToolSurfaceStatus {
	return resolveToolSurface(s.v.ToolSurface, file, s.LoadsAll())
}

// LoadAllImage and FoldingImage are the saved switches as an undo compares them: null tells "never set" from off.
func (s Settings) LoadAllImage() json.RawMessage { return settingshape.Image(s.v.LoadAllTools) }
func (s Settings) FoldingImage() json.RawMessage { return settingshape.Image(s.v.ToolFolding) }

// LoadAll sets whether every tool is loaded up front.
func (s *Settings) LoadAll(on bool) { s.v.LoadAllTools = &on }

// Fold turns tool folding on or off.
func (s *Settings) Fold(on bool) { s.v.ToolFolding = &on }

// TreatSensitive sets the high-sensitivity treatment, a mode SetToolFoldingSensitive accepted.
func (s *Settings) TreatSensitive(mode string) { s.v.ToolFoldingSensitive = mode }

// UseSurface makes an approved surface change, unless the saved choice moved or manager.json sets it.
func (s *Settings) UseSurface(file assistantwire.ToolSurfaceMode, update assistantwire.ToolSurfaceUpdate) error {
	if err := checkToolSurfaceUpdate(s.v.ToolSurface, file, update); err != nil {
		return err
	}
	s.v.ToolSurface = update.Mode
	return nil
}

// UseCodeMode sets the level, and the boolean older peers and a rollback read.
func (s *Settings) UseCodeMode(level assistantwire.CodeModeLevel) {
	on := level.AllowsRead()
	s.v.CodeModeLevel, s.v.CodeMode = level, &on
}
