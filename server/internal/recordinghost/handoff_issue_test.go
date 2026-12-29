package recordinghost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension/host"
)

type handoffGrantFake struct {
	issued db.RecordingOwnerAction
}

func (f *handoffGrantFake) PutOwnerActionGrant(_ context.Context, _ string, action db.RecordingOwnerAction) error {
	f.issued = action
	return nil
}
func (f *handoffGrantFake) ConsumeOwnerActionGrant(context.Context, string, string, string, string, string,
	string, string, time.Time) (db.RecordingOwnerActionClaim, error) {
	return db.RecordingOwnerActionClaim{}, nil
}

func TestIssueHandoffRefOnlyForOwnerHandoff(t *testing.T) {
	grants := &handoffGrantFake{}
	harness := newSessionBridgeHarness(t)
	svc := New(moduleID, shortTempDir(t), WithOwnerActions(grants), WithLogf(t.Logf))
	svc.session = harness.bridge

	body := `{"machine_id":"m1","session_id":"agent-9","title":"Agent"}`
	newReq := func(method, target string) *http.Request {
		return httptest.NewRequest(method, target, strings.NewReader(body))
	}

	r := svc.issueHandoff(newReq(http.MethodPost, "/api/v1/recordings/rec-1/handoff"), moduleID, host.NewCaller("phone-1", "full", "", true))
	if r.Header.Get(ownerActionHeader) == "" {
		t.Fatal("owner handoff received no ref")
	}
	if grants.issued.RecordingID != "rec-1" || grants.issued.MachineID != "m1" || grants.issued.SessionID != "agent-9" ||
		grants.issued.ApproverDevice != "phone-1" || grants.issued.ExtensionKey != moduleID {
		t.Fatalf("issued binding = %+v", grants.issued)
	}
	if want := harness.bridge.generationOf(moduleID); want == "" || grants.issued.Generation != want {
		t.Fatalf("generation = %q, want session grant %q", grants.issued.Generation, want)
	}

	// Each row breaks exactly one condition of the owner's handoff.
	const handoff = "/api/v1/recordings/rec-1/handoff"
	for _, tc := range []struct {
		name, method, path string
		caller             host.Caller
	}{
		{"an extension", http.MethodPost, handoff, host.NewCaller("phone-1", "full", "ext", true)},
		{"a narrowed device", http.MethodPost, handoff, host.NewCaller("phone-1", "answer", "", false)},
		{"no device", http.MethodPost, handoff, host.NewCaller("", "full", "", true)},
		{"another route", http.MethodPost, "/api/v1/recordings/rec-1/just-me", host.NewCaller("phone-1", "full", "", true)},
		{"another method", http.MethodGet, handoff, host.NewCaller("phone-1", "full", "", true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := svc.issueHandoff(newReq(tc.method, tc.path), moduleID, tc.caller)
			if r.Header.Get(ownerActionHeader) != "" {
				t.Fatal("ref issued outside the owner handoff entry")
			}
		})
	}
}
