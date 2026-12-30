package sessionlist

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestBookCopiesConfiguredInputs(t *testing.T) {
	filters := []proto.AgentFilter{{
		Extension:            "ext",
		ID:                   "id",
		Agents:               []string{"claude"},
		Originators:          []string{"bot"},
		AddedDirs:            []string{"~/dir"},
		FirstMessagePrefixes: []string{"prefix"},
	}}
	book := &Book{}
	book.SetFilters(filters)
	filters[0].Agents[0] = "codex"
	filters[0].Originators[0] = "changed"
	got := book.Filters()[0]
	if got.Agents[0] != "claude" || got.Originators[0] != "bot" {
		t.Fatalf("filter state aliases caller slice: %+v", got)
	}

	keep := map[string]bool{"a": true}
	book.ReplaceKeep(keep)
	keep["a"] = false
	keep["b"] = true
	if !book.KeepHas("a") || book.KeepHas("b") {
		t.Fatal("keep map aliases caller map")
	}

	outside := map[string]bool{"s1": true}
	book.ReplaceOutside(outside)
	outside["s1"] = false
	outside["s2"] = true
	if !book.OutsideHas("s1") || book.OutsideHas("s2") {
		t.Fatal("outside map aliases caller map")
	}
}
