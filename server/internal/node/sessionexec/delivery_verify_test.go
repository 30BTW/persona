package sessionexec

import (
	"strings"
	"testing"
)

type gitError struct{ message string }

func (e *gitError) Error() string { return e.message }

func TestGitMissingObjectClassification(t *testing.T) {
	for _, message := range []string{"fatal: Not a valid object name abc", "fatal: could not get object info", "bad object"} {
		if !GitMissingObject(&gitError{message}) {
			t.Fatalf("%q was not classified as a missing object", message)
		}
	}
	if GitMissingObject(&gitError{"fatal: unable to read tree"}) {
		t.Fatal("a Git read failure was classified as a missing commit")
	}
}

func TestDeliveryVerifierInputHasNoCommand(t *testing.T) {
	raw, err := MarshalDeliveryVerifierInput("example/project", "0123456789abcdef0123456789abcdef01234567")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{`"version":1`, `"repository":"example/project"`, `"commit":"` + "0123456789abcdef0123456789abcdef01234567" + `"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("input %s missing %s", text, want)
		}
	}
	if strings.Contains(text, "command") || strings.Contains(text, "cwd") {
		t.Fatalf("verifier input carries execution authority: %s", text)
	}
}
