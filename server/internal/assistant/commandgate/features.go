package commandgate

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// Features contains the opt-in settings scoped to the main conversation.
type Features struct {
	sotaToolSurface assistantwire.ToolSurfaceMode
}

func (f Features) ToolSurfaceMode() assistantwire.ToolSurfaceMode { return f.sotaToolSurface }

func (f Features) ToolSurfaceOn() bool { return f.sotaToolSurface == assistantwire.ToolSurfaceCompact }

func (f Features) Clone() Features { return f }

func (f Features) Equal(other Features) bool {
	return f.sotaToolSurface == other.sotaToolSurface
}

func (f Features) Validate() error { return nil }

func ReadFeatures(file string) (Features, error) {
	raw, err := managerconf.Sections(file, "assistant.sota_tool_surface")
	if err != nil {
		return Features{}, err
	}
	return DecodeFeatures(raw)
}

func DecodeFeatures(raw []byte) (Features, error) {
	var in struct {
		Assistant struct {
			SOTAToolSurface *bool `json:"sota_tool_surface,omitempty"`
		} `json:"assistant"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return Features{}, err
	}
	var f Features
	if on := in.Assistant.SOTAToolSurface; on != nil {
		f.sotaToolSurface = assistantwire.ToolSurfaceLegacy
		if *on {
			f.sotaToolSurface = assistantwire.ToolSurfaceCompact
		}
	}
	return f, f.Validate()
}

func (c *Component) Features() Features {
	if c == nil {
		return Features{}
	}
	current, dirty := c.features.read(c.host.ConfigFile(), false, ReadFeatures, c.host.Logf)
	if dirty {
		select {
		case c.wake <- struct{}{}:
		default:
		}
	}
	return current
}
