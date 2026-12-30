package imessage

import (
	"encoding/json"
	"strings"
	"unicode"
)

// decodeSelectedMachine strictly decodes the initialize config and requires exactly one valid Mac id.
// Duplicate or Unicode-folded keys, non-object payloads, trailing tokens and malformed JSON are rejected.
func decodeSelectedMachine(raw json.RawMessage) (string, bool) {
	var cfg struct {
		Machines []string `json:"machines"`
	}
	if err := strictDecodeObject(raw, &cfg, strictOptions{
		AllowUnknown:    true,
		AllowedTopLevel: []string{"machines"},
	}); err != nil {
		return "", false
	}
	if len(cfg.Machines) != 1 || !isValidMachineID(cfg.Machines[0]) {
		return "", false
	}
	return cfg.Machines[0], true
}

// isValidMachineID admits only printable, whitespace-free machine identifiers. Machine ids are echoed in status
// and error text, so control characters, Unicode format characters (bidirectional overrides, zero-width joiners)
// and line/paragraph separators are rejected before they can spoof that text.
func isValidMachineID(id string) bool {
	if id == "" || strings.TrimSpace(id) != id {
		return false
	}
	for _, r := range id {
		if unicode.IsSpace(r) || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}
