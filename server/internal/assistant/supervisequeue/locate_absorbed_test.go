package supervisequeue

import (
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func TestLocateAnywhereAdjustsIndexAfterAbsorbedRemovals(t *testing.T) {
	same := func(a, b string) bool { return a == b }

	t.Run("absorbed element before target shifts returned index", func(t *testing.T) {
		q := []string{"head", "abs1", "target", "tail"}
		rest, at, ok := Locate(q, "target", []string{"abs1"}, true, same)
		if !ok {
			t.Fatal("Locate returned ok=false, want true")
		}
		if at < 0 || at >= len(rest) {
			t.Fatalf("Locate returned out-of-range index %d for len(rest)=%d (%v)", at, len(rest), rest)
		}
		if rest[at] != "target" {
			t.Fatalf("rest[%d] = %q, want %q (rest=%v)", at, rest[at], "target", rest)
		}
		want := []string{"head", "target", "tail"}
		if !slices.Equal(rest, want) {
			t.Fatalf("rest = %v, want %v", rest, want)
		}
	})

	t.Run("multiple absorbed elements before tail target do not return out-of-bounds index", func(t *testing.T) {
		q := []string{"head", "abs1", "abs2", "target"}
		rest, at, ok := Locate(q, "target", []string{"abs1", "abs2"}, true, same)
		if !ok {
			t.Fatal("Locate returned ok=false, want true")
		}
		if at < 0 || at >= len(rest) || rest[at] != "target" {
			t.Fatalf("Locate returned rest=%v at=%d, want valid index pointing to target", rest, at)
		}
	})

	t.Run("absorbed cannot consume the sole located target message", func(t *testing.T) {
		q := []string{"head", "target", "tail"}
		rest, at, ok := Locate(q, "target", []string{"target"}, true, same)
		if ok || rest != nil || at != 0 {
			t.Fatalf("Locate(target absorbed) = (%v, %d, %v), want (nil, 0, false)", rest, at, ok)
		}
	})

	t.Run("duplicate target allows absorbing sibling copy while preserving located target", func(t *testing.T) {
		q := []string{"head", "target", "target", "tail"}
		rest, at, ok := Locate(q, "target", []string{"target"}, true, same)
		if !ok || at < 0 || at >= len(rest) || rest[at] != "target" {
			t.Fatalf("Locate(dup target) = (%v, %d, %v), want valid target slot", rest, at, ok)
		}
		want := []string{"head", "target", "tail"}
		if !slices.Equal(rest, want) {
			t.Fatalf("rest = %v, want %v", rest, want)
		}
	})
}

func TestLocateInvariantProperty(t *testing.T) {
	same := func(a, b string) bool { return a == b }
	rapid.Check(t, func(rt *rapid.T) {
		alphabet := []string{"a", "b", "c", "d", "e"}
		qLen := rapid.IntRange(0, 10).Draw(rt, "qLen")
		q := make([]string, qLen)
		for i := range q {
			q[i] = rapid.SampledFrom(alphabet).Draw(rt, "q")
		}
		msg := rapid.SampledFrom(alphabet).Draw(rt, "msg")
		absLen := rapid.IntRange(0, 5).Draw(rt, "absLen")
		absorbed := make([]string, absLen)
		for i := range absorbed {
			absorbed[i] = rapid.SampledFrom(alphabet).Draw(rt, "abs")
		}
		anywhere := rapid.Bool().Draw(rt, "anywhere")

		rest, at, ok := Locate(q, msg, absorbed, anywhere, same)
		if !ok {
			return
		}
		if at < 0 || at >= len(rest) {
			rt.Fatalf("out-of-bounds index at=%d for rest=%v (q=%v msg=%q absorbed=%v anywhere=%v)", at, rest, q, msg, absorbed, anywhere)
		}
		if rest[at] != msg {
			rt.Fatalf("rest[%d]=%q != msg=%q (rest=%v q=%v absorbed=%v anywhere=%v)", at, rest[at], msg, rest, q, absorbed, anywhere)
		}
		if !anywhere && at != 0 {
			rt.Fatalf("anywhere=false returned at=%d != 0", at)
		}
		if len(rest)+len(absorbed) != len(q) {
			rt.Fatalf("len(rest)=%d + len(absorbed)=%d != len(q)=%d", len(rest), len(absorbed), len(q))
		}
	})
}
