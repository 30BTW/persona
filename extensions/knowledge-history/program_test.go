package main

import (
	"slices"
	"testing"
)

func TestScheduleOnlyChoosesDueSources(t *testing.T) {
	states := []sourceState{{State: "done"}, {State: "deferred"}, {State: "deferred", ModeChanged: true}, {State: "unavailable"}, {}, {State: "deferred", Requeue: true}}
	if order := prepare(states); !slices.Equal(order, []int{2, 4, 5}) {
		t.Fatal(order)
	}
}
