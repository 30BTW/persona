// Package voicetest reads the hub's extension lists for hub integration tests.
//
//persona:layer testkit
package voicetest

import "encoding/json"

// HasRunningExtension reports whether body lists the named extension of kind as running under key.
func HasRunningExtension(body []byte, key, id, kind string) bool {
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil {
		return false
	}
	var items []struct {
		ID     string `json:"id"`
		Kind   string `json:"kind"`
		Status string `json:"status"`
	}
	if json.Unmarshal(top[key], &items) != nil {
		return false
	}
	for _, item := range items {
		if item.ID == id && item.Kind == kind && item.Status == "running" {
			return true
		}
	}
	return false
}
