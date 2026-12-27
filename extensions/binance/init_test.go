package main

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestConcurrentInitClientGeneration runs init concurrently on one app.
// Replacing the client generation must read the old pointer under the same
// lock that publishes the new one; go test -race detects the split read.
func TestConcurrentInitClientGeneration(t *testing.T) {
	a := newApp()
	a.noLoop = true
	dir := t.TempDir()
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    json.RawMessage(`{}`),
		Extension: &wire.ExtensionInfo{ID: connectorID, DataDir: dir},
	}}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := a.init(context.Background(), in, nil); err != nil {
				t.Errorf("init failed: %v", err)
			}
		}()
	}
	wg.Wait()
}
