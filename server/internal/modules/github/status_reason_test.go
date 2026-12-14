package github

import (
	"errors"
	"testing"

	gh "github.com/nwverse/persona/server/extensions/github"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// TestExplainReasonDistinguishesNeverConfigured checks that the status diagnosis carries a stable reason so the
// projection can tell a fresh, never-connected GitHub from a configured one that is offline, revoked or removed.
func TestExplainReasonDistinguishesNeverConfigured(t *testing.T) {
	c := &Connector{machine: "mac"}
	c.cfg = Config{}

	cases := []struct {
		name       string
		err        error
		source     string
		wantState  string
		wantReason string
	}{
		{"fresh device login absent", errNoDeviceLogin, SourceDevice, connectorwire.StateNotSignedIn, connectorwire.ReasonNeverConfigured},
		{"configured computer offline", ErrOffline, SourceMachine, connectorwire.StateNotSignedIn, connectorwire.ReasonOffline},
		{"device authorization revoked", errUnauthorized, SourceDevice, connectorwire.StateNotSignedIn, connectorwire.ReasonUnauthorized},
		{"machine gh authorization revoked", errUnauthorized, SourceMachine, connectorwire.StateNotSignedIn, connectorwire.ReasonUnauthorized},
		{"configured machine removed", ErrNoMachine, SourceMachine, connectorwire.StateNotConfigured, connectorwire.ReasonMissingMachine},
		{"gh missing on configured machine", ErrNoGh, SourceMachine, connectorwire.StateNotSignedIn, connectorwire.ReasonMissingDependency},
		{"gh logged out on configured machine", ErrNotSignedIn, SourceMachine, connectorwire.StateNotSignedIn, connectorwire.ReasonSignedOut},
		{"bad proxy", errBadProxy, SourceMachine, connectorwire.StateNotConfigured, connectorwire.ReasonBadConfiguration},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c.acct.Choose(gh.AuthSource{Source: tc.source})
			state, reason, message := c.explain(tc.err)
			if state != tc.wantState {
				t.Errorf("state = %q, want %q", state, tc.wantState)
			}
			if reason != tc.wantReason {
				t.Errorf("reason = %q, want %q", reason, tc.wantReason)
			}
			if message == "" {
				t.Error("explain returned an empty message")
			}
		})
	}
}

func TestExplainUnknownErrorIsRuntime(t *testing.T) {
	c := &Connector{machine: "mac"}
	state, reason, _ := c.explain(errors.New("boom"))
	if state != connectorwire.StateError || reason != connectorwire.ReasonRuntimeError {
		t.Fatalf("unknown error = (%q,%q), want (%q,%q)", state, reason, connectorwire.StateError, connectorwire.ReasonRuntimeError)
	}
}
