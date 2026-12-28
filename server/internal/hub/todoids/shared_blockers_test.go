package todoids

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

func TestMergeSharedTodoBlockersKeepsResolvedTarget(t *testing.T) {
	available := json.RawMessage(`[{"key":"todo:todo_release","kind":"todo","label":"Write release notes",
		"target_todo_id":"todo_release","target_status":"done","todo_ids":["todo_a","todo_b"],"count":2}]`)
	unavailable := json.RawMessage(`[{"key":"todo:todo_release","kind":"todo","label":"Related to-do",
		"todo_ids":["todo_c","todo_d"],"count":2}]`)
	for _, input := range [][]json.RawMessage{{available, unavailable}, {unavailable, available}} {
		raw, ok := MergeSharedBlockers(input)
		var groups []assistantwire.TodoSharedBlocker
		if !ok || json.Unmarshal(raw, &groups) != nil || len(groups) != 1 {
			t.Fatalf("expected one merged blocker: %s", raw)
		}
		group := groups[0]
		if group.Kind != assistantwire.TodoSharedBlockerKindTodo || group.Label != "Write release notes" || group.TargetTodoID != "todo_release" ||
			group.TargetStatus != assistantwire.TodoBlockerTargetStatusDone ||
			group.Count != 4 || !slices.Equal(group.TodoIds, []wireids.TodoID{"todo_a", "todo_b", "todo_c", "todo_d"}) {
			t.Fatalf("resolved prerequisite metadata was lost: %+v", group)
		}
	}
}

func TestMergeSharedBlockersPreservesCoherentMetadataAcrossOrders(t *testing.T) {
	mgrA := json.RawMessage(`[{"key":"shared:1","kind":"pull_request","label":"Beta PR","url":"https://example.test/pr/2",
		"target_todo_id":"todo_beta","target_status":"open","todo_ids":["todo_a"],"count":1}]`)
	mgrB := json.RawMessage(`[{"key":"shared:1","kind":"todo","label":"Alpha PR","url":"https://example.test/pr/1",
		"target_todo_id":"todo_alpha","target_status":"done","todo_ids":["todo_b"],"count":1}]`)

	ab, okAB := MergeSharedBlockers([]json.RawMessage{mgrA, mgrB})
	ba, okBA := MergeSharedBlockers([]json.RawMessage{mgrB, mgrA})
	if !okAB || !okBA {
		t.Fatalf("expected merged results for both orders: okAB=%v okBA=%v", okAB, okBA)
	}
	if !bytes.Equal(ab, ba) {
		t.Fatalf("MergeSharedBlockers depended on manager order:\n[A,B]=%s\n[B,A]=%s", ab, ba)
	}
	var groups []assistantwire.TodoSharedBlocker
	if err := json.Unmarshal(ab, &groups); err != nil || len(groups) != 1 {
		t.Fatalf("unmarshal merged: %v (%s)", err, ab)
	}
	g := groups[0]
	if g.Label != "Alpha PR" || g.TargetTodoID != "todo_alpha" || g.Kind != assistantwire.TodoSharedBlockerKindTodo ||
		g.URL != "https://example.test/pr/1" || g.TargetStatus != assistantwire.TodoBlockerTargetStatusDone {
		t.Fatalf("merged blocker mixed metadata across managers: %+v", g)
	}

	// Tied labels with differing target_status / URL must still be order-independent and prefer populated fields.
	tieEmpty := json.RawMessage(`[{"key":"shared:2","kind":"todo","label":"Same label",
		"target_todo_id":"todo_1","todo_ids":["todo_a"],"count":1}]`)
	tiePopulated := json.RawMessage(`[{"key":"shared:2","kind":"todo","label":"Same label","url":"https://example.test/1",
		"target_todo_id":"todo_1","target_status":"done","todo_ids":["todo_b"],"count":1}]`)
	r1, ok1 := MergeSharedBlockers([]json.RawMessage{tieEmpty, tiePopulated})
	r2, ok2 := MergeSharedBlockers([]json.RawMessage{tiePopulated, tieEmpty})
	if !ok1 || !ok2 || !bytes.Equal(r1, r2) {
		t.Fatalf("tied-label merge order-dependent:\n[1]=%s\n[2]=%s", r1, r2)
	}
	var tieGroups []assistantwire.TodoSharedBlocker
	if err := json.Unmarshal(r1, &tieGroups); err != nil || len(tieGroups) != 1 || tieGroups[0].TargetStatus != assistantwire.TodoBlockerTargetStatusDone {
		t.Fatalf("tied-label merge dropped populated TargetStatus: %s", r1)
	}
}

