package claude

import (
	"slices"
	"testing"
)

func TestManagedArgvEffort(t *testing.T) {
	// A start with --effort retains caller's effort and does not append provider's default
	withEffort := ManagedArgv([]string{"--effort", "max"}, nil, "", "medium")
	if !slices.Equal(withEffort, []string{"claude", "--effort", "max"}) {
		t.Fatalf("with effort: got %v, want [claude --effort max]", withEffort)
	}

	// A start with --effort=value retains caller's effort
	withEffortEq := ManagedArgv([]string{"--effort=max"}, nil, "", "medium")
	if !slices.Equal(withEffortEq, []string{"claude", "--effort=max"}) {
		t.Fatalf("with effort=: got %v, want [claude --effort=max]", withEffortEq)
	}

	// A start with caller args containing --effort retains caller's effort
	withCallerEffort := ManagedArgv([]string{"--effort", "max"}, []string{"--model", "custom"}, "", "medium")
	if !slices.Equal(withCallerEffort, []string{"claude", "--model", "custom", "--effort", "max"}) {
		t.Fatalf("with caller effort: got %v, want [claude --model custom --effort max]", withCallerEffort)
	}

	// A start without --effort receives provider's default level as --effort <level>
	withoutEffort := ManagedArgv([]string{"--permission-mode", "plan"}, nil, "", "medium")
	if !slices.Equal(withoutEffort, []string{"claude", "--effort", "medium", "--permission-mode", "plan"}) {
		t.Fatalf("without effort: got %v, want [claude --effort medium --permission-mode plan]", withoutEffort)
	}

	// When launcher's own args already specify --effort, provider default is not appended
	withLauncherArgEffort := ManagedArgv(nil, []string{"--effort", "low"}, "", "medium")
	if !slices.Equal(withLauncherArgEffort, []string{"claude", "--effort", "low"}) {
		t.Fatalf("with launcher arg effort: got %v, want [claude --effort low]", withLauncherArgEffort)
	}
}
