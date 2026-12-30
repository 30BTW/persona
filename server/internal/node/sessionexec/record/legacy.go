//persona:layer library
package record

import (
	"bytes"
	"encoding/json"
	"os"
)

// ReadLegacySessions reads a pre-Postgres sessions.json file. A corrupt file is quarantined and logged; missing,
// unreadable or empty files yield no rows.
func ReadLegacySessions[T any](path string, logf func(string, ...any)) map[string]T {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return nil
	}
	var f struct {
		Sessions map[string]T `json:"sessions"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		corruptPath := path + ".corrupt"
		_ = os.Rename(path, corruptPath)
		if logf != nil {
			logf("legacy sessions file %s is corrupt (quarantined to %s): %v", path, corruptPath, err)
		}
		return nil
	}
	return f.Sessions
}

// ImportLegacySessions reads the old file, sends every row through send, merges the rows into the current store, and
// archives the file only when every row was sent. A nil send means the connection is unavailable and stops before sends.
func ImportLegacySessions[T any](path string, send func(id string, row T) error, merge func(map[string]T),
	logf func(string, ...any)) (rows int, allSent bool) {
	legacy := ReadLegacySessions[T](path, logf)
	if len(legacy) == 0 {
		return 0, false
	}
	allSent = send != nil
	if send != nil {
		for id, row := range legacy {
			if err := send(id, row); err != nil {
				allSent = false
				if logf != nil {
					logf("legacy migration: state.put for %s failed: %v", id, err)
				}
			}
		}
	}
	if merge != nil {
		merge(legacy)
	}
	if allSent {
		_ = os.Rename(path, path+".migrated")
	} else if logf != nil {
		logf("legacy migration: kept %s for retry because not all entries could be notified", path)
	}
	return len(legacy), allSent
}
