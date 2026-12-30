package probe

import "testing"

func TestSettingsArgIndexDoesNotReparseConsumedValue(t *testing.T) {
	cases := []struct {
		name      string
		args      []string
		wantVal   string
		wantIndex int
	}{
		{
			name:      "value looks like inline settings flag",
			args:      []string{"--settings", "--settings=foo"},
			wantVal:   "--settings=foo",
			wantIndex: 1,
		},
		{
			name:      "value is double dash before later settings flag",
			args:      []string{"--settings", "--", "--settings", "real.json"},
			wantVal:   "real.json",
			wantIndex: 3,
		},
		{
			name:      "value equals settings flag followed by positional arg",
			args:      []string{"--settings", "--settings", "positional.json"},
			wantVal:   "--settings",
			wantIndex: 1,
		},
		{
			name:      "flags after real double dash are ignored",
			args:      []string{"--settings", "first.json", "--", "--settings", "ignored.json"},
			wantVal:   "first.json",
			wantIndex: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotVal, gotIdx := SettingsArgIndex(tc.args)
			if gotVal != tc.wantVal || gotIdx != tc.wantIndex {
				t.Fatalf("SettingsArgIndex(%q) = (%q, %d), want (%q, %d)", tc.args, gotVal, gotIdx, tc.wantVal, tc.wantIndex)
			}
		})
	}
}
