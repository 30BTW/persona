package main

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestFinishErrorWrappingDistinguishesPanicAndPreservesCause(t *testing.T) {
	store := newWriteStore("")

	_, _, err := store.commitCtx(context.Background(), "panic-1", "k", func() (string, error) {
		panic("boom")
	})
	if err == nil {
		t.Fatal("panic write must return an error")
	}
	if !errors.Is(err, errUnknownOutcome) {
		t.Fatalf("panic error must wrap errUnknownOutcome: %v", err)
	}
	if got := strings.Count(err.Error(), errUnknownOutcome.Error()); got != 1 {
		t.Fatalf("panic error repeats the outcome text %d times: %v", got, err)
	}

	cause := errors.New("remote boom")
	_, _, err = store.commitCtx(context.Background(), "cause-1", "k2", func() (string, error) {
		return "", cause
	})
	if err == nil {
		t.Fatal("failed write must return an error")
	}
	if !errors.Is(err, errUnknownOutcome) {
		t.Fatalf("failure must wrap errUnknownOutcome: %v", err)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("original cause must remain in the error chain: %v", err)
	}
}
