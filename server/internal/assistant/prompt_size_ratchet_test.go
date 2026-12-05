//go:build !assistant_shard || assistant_tools_prompts

package assistant

// The size ratchet for the assistant's prompts (docs/assistant/prompts.md "Golden tests", #6881; the proposal's
// step P0, docs/design/proposals/assistant-instructions.md 4a). The shared instructions, the MCP tool descriptions
// and the supervision events grow one rule at a time, and nothing stops a removed manual from coming back; this
// test makes growth a visible decision. It measures the UTF-8 size of every watched piece, compares it with the
// baseline in testdata/prompt_sizes.json and fails when a piece grows past it. The baseline's total only goes
// down, like the Apple token ratchet (apple/PersonaTests TokenRatchetTests): a rule that has to grow is shortened
// or moved elsewhere first. A single piece may still grow when text moves between prompts and the total falls by
// more (a move into the shared instructions shrinks the goldens it came from); such a PR says where the text moved
// to. After such a move, or a new piece, rewrite the baseline in the same PR by running
//
//	PROMPT_SIZE_UPDATE=1 go test ./internal/assistant -run PromptSizeRatchet
//
// which also adds new keys and drops removed ones, but refuses to write a larger total. Only growth fails: a piece
// that shrank or is no longer measured is noted, and lowering the baseline for it is tidying anyone can do, then or
// later (python3 scripts/ci/lower_baselines.py; docs/operations/testing.md, "Count ratchets").

