package spacework

import (
	"reflect"
	"testing"
)

func TestHandoffSpaces(t *testing.T) {
	cases := []struct {
		name        string
		noted       string
		notedOK     bool
		leader      []string
		leaderKnown bool
		wantSpaces  []string
		wantKnown   bool
	}{
		{
			name:        "persisted hidden note wins over an empty later list",
			noted:       "health",
			notedOK:     true,
			leader:      []string{""},
			leaderKnown: true,
			wantSpaces:  []string{"", "health"},
			wantKnown:   true,
		},
		{
			name:        "persisted hidden note wins over an out-of-space directory",
			noted:       "health",
			notedOK:     true,
			leader:      []string{"errands"},
			leaderKnown: true,
			wantSpaces:  []string{"errands", "health"},
			wantKnown:   true,
		},
		{
			name:        "noted assistant own space stays known when silently offline",
			noted:       "",
			notedOK:     true,
			leader:      []string{""},
			leaderKnown: false,
			wantSpaces:  []string{""},
			wantKnown:   true,
		},
		{
			name:        "no evidence stays unknown fail closed",
			noted:       "",
			notedOK:     false,
			leader:      []string{""},
			leaderKnown: false,
			wantSpaces:  []string{""},
			wantKnown:   false,
		},
		{
			name:        "all link spaces retained and de-duplicated",
			noted:       "health",
			notedOK:     true,
			leader:      []string{"health", "app"},
			leaderKnown: true,
			wantSpaces:  []string{"app", "health"},
			wantKnown:   true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotSpaces, gotKnown := HandoffSpaces(tc.noted, tc.notedOK, tc.leader, tc.leaderKnown)
			if !reflect.DeepEqual(gotSpaces, tc.wantSpaces) || gotKnown != tc.wantKnown {
				t.Fatalf("HandoffSpaces() = %v, %v; want %v, %v", gotSpaces, gotKnown, tc.wantSpaces, tc.wantKnown)
			}
		})
	}
}
