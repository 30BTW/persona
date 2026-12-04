package extwire

import (
	"bytes"
	"encoding/json"
)

// PageActionContract holds the sealed action names. The current producer sends
// an array. Preserve the older object form's named action lists for receipt
// lookups, which compare the exact JSON value in storage.
type PageActionContract struct {
	actions []string
	object  map[string][]string
	present bool
}

func NewPageActionContract(actions []string) PageActionContract {
	return PageActionContract{actions: append([]string{}, actions...), present: true}
}

func (c PageActionContract) MarshalJSON() ([]byte, error) {
	if c.object != nil {
		return json.Marshal(c.object)
	}
	return json.Marshal(c.actions)
}

func (c *PageActionContract) UnmarshalJSON(data []byte) error {
	decoded := PageActionContract{present: true}
	var err error
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		err = json.Unmarshal(data, &decoded.object)
	} else {
		err = json.Unmarshal(data, &decoded.actions)
	}
	if err == nil {
		*c = decoded
	}
	return err
}

func (c PageActionContract) validFor(tier WebBundleTier) bool {
	return c.present && (c.actions != nil || c.object != nil || tier == WebBundleStatic)
}