import (
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestPromptSizeRatchet(t *testing.T) {
	baseline := map[string]int{}
	if raw, err := os.ReadFile(promptSizeBaseline); err == nil {
		if err := json.Unmarshal(raw, &baseline); err != nil {
			t.Fatalf("%s: %v", promptSizeBaseline, err)
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	current := promptSizePieces(t)

	if os.Getenv("PROMPT_SIZE_UPDATE") != "" {
		verdict := decidePromptSizeUpdate(baseline, current)
		if !verdict.accept {
			for _, r := range verdict.raised {
				t.Errorf("%s grew from %d to %d bytes", r.key, r.from, r.to)
			}
			t.Fatalf("not rewriting %s: the total went from %d to %d bytes, or a %s* entry grew; both only go down",
				promptSizeBaseline, verdict.baselineTotal, verdict.currentTotal, fixedPrefixKey)
		}
		for _, r := range verdict.raised {
			t.Logf("raised %s from %d to %d bytes (moved text; total went from %d to %d)",
				r.key, r.from, r.to, verdict.baselineTotal, verdict.currentTotal)
		}
		added, removed, lowered := 0, 0, 0
		for key, to := range current {
			switch from, ok := baseline[key]; {
			case !ok:
				added++
				t.Logf("added %s at %d bytes", key, to)
			case to < from:
				lowered++
				t.Logf("lowered %s from %d to %d bytes", key, from, to)
			}
		}
		for key := range baseline {
			if _, ok := current[key]; !ok {
				removed++
				t.Logf("removed %s", key)
			}
		}
		out, err := json.MarshalIndent(current, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(promptSizeBaseline, append(out, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("rewrote %s: %d entries (%d added, %d removed, %d lowered, %d raised by a move), total %d -> %d bytes; read the diff before committing it",
			promptSizeBaseline, len(current), added, removed, lowered, len(verdict.raised), verdict.baselineTotal, verdict.currentTotal)
		return
	}

	keys := make([]string, 0, len(current)+len(baseline))
	for key := range current {
		keys = append(keys, key)
	}
	for key := range baseline {
		if _, ok := current[key]; !ok {
			keys = append(keys, key)
		}
	}
	// Sorted so a failure lists the same keys in the same order on every machine.
	sort.Strings(keys)
	for _, key := range keys {
		old, inBaseline := baseline[key]
		cur, inCurrent := current[key]
		switch {
		case !inCurrent:
			t.Logf("%s is no longer measured; lowering the baseline is tidying anyone can do: python3 scripts/ci/lower_baselines.py, or PROMPT_SIZE_UPDATE=1 go test ./internal/assistant -run PromptSizeRatchet", key)
		case !inBaseline:
			t.Errorf("%s is new at %d bytes; PROMPT_SIZE_UPDATE=1 go test ./internal/assistant -run PromptSizeRatchet adds it", key, cur)
		case cur > old && strings.HasPrefix(key, fixedPrefixKey):
			t.Errorf("%s grew from %d to %d bytes; a role's fixed prefix (instructions + supervision policy + eager tools) only goes down: shorten the text or defer a tool instead", key, old, cur)
		case cur > old:
			t.Errorf("%s grew from %d to %d bytes; growth is decided when the baseline is updated, never slipped in: when moving text between prompts, PROMPT_SIZE_UPDATE=1 go test ./internal/assistant -run PromptSizeRatchet accepts it as long as the total goes down", key, old, cur)
		case cur < old:
			t.Logf("%s shrank from %d to %d bytes; lowering the baseline is tidying anyone can do: python3 scripts/ci/lower_baselines.py, or PROMPT_SIZE_UPDATE=1 go test ./internal/assistant -run PromptSizeRatchet", key, old, cur)
		}
	}
}

func TestDecidePromptSizeUpdate(t *testing.T) {
	cases := []struct {
		name                        string
		baseline, current           map[string]int
		accept                      bool
		raised                      []string
		baselineTotal, currentTotal int
	}{
		{"all shrink", map[string]int{"a": 100, "b": 50}, map[string]int{"a": 90, "b": 40}, true, nil, 150, 130},
		{"a move: one rises, another falls by more", map[string]int{"a": 100, "b": 200}, map[string]int{"a": 110, "b": 150},
			true, []string{"a"}, 300, 260},
		{"one rises and the total grows", map[string]int{"a": 100, "b": 50}, map[string]int{"a": 160, "b": 50},
			false, []string{"a"}, 150, 210},
		{"a new key grows the total", map[string]int{"a": 100}, map[string]int{"a": 100, "c": 50}, false, nil, 100, 150},
		{"a removed key shrinks the total", map[string]int{"a": 100, "b": 50}, map[string]int{"a": 100}, true, nil, 150, 100},
		{"a move that keeps the total", map[string]int{"a": 100, "b": 100}, map[string]int{"a": 120, "b": 80},
			true, []string{"a"}, 200, 200},
		{"fixed prefixes stay out of the total", map[string]int{"a": 100, "fixed_prefix.main": 100}, map[string]int{"a": 90, "fixed_prefix.main": 90},
			true, nil, 100, 90},
		{"a new fixed prefix is added", map[string]int{"a": 100}, map[string]int{"a": 100, "fixed_prefix.main": 500},
			true, nil, 100, 100},
		{"a fixed prefix never grows, even by a move", map[string]int{"a": 100, "b": 100, "fixed_prefix.main": 150},
			map[string]int{"a": 60, "b": 110, "fixed_prefix.main": 160}, false, []string{"b", "fixed_prefix.main"}, 200, 170},
	}
	for _, c := range cases {
		verdict := decidePromptSizeUpdate(c.baseline, c.current)
		if verdict.accept != c.accept {
			t.Errorf("%s: accept = %v, want %v", c.name, verdict.accept, c.accept)
		}
		if verdict.baselineTotal != c.baselineTotal || verdict.currentTotal != c.currentTotal {
			t.Errorf("%s: totals = %d -> %d, want %d -> %d", c.name,
				verdict.baselineTotal, verdict.currentTotal, c.baselineTotal, c.currentTotal)
		}
		var raised []string
		for _, r := range verdict.raised {
			raised = append(raised, r.key)
			if r.to <= r.from {
				t.Errorf("%s: raised entry %s must grow, got %d -> %d", c.name, r.key, r.from, r.to)
			}
		}
		if !reflect.DeepEqual(raised, c.raised) {
			t.Errorf("%s: raised = %v, want %v", c.name, raised, c.raised)
		}
	}
}
