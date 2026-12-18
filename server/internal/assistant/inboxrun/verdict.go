package inboxrun

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ParseVerdict decodes and validates a script's verdict. Any problem fails
// closed to escalation by the caller; ParseVerdict itself returns the error.
func ParseVerdict(stdout string) (Verdict, error) {
	var v Verdict
	raw := strings.TrimSpace(stdout)
	if raw == "" {
		return Verdict{}, errors.New("script printed no verdict")
	}
	// Scripts may emit a single JSON object among log lines; take the last
	// JSON object on its own line when strict decode fails.
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		for _, line := range strings.Split(raw, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "{") && strings.HasSuffix(line, "}") {
				if e := json.Unmarshal([]byte(line), &v); e == nil {
					break
				}
			}
		}
		if v.Action == "" {
			return Verdict{}, fmt.Errorf("invalid verdict JSON: %w", err)
		}
	}
	switch v.Action {
	case VerdictDone, VerdictFYI, VerdictEscalate:
	default:
		return Verdict{}, fmt.Errorf("unknown verdict action %q", v.Action)
	}
	if len(v.Note) > MaxRecordBytes {
		v.Note = v.Note[:MaxRecordBytes]
	}
	return v, nil
}
