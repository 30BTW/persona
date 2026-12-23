package codemode

import "testing"

func TestLevelJSONCompatibilityAndCapabilities(t *testing.T) {
	for _, tc := range []struct {
		raw         string
		want        Level
		read, write bool
	}{
		{`true`, LevelRead, true, false},
		{`false`, LevelOff, false, false},
		{`"write"`, LevelWrite, true, true},
		{`"primary"`, LevelPrimary, true, true},
		{`null`, LevelOff, false, false},
	} {
		got, err := ParseJSON([]byte(tc.raw))
		if err != nil || got != tc.want || AllowsRead(got) != tc.read || AllowsWrite(got) != tc.write {
			t.Fatalf("raw=%s got=%q read=%v write=%v err=%v", tc.raw, got, AllowsRead(got), AllowsWrite(got), err)
		}
	}
	legacy := true
	if got := Resolve("", &legacy); got != LevelRead {
		t.Fatalf("legacy true resolved to %q", got)
	}
	if got := Resolve("write", &legacy); got != LevelWrite {
		t.Fatalf("explicit level resolved to %q", got)
	}
	if _, err := ParseJSON([]byte(`"future"`)); err == nil {
		t.Fatal("unknown setting level must be rejected")
	}
}
