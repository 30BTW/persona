package main

import "testing"

func TestBuildInfoCommitTime(t *testing.T) {
	saved := commitTime
	t.Cleanup(func() { commitTime = saved })

	for _, tc := range []struct {
		name  string
		value string
	}{
		{name: "injected", value: "2026-12-24T02:25:31Z"},
		{name: "not injected", value: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			commitTime = tc.value
			if got := buildInfo().CommitTime; got != tc.value {
				t.Fatalf("buildInfo().CommitTime = %q, want %q", got, tc.value)
			}
		})
	}
}
