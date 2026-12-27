package main

import "testing"

func TestEventConsumerProcessGroup(t *testing.T) {
	if !eventConsumerAttrs().Setpgid {
		t.Fatal("event consumer must have its own process group for shutdown")
	}
}
