package extmgr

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
func (f *handoffGrantFake) Setting(context.Context, string, any) (bool, error) { return false, nil }
func (f *handoffGrantFake) PutSetting(context.Context, string, any) error      { return nil }
func (f *handoffGrantFake) ConsumeOwnerActionGrant(context.Context, string, string, string, string, string,
	string, string, time.Time) (db.RecordingOwnerActionClaim, error) {
	return db.RecordingOwnerActionClaim{}, nil
}

type handoffRuntimeFake struct{}

func (handoffRuntimeFake) Start() func() (func(), bool)                        { return nil }
func (handoffRuntimeFake) Close()                                              {}
func (handoffRuntimeFake) BindRun(string, *host.Spec)                          {}
func (handoffRuntimeFake) SandboxSockets(string) []string                      { return nil }
func (handoffRuntimeFake) RevokeRun(string, uint64)                            {}
func (handoffRuntimeFake) RunCredential(string, uint64) (string, string, bool) { return "", "", false }
func (handoffRuntimeFake) RunBinding(id string) (string, string) {
	return id, "4"
}
func (handoffRuntimeFake) ChoiceChanged() {}

func TestIssueRecordingHandoffRefOnlyForOwnerHandoff(t *testing.T) {
	grants := &handoffGrantFake{}
	h := &Manager{store: grants, extensions: &extensions{}}
	h.opts.Runtime = handoffRuntimeFake{}
	body := `{"machine_id":"m1","session_id":"agent-9","title":"Agent"}`
	newReq := func(method, target, role string) *http.Request {
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		return r.WithContext(withPrincipal(r.Context(), principal{Role: role, ID: "phone-1"}))
	}
	hp := &hubExtension{id: recordingExtensionID}

	r := h.issueRecordingHandoffRef(newReq(http.MethodPost, "/api/v1/recordings/rec-1/handoff", roleFull), hp)
	if r.Header.Get(recordingOwnerActionHeader) == "" {
		t.Fatal("owner handoff received no ref")
	}
	if grants.issued.RecordingID != "rec-1" || grants.issued.MachineID != "m1" || grants.issued.SessionID != "agent-9" ||
		grants.issued.ApproverDevice != "phone-1" || grants.issued.Generation != "4" || grants.issued.ExtensionKey != recordingExtensionID {
		t.Fatalf("issued binding = %+v", grants.issued)
	}

	for _, tc := range []struct {
		name   string
		method string
		path   string
		role   string
	}{
		{"extension caller", http.MethodPost, "/api/v1/recordings/rec-1/handoff", roleExtension},
		{"other route", http.MethodPost, "/api/v1/recordings/rec-1/just-me", roleFull},
		{"GET", http.MethodGet, "/api/v1/recordings/rec-1/handoff", roleFull},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := h.issueRecordingHandoffRef(newReq(tc.method, tc.path, tc.role), hp)
			if r.Header.Get(recordingOwnerActionHeader) != "" {
				t.Fatal("ref issued outside the owner handoff entry")
			}
		})
	}
}
