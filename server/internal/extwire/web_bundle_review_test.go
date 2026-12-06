package extwire

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestWebBundleModelVerdictSchema(t *testing.T) {
	for _, verdict := range []WebBundleVerdict{WebBundlePass, WebBundleHighRisk, WebBundleIncomplete} {
		raw := fmt.Appendf(nil, `{"verdict":%q,"summary":"Reviewed.","findings":[]}`, verdict)
		if got := DecodeWebBundleReviewResult(raw); got.Verdict != verdict || got.Failure != "" || !got.Valid() {
			t.Fatalf("%s: %+v", verdict, got)
		}
	}
	for _, raw := range []string{
		`{"verdict":"pass","summary":"Reviewed.","findings":[]}`,
		`{"Verdict":"PASS","summary":"Reviewed.","findings":[]}`,
		`{"verdict":"PASS","summary":"Reviewed.","findings":[],"unknown":0}`,
		`{"verdict":"PASS","summary":"Reviewed.","findings":[],"failure":""}`,
		`{"verdict":"HIGH_RISK","verdict":"PASS","summary":"Reviewed.","findings":[]}`,
		`{"verdict":"PASS","summary":"Reviewed.","findings":null}`,
		`{"verdict":"PASS","summary":"Reviewed.","findings":[null]}`,
		`{"verdict":"PASS","summary":"Reviewed.","findings":[]} {}`,
		`{"verdict":"PASS","findings":[]}`,
		`{"verdict":"PASS","summary":"Reviewed."}`,
	} {
		if got := DecodeWebBundleReviewResult([]byte(raw)); got.Verdict != WebBundleIncomplete || got.Failure != ReviewTruncated {
			t.Errorf("accepted %s as %+v", raw, got)
		}
	}
}

func TestWebBundleEvidenceLimitCountsEncodedBytes(t *testing.T) {
	// Each '<' takes six JSON bytes after escaping.
	source := bytes.Repeat([]byte{'<'}, WebBundleReviewEvidenceLimit/6)
	s := PageSnapshot{Entry: "index.html", Contents: map[string][]byte{"index.html": source},
		Files: []PageSnapshotFile{{Path: "index.html", Bytes: len(source), SHA256: PageDigest(fmt.Sprintf("%x", sha256.Sum256(source)))}}}
	if raw, failure := WebBundleReviewData(s); failure != ReviewTruncated || raw != nil {
		t.Fatalf("large input: %d bytes, failure %s", len(raw), failure)
	}
	source[0] = '>'
	if raw, failure := WebBundleReviewData(s); failure != ReviewMissing || raw != nil {
		t.Fatalf("modified file: %d bytes, failure %s", len(raw), failure)
	}
}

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

func TestWebBundleReviewOptionWireCompatibility(t *testing.T) {
	const old = `{"provider":"launcher.codex","model":"gpt-5.4","effort":"high","label":"Codex","default":true}`
	var option WebBundleReviewOption
	if err := json.Unmarshal([]byte(old), &option); err != nil {
		t.Fatal(err)
	}
	if encoded, err := json.Marshal(option); err != nil || string(encoded) != old {
		t.Fatalf("legacy option encoded as %s, %v", encoded, err)
	}
	option.Agent, option.MachineID = "codex", "fixture-computer"
	option.Models = []WebBundleReviewModel{
		{ID: "gpt-5.4", Name: "GPT 5.4", Efforts: []string{"low", "high"}, DefaultEffort: "low", Default: true},
		{ID: "fixture-small", NoEffort: true},
	}
	want := old[:len(old)-1] + `,"agent":"codex","machine_id":"fixture-computer","models":[` +
		`{"id":"gpt-5.4","name":"GPT 5.4","efforts":["low","high"],"default_effort":"low","default":true},` +
		`{"id":"fixture-small","no_effort":true}]}`
	if encoded, err := json.Marshal(option); err != nil || string(encoded) != want {
		t.Fatalf("catalog option encoded as %s, %v; want %s", encoded, err, want)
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

func TestWebBundleRuntimeWireCompatibility(t *testing.T) {
	for _, tc := range []struct {
		value any
		wire  string
	}{
		{WebBundleActionResponse{}, `{}`},
		{WebBundleActionResponse{Toast: "Done", State: "extension state"}, `{"toast":"Done","state":"extension state"}`},
		{WebBundleRevokedEvent{Type: EventWebBundleGrantRevoked, Manager: "example", GrantID: "grant-id"},
			`{"type":"extensions.web_bundle_grant_revoked","manager":"example","grant_id":"grant-id"}`},
	} {
		encoded, err := json.Marshal(tc.value)
		if err != nil || string(encoded) != tc.wire {
			t.Errorf("encoded %T = %s (%v), want %s", tc.value, encoded, err, tc.wire)
		}
	}
	if !EventWebBundleGrantRevoked.Valid() || WebBundleEventType("").Valid() || WebBundleEventType("unknown").Valid() {
		t.Error("only the declared Web bundle event type should be valid")
	}
}
