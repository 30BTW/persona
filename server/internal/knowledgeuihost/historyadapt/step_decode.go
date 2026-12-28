package historyadapt

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

var errStep = errors.New("invalid history step")
var errVersion = errors.New("history step version mismatch")

// Decode the exact operation vocabulary. A struct decoder alone ignores
// repeat keys, case variants and extra elements in fixed-length arrays.
func decodeStep(raw []byte, round string) (stepResponse, error) {
	var op stepResponse
	d := json.NewDecoder(bytes.NewReader(raw))
	if open, err := d.Token(); err != nil || open != json.Delim('{') {
		return op, errStep
	}
	fields := map[string]bool{}
	for d.More() {
		k, err := d.Token()
		name, ok := k.(string)
		var v json.RawMessage
		if err != nil || !ok || fields[name] || d.Decode(&v) != nil || bytes.Equal(v, []byte("null")) {
			return op, errStep
		}
		fields[name] = true
		if name == "cover" {
			var interval []*int64
			if json.Unmarshal(v, &interval) != nil || len(interval) != 2 || interval[0] == nil || interval[1] == nil {
				return op, errStep
			}
		}
	}
	if _, err := d.Token(); err != nil {
		return op, errStep
	}
	if _, err := d.Token(); err != io.EOF || json.Unmarshal(raw, &op) != nil {
		return op, errStep
	}
	if op.Version != stepVersion {
		return op, errVersion
	}
	if round == "" || op.Round != round {
		return op, errStep
	}
	allowed := "version round op"
	switch op.Op {
	case "read":
		allowed += " chat limit before direction position"
	case "anchors":
		allowed += " source limit before since until local"
	case "finish":
		allowed += " chat"
	case "commit":
		if fields["cover"] && fields["finish"] {
			return op, errStep
		}
		allowed += " page keep context buffer drop cover finish partial"
	case "wait":
		allowed += " page wake_at"
	case "done":
	default:
		return op, errStep
	}
	for k := range fields {
		if k == "" || strings.ContainsAny(k, " \t\n") || !strings.Contains(" "+allowed+" ", " "+k+" ") {
			return op, errStep
		}
	}
	return op, nil
}
