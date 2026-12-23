package lookupload

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
)

// View is one look as the apps list it. It is an alias to an unexported wire shape so this package introduces no
// exported-field record; the root's lookView is an alias of it.
type View = view

type view struct {
	ID string `json:"id"`
	// Source: builtin (drawn by the apps, no files), hub (a persona package), extension.
	Source    string            `json:"source"`
	Name      string            `json:"name"`
	Names     map[string]string `json:"names,omitempty"`
	Subtitle  string            `json:"subtitle,omitempty"`
	Subtitles map[string]string `json:"subtitles,omitempty"`
	// AppIcon is the built-in look whose icon stands for this one where the platform shows only icons the app ships.
	AppIcon       string          `json:"app_icon"`
	Extension     string          `json:"extension,omitempty"`
	ExtensionName string          `json:"extension_name,omitempty"`
	Rev           string          `json:"rev,omitempty"`
	Bytes         int64           `json:"bytes,omitempty"`
	Manifest      json.RawMessage `json:"manifest,omitempty"`
	// Uploaded: the hub made it from an image the user uploaded; only these can be deleted.
	Uploaded bool `json:"uploaded,omitempty"`
}

// Choice is the setting: the look the user chose and when.
type Choice = choice

type choice struct {
	ID        string    `json:"id"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Current is GET /api/v1/looks's current: the chosen one (nil: never chosen) and the one to show (the default when
// the chosen one is not there: its extension off, its package gone).
type Current = current

type current struct {
	ID        *string    `json:"id"`
	Effective string     `json:"effective"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// These typed adapters preserve old look IDs in persisted choices and HTTP DTOs, without rewriting custom IDs,
// names or arbitrary extension JSON. They moved with the wire shapes so encoding/json still finds them through the
// root's aliases.
type choiceJSON choice

func (v choice) MarshalJSON() ([]byte, error) {
	copy := choiceJSON(v)
	copy.ID = compat.LegacyLook(copy.ID)
	return json.Marshal(copy)
}

func (v *choice) UnmarshalJSON(raw []byte) error {
	var copy choiceJSON
	if err := json.Unmarshal(raw, &copy); err != nil {
		return err
	}
	copy.ID = compat.Looks(copy.ID)
	*v = choice(copy)
	return nil
}

type viewJSON view

func (v view) MarshalJSON() ([]byte, error) {
	copy := viewJSON(v)
	if copy.Source == "builtin" {
		copy.ID = compat.LegacyLook(copy.ID)
	}
	copy.AppIcon = compat.LegacyLook(copy.AppIcon)
	return json.Marshal(copy)
}

func (v *view) UnmarshalJSON(raw []byte) error {
	var copy viewJSON
	if err := json.Unmarshal(raw, &copy); err != nil {
		return err
	}
	if copy.Source == "builtin" {
		copy.ID = compat.Looks(copy.ID)
	}
	copy.AppIcon = compat.Looks(copy.AppIcon)
	*v = view(copy)
	return nil
}

type currentJSON current

func (v current) MarshalJSON() ([]byte, error) {
	copy := currentJSON(v)
	if copy.ID != nil {
		id := compat.LegacyLook(*copy.ID)
		copy.ID = &id
	}
	copy.Effective = compat.LegacyLook(copy.Effective)
	return json.Marshal(copy)
}

func (v *current) UnmarshalJSON(raw []byte) error {
	var copy currentJSON
	if err := json.Unmarshal(raw, &copy); err != nil {
		return err
	}
	if copy.ID != nil {
		id := compat.Looks(*copy.ID)
		copy.ID = &id
	}
	copy.Effective = compat.Looks(copy.Effective)
	*v = current(copy)
	return nil
}
