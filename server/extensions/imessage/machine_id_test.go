package imessage

import (
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/imessage/reader"
)

func selectedInitWithMachine(id string) string {
	raw, err := json.Marshal(map[string]any{
		"protocol":  1,
		"extension": map[string]any{"id": "imessage", "version": "1.0.0"},
		"config":    map[string]any{"machines": []string{id}},
	})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func TestProgramInitRejectsFormatCharactersInMachineID(t *testing.T) {
	backslash := string(rune(0x5C))
	bad := []struct {
		name string
		init string
	}{
		{"bidi override", selectedInitWithMachine("node-a" + string(rune(0x202E)))},
		{"zero width space", selectedInitWithMachine("node-a" + string(rune(0x200B)))},
		{"word joiner", selectedInitWithMachine("node-a" + string(rune(0x2060)))},
		{"line separator", selectedInitWithMachine("node-a" + string(rune(0x2028)))},
		{"paragraph separator", selectedInitWithMachine("node-a" + string(rune(0x2029)))},
		{"lone surrogate escape", `{"protocol":1,"extension":{"id":"imessage","version":"1.0.0"},"config":{"machines":["node-a` + backslash + `ud800"]}}`},
	}
	for _, tc := range bad {
		t.Run("manager/"+tc.name, func(t *testing.T) {
			call := connect(t, ManagerProgram())
			_, err := call("initialize", tc.init)
			if err == nil || err.Code != wire.ErrorCodePermissionDenied {
				t.Fatalf("manager initialize error = %+v, want permission_denied", err)
			}
		})
		t.Run("node/"+tc.name, func(t *testing.T) {
			var opens atomic.Int32
			call := connect(t, nodeProgram("darwin", func() (*reader.Reader, error) {
				opens.Add(1)
				return nil, errors.New("must not open")
			}))
			_, err := call("initialize", tc.init)
			if err == nil || err.Code != wire.ErrorCodePermissionDenied {
				t.Fatalf("node initialize error = %+v, want permission_denied", err)
			}
			if opens.Load() != 0 {
				t.Fatal("reader opened for a rejected machine id")
			}
		})
	}
}

func TestIsValidMachineIDAllowsPrintableIdentifiers(t *testing.T) {
	for _, id := range []string{"node-a", "box-1", "node-b", "box-2"} {
		if !isValidMachineID(id) {
			t.Errorf("isValidMachineID(%q) = false, want true", id)
		}
	}
	for _, id := range []string{
		"",
		" node-a",
		"node-a ",
		"node a",
		"node\na",
		"node-a" + string(rune(0x202E)),
		"node-a" + string(rune(0x200B)),
		"node-a" + string(rune(0x2028)),
		"node-a" + string(rune(0x2029)),
	} {
		if isValidMachineID(id) {
			t.Errorf("isValidMachineID(%q) = true, want false", id)
		}
	}
}
