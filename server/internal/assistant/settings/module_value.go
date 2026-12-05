package settings

import (
	"bytes"
	"encoding/json"
)

// ModuleValue is a module's stored JSON. A null decodes to nil so an unset value can be omitted from settings.
type ModuleValue json.RawMessage

func (v ModuleValue) MarshalJSON() ([]byte, error) {
	if len(v) == 0 {
		return []byte("null"), nil
	}
	return json.RawMessage(v).MarshalJSON()
}

func (v *ModuleValue) UnmarshalJSON(data []byte) error {
	if string(bytes.TrimSpace(data)) == "null" {
		*v = nil
		return nil
	}
	*v = append(ModuleValue(nil), data...) // never reuse bytes another copy of the settings might hold
	return nil
}
