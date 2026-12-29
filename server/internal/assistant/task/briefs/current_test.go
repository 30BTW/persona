package briefs

import (
	"fmt"
	"testing"
)

// currentState is the test's stand-in for the to-do store: a present id is known, and the bool is whether it is open.
func currentState(open map[string]bool) func(string) (known, isOpen bool) {
	return func(id string) (bool, bool) {
		isOpen, known := open[id]
		return known, isOpen
	}
}

func seedContinues(t *testing.T, b *Book, pairs [][2]string) {
	t.Helper()
	b.init()
	for _, pair := range pairs { // [successor, predecessor]
		b.links[pair[0]] = TaskBriefLink{Continues: pair[1]}
	}
}

func TestCurrentWalksTheContinuationLine(t *testing.T) {
	b := New()
	seedContinues(t, b, [][2]string{{"B", "A"}, {"C", "B"}})
	open := map[string]bool{"A": false, "B": false, "C": true}

	if got, ok := b.Current("A", currentState(open)); !ok || got != "C" {
		t.Fatalf("A→B→C: got %q %v, want C true", got, ok)
	}
	if got, ok := b.Current("C", currentState(open)); !ok || got != "C" {
		t.Fatalf("open id: got %q %v, want C true", got, ok)
	}
	if got, ok := b.Current("missing", currentState(open)); ok || got != "" {
		t.Fatalf("unknown id: got %q %v", got, ok)
	}
}

func TestCurrentTwoContinuersAreAmbiguous(t *testing.T) {
	b := New()
	seedContinues(t, b, [][2]string{{"Y", "X"}, {"Z", "X"}})
	open := map[string]bool{"X": false, "Y": true, "Z": true}
	if got, ok := b.Current("X", currentState(open)); ok || got != "" {
		t.Fatalf("two continuing tasks: got %q %v", got, ok)
	}
}

func TestCurrentCycleEnds(t *testing.T) {
	b := New()
	seedContinues(t, b, [][2]string{{"Q", "P"}, {"P", "Q"}})
	open := map[string]bool{"P": false, "Q": false}
	if got, ok := b.Current("P", currentState(open)); ok || got != "" {
		t.Fatalf("cycle: got %q %v", got, ok)
	}
}

func TestCurrentStopsAfterEightHops(t *testing.T) {
	b := New()
	var pairs [][2]string
	for i := 0; i <= continuationHops+1; i++ {
		pairs = append(pairs, [2]string{fmt.Sprintf("n%d", i+1), fmt.Sprintf("n%d", i)})
	}
	seedContinues(t, b, pairs)
	// n0..n8 are known closed; n9 sits one hop beyond the eight processed levels and is the only open one.
	open := map[string]bool{}
	for i := 0; i <= continuationHops; i++ {
		open[fmt.Sprintf("n%d", i)] = false
	}
	open[fmt.Sprintf("n%d", continuationHops+1)] = true
	if got, ok := b.Current("n0", currentState(open)); ok || got != "" {
		t.Fatalf("beyond %d hops: got %q %v", continuationHops, got, ok)
	}
}