func TestRapidMergeSharedBlockersPermutationAndCoherence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(2, 5).Draw(rt, "managers")
		inputs := make([]json.RawMessage, n)
		// Track all source metadata tuples per key so we can prove no Frankenstein entry is synthesized.
		type metaTuple struct {
			Kind         assistantwire.TodoSharedBlockerKind
			Label        string
			URL          string
			TargetTodoID wireids.TodoID
			TargetStatus assistantwire.TodoBlockerTargetStatus
		}
		validMeta := map[string]map[metaTuple]bool{}

		for i := 0; i < n; i++ {
			itemCount := rapid.IntRange(1, 3).Draw(rt, "itemCount")
			list := make([]assistantwire.TodoSharedBlocker, 0, itemCount)
			for j := 0; j < itemCount; j++ {
				key := rapid.SampledFrom([]string{"k1", "k2"}).Draw(rt, "key")
				kind := rapid.SampledFrom([]assistantwire.TodoSharedBlockerKind{
					assistantwire.TodoSharedBlockerKindTodo,
					assistantwire.TodoSharedBlockerKindPullRequest,
					assistantwire.TodoSharedBlockerKindIssue,
					assistantwire.TodoSharedBlockerKindExternalTarget,
				}).Draw(rt, "kind")
				label := rapid.SampledFrom([]string{"", "Alpha", "Beta", "Gamma"}).Draw(rt, "label")
				u := rapid.SampledFrom([]string{"", "https://example.test/1", "https://example.test/2"}).Draw(rt, "url")
				targetID := rapid.SampledFrom([]wireids.TodoID{"", "todo_1", "todo_2"}).Draw(rt, "targetID")
				status := rapid.SampledFrom([]assistantwire.TodoBlockerTargetStatus{
					"",
					assistantwire.TodoBlockerTargetStatusOpen,
					assistantwire.TodoBlockerTargetStatusDone,
				}).Draw(rt, "status")
				todoID := wireids.TodoID(rapid.SampledFrom([]string{"t1", "t2", "t3", "t4"}).Draw(rt, "todoID"))
				item := assistantwire.TodoSharedBlocker{
					Key:          key,
					Kind:         kind,
					Label:        label,
					URL:          u,
					TodoIds:      []wireids.TodoID{todoID},
					Count:        1,
					TargetTodoID: targetID,
					TargetStatus: status,
				}
				list = append(list, item)
				if validMeta[key] == nil {
					validMeta[key] = map[metaTuple]bool{}
				}
				validMeta[key][metaTuple{kind, label, u, targetID, status}] = true
			}
			raw, err := json.Marshal(list)
			if err != nil {
				rt.Fatal(err)
			}
			inputs[i] = raw
		}

		// Compare original order against reversed order (and a rotated order).
		forward, okF := MergeSharedBlockers(inputs)
		reversed := slices.Clone(inputs)
		slices.Reverse(reversed)
		backward, okB := MergeSharedBlockers(reversed)
		if okF != okB || !bytes.Equal(forward, backward) {
			rt.Fatalf("non-commutative merge:\nforward =%s (ok=%v)\nbackward=%s (ok=%v)", forward, okF, backward, okB)
		}
		if !okF {
			return
		}
		var out []assistantwire.TodoSharedBlocker
		if err := json.Unmarshal(forward, &out); err != nil {
			rt.Fatalf("invalid output json: %v", err)
		}
		for _, g := range out {
			m := metaTuple{g.Kind, g.Label, g.URL, g.TargetTodoID, g.TargetStatus}
			if !validMeta[g.Key][m] {
				rt.Fatalf("synthesized Frankenstein metadata %+v not present in any input for key %q", m, g.Key)
			}
		}
	})
}
