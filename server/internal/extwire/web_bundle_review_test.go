package extwire

import (
	"encoding/json"
	"testing"
	"time"
)

func TestWebBundleActionContractWireCompatibility(t *testing.T) {
	for _, input := range []string{`[]`, `["preview"]`, `{"allowed_actions":["preview"]}`, `{"allowed_actions":null}`, `null`} {
		t.Run(input, func(t *testing.T) {
			var contract PageActionContract
			if err := json.Unmarshal([]byte(input), &contract); err != nil {
				t.Fatal(err)
			}
			if !contract.validFor(WebBundleStatic) || contract.validFor(WebBundlePrivileged) != (input != `null`) {
				t.Fatal("unexpected action contract validity")
			}
			encoded, err := json.Marshal(contract)
			if err != nil || string(encoded) != input {
				t.Fatalf("encoded action contract = %s, %v; want %s", encoded, err, input)
			}
		})
	}
	var missing PageSnapshot
	if err := json.Unmarshal([]byte(`{}`), &missing); err != nil || missing.ActionContract.validFor(WebBundleStatic) {
		t.Fatalf("missing action contract accepted: %v", err)
	}
}

func TestWebBundleStatusReviewExpiryWireCompatibility(t *testing.T) {
	expiry := time.Date(2026, 12, 4, 12, 3, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		job    WebBundleReviewJobID
		expiry time.Time
		wire   string
	}{
		{name: "inactive"},
		{name: "active", job: "fixture-job", expiry: expiry, wire: `"2026-12-04T12:03:00Z"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := WebBundleStatus{ReviewJobID: tc.job, ReviewExpiresAt: tc.expiry, ActionContract: NewPageActionContract(nil)}
			encoded, err := json.Marshal(status)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &fields); err != nil {
				t.Fatal(err)
			}
			if got := string(fields["review_expires_at"]); got != tc.wire {
				t.Fatalf("review_expires_at = %s, want %s", got, tc.wire)
			}
			if got := string(fields["action_contract"]); got != `[]` {
				t.Fatalf("action_contract = %s, want []", got)
			}
		})
	}
}
