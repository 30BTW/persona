package codemode

import (
	"encoding/json"
	"testing"
)

func TestCodeModeLegacyLevelResolution(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		level  string
		legacy *bool
		want   Level
	}{
		{"", nil, LevelOff}, {"", &off, LevelOff}, {"", &on, LevelRead},
		{"off", &on, LevelOff}, {"read", nil, LevelRead}, {"write", &off, LevelWrite}, {"primary", &on, LevelPrimary}, {"unknown", &on, LevelOff},
	} {
		if got := Resolve(tc.level, tc.legacy); got != tc.want {
			t.Errorf("Resolve(%q) = %q, want %q", tc.level, got, tc.want)
		}
	}
}

func TestCodeModeLevelWireRoundTrip(t *testing.T) {
	type settings struct {
		Level Level `json:"level,omitempty"`
	}
	for _, level := range []Level{"", LevelOff, LevelRead, LevelWrite, LevelPrimary} {
		raw, err := json.Marshal(settings{Level: level})
		if err != nil {
			t.Fatal(err)
		}
		var got settings
		if err := json.Unmarshal(raw, &got); err != nil || got.Level != level {
			t.Fatalf("round trip %q: %s -> %q, %v", level, raw, got.Level, err)
		}
	}
}
