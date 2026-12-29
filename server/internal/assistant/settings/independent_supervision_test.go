package settings

import (
	"testing"
	"time"
)

func TestIndependentSinceRequiresAnExplicitSelection(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	later := now.Add(time.Hour)
	for _, saved := range []*bool{nil, new(false), new(true)} {
		since := IndependentSince(saved, nil, false, now)
		if since == nil || !since.Equal(now) {
			t.Fatal("first independent selection did not establish its boundary")
		}
		if got := IndependentSince(new(false), since, false, later); got == nil || !got.Equal(now) {
			t.Fatal("replaying the request changed the eligible tasks")
		}
		if got := IndependentSince(new(false), since, true, later); got != nil {
			t.Fatal("returning to Main kept the independent route")
		}
		if got := IndependentSince(new(true), since, false, later); got == nil || !got.Equal(later) {
			t.Fatal("a subsequent opt-in revived old work")
		}
	}
}
