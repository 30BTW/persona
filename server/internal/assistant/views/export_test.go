package views

import (
	"context"
	"encoding/json"
	"slices"
)

// AddToolForTest adds a tool to the views' table, as a new one would be, until the returned function runs.
func AddToolForTest(name string, answer func(ctx context.Context, machine, self string, args json.RawMessage) (string, error)) func() {
	before := viewTools
	viewTools = append(slices.Clip(viewTools), viewTools[0])
	added := &viewTools[len(viewTools)-1]
	added.name = name
	added.answer = func(_ *Component, ctx context.Context, machine, self, _ string, args json.RawMessage) (string, error) {
		return answer(ctx, machine, self, args)
	}
	return func() { viewTools = before }
}
