package main

import (
	"sync"
	"testing"
)

// waitForTestBackground makes an app quiescent before a test reads process-wide
// cache counters. DrainPublish waits for publication and served builds, but a
// recall index can finish afterwards and kick one more served rebuild; wait for
// the index and then drain that final rebuild as well.
func waitForTestBackground(a *app) {
	if a == nil {
		return
	}
	a.DrainPublish()
	a.waitRecallIndexBuild()
	a.waitWirePlaces()
	a.DrainPublish()
}

// measurePublishRefreshWithRecallBlock keeps the refresh-triggered recall write
// from overwriting lastReason until after the test has read the refresh result.
func measurePublishRefreshWithRecallBlock(
	t *testing.T,
	a *app,
	beforeRun func(),
	run func(),
) (before, after uint64, reason string) {
	t.Helper()
	waitForTestBackground(a)
	before, _ = servedPublishFloorAndReason(a)
	release := make(chan struct{})
	var once sync.Once
	releaseRecall := func() { once.Do(func() { close(release) }) }
	defer func() {
		releaseRecall()
		a.onBeforeStoreRecallIndex = nil
	}()
	a.onBeforeStoreRecallIndex = func() { <-release }
	if beforeRun != nil {
		beforeRun()
	}
	run()
	after, reason = servedPublishFloorAndReason(a)
	releaseRecall()
	a.waitRecallIndexBuild()
	a.onBeforeStoreRecallIndex = nil
	return before, after, reason
}
