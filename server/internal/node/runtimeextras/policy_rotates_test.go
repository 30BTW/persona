package runtimeextras_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
)

type rotationCase struct {
	Name    string `json:"name"`
	Running struct {
		Policy string `json:"policy"`
		Style  string `json:"style"`
	} `json:"running"`
	Sending struct {
		Policy string `json:"policy"`
		Style  string `json:"style"`
	} `json:"sending"`
	RunningText string `json:"running_text"`
	SendingText string `json:"sending_text"`
	Rotates     bool   `json:"rotates"`
}

func rotationCases(t *testing.T) []rotationCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "spec", "fixtures", "runtime-policy-rotation", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []rotationCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Cases) == 0 {
		t.Fatal("no rotation cases")
	}
	return file.Cases
}

func TestRuntimePolicyRotatesMatchesSharedCases(t *testing.T) {
	for _, c := range rotationCases(t) {
		running := nodeassistant.JoinInstructionRemainderAndPolicy(c.Running.Policy, c.Running.Style)
		sending := nodeassistant.JoinInstructionRemainderAndPolicy(c.Sending.Policy, c.Sending.Style)
		if running != c.RunningText || sending != c.SendingText {
			t.Fatalf("%s: the node joins %q and %q, the shared case says %q and %q", c.Name, running, sending, c.RunningText, c.SendingText)
		}
		if got := runtimeextras.PolicyRotates(true, true, sending, running); got != c.Rotates {
			t.Fatalf("%s: rotates %v, want %v", c.Name, got, c.Rotates)
		}
		if runtimeextras.PolicyRotates(false, true, sending, running) || runtimeextras.PolicyRotates(true, false, sending, running) {
			t.Fatalf("%s: rotated without a rotating runtime or without a policy on this input", c.Name)
		}
	}
}
