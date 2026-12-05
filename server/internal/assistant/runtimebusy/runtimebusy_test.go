package runtimebusy

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRefusal(t *testing.T) {
	coded := func(code, data string) error {
		e := &rpc.Error{Code: code, Message: "x"}
		if data != "" {
			e.Data = json.RawMessage(data)
		}
		return fmt.Errorf("session.start: %w", e)
	}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"pool full", coded(proto.CodeAgyPoolFull, `{"delivered":"none","retryable":true}`), true},
		{"pool full without data", coded(proto.CodeAgyPoolFull, ""), true},
		{"upgrading", coded(proto.CodeAgyUpgrading, `{"delivered":"none","retryable":true}`), true},
		{"cold start", coded(proto.CodeAgyColdStartTimeout, `{"delivered":"none","retryable":true}`), true},
		{"other runtime, retryable and not delivered", coded("runtime_busy", `{"delivered":"none","retryable":true}`), true},
		{"other runtime, retryable but delivery unknown", coded("runtime_busy", `{"delivered":"unknown","retryable":true}`), false},
		{"other runtime, not retryable", coded("runtime_busy", `{"delivered":"none","retryable":false}`), false},
		{"other runtime, no flags", coded("runtime_busy", ""), false},
		{"pool full that says it was delivered", coded(proto.CodeAgyPoolFull, `{"delivered":"yes","retryable":true}`), false},
		{"pool full that says not retryable", coded(proto.CodeAgyPoolFull, `{"delivered":"none","retryable":false}`), false},
		{"cancelled", coded("cancelled", `{"delivered":"none","retryable":true}`), false},
		{"incompatible", coded(proto.CodeAgyIncompatible, `{"delivered":"none"}`), false},
		{"uncoded", errors.New("agy_pool_full"), false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, ok := Refusal(tc.err)
			if ok != tc.want || ok && code == "" || !ok && code != "" {
				t.Fatalf("Refusal(%v) = %q, %v; want ok %v", tc.err, code, ok, tc.want)
			}
		})
	}
}
