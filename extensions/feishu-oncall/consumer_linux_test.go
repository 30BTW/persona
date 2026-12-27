package main

import (
	"syscall"
	"testing"
)

func TestEventConsumerParentDeathSignal(t *testing.T) {
	if eventConsumerAttrs().Pdeathsig != syscall.SIGTERM {
		t.Fatal("Linux event consumer must exit when its parent dies")
	}
}
