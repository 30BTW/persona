package needsyoutest

import (
	"slices"
	"testing"
)

func TestU8CorpusShapeAndServerKnownDifferences(t *testing.T) {
	doc := readCorpus(t, "../../../../../../spec/fixtures/needs-you/u8/cases.json")
	if doc.Version != 1 {
		t.Fatalf("corpus version = %d, want 1", doc.Version)
	}
	if len(doc.Cases) != len(requiredCases) {
		t.Fatalf("corpus has %d cases, want %d", len(doc.Cases), len(requiredCases))
	}
	var names []string
	serverMarks := map[string][]string{}
	for _, c := range doc.Cases {
		names = append(names, c.Name)
		for _, mark := range c.KnownDifferences {
			if mark.Client == "server" {
				serverMarks[c.Name] = append(serverMarks[c.Name], mark.Decision)
			}
		}
	}
	slices.Sort(names)
	want := slices.Clone(requiredCases)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("corpus scenario names = %v, want %v", names, want)
	}
	// The corpus carries no server known_differences: every server drift was converged in PR 3. Client marks may be
	// retired by later client PRs without touching the server contract.
	serverMarkCount := 0
	for _, decisions := range serverMarks {
		serverMarkCount += len(decisions)
	}
	if serverMarkCount != 0 || len(serverMarks) != 0 {
		t.Fatalf("server known_differences = %v (%d marks), want none", serverMarks, serverMarkCount)
	}
}
