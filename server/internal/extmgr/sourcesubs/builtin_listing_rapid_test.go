package sourcesubs

import (
	"context"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// listingBase carries the manifest and status the listing rule reads; the
// concrete types differ only in whether they implement the Inbox interface.
type listingBase struct {
	id         string
	caps       []connector.Capability
	state      string
	syncHealth int
}

func (b listingBase) ID() string   { return b.id }
func (b listingBase) Name() string { return "Example " + b.id }
func (b listingBase) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: b.caps}
}
func (b listingBase) Status(context.Context) connector.Status {
	st := connector.Status{State: b.state}
	if b.syncHealth > 0 {
		st.SyncHealth = make([]connectorwire.SyncHealth, b.syncHealth)
	}
	return st
}

type listingInboxConn struct{ listingBase }

func (listingInboxConn) Collect(context.Context) ([]connector.InboxThing, error) {
	return nil, nil
}
func (listingInboxConn) Reply(context.Context, connector.InboxReply) error { return nil }

type listingPlainConn struct{ listingBase }

func listingConnector(b listingBase, implementsInbox bool) connector.Connector {
	if implementsInbox {
		return listingInboxConn{listingBase: b}
	}
	return listingPlainConn{listingBase: b}
}

// TestSourceListingByCapabilityRapid proves source listing depends only on
// declared capabilities, the implemented Inbox interface and setup status; the
// connector id (including the historical "mail" number) never grants an
// exemption.
func TestSourceListingByCapabilityRapid(t *testing.T) {
	ids := []string{"mail", "renamed-mail", "github", "custom-source"}
	states := []string{connector.StateOK, connector.StateNotConfigured, connector.StateError, connector.StateStarting}
	rapid.Check(t, func(rt *rapid.T) {
		id := rapid.SampledFrom(ids).Draw(rt, "id")
		otherID := rapid.SampledFrom(ids).Draw(rt, "otherID")
		hasInboxCap := rapid.Bool().Draw(rt, "inboxCapability")
		hasArchiveCap := rapid.Bool().Draw(rt, "archiveCapability")
		hasStatusCap := rapid.Bool().Draw(rt, "statusCapability")
		implementsInbox := rapid.Bool().Draw(rt, "implementsInbox")
		state := rapid.SampledFrom(states).Draw(rt, "state")
		health := rapid.IntRange(0, 2).Draw(rt, "syncHealthEntries")

		var caps []connector.Capability
		if hasInboxCap {
			caps = append(caps, connector.CapInbox)
		}
		if hasArchiveCap {
			caps = append(caps, connector.CapArchive)
		}
		if hasStatusCap {
			caps = append(caps, connector.CapStatus)
		}
		base := listingBase{id: id, caps: caps, state: state, syncHealth: health}

		// Frozen rule: inbox capability plus implementation, or archive.
		capabilityOK := (hasInboxCap && implementsInbox) || hasArchiveCap
		// Without CapStatus the framework reports StateOK and ignores the
		// connector's own Status; otherwise its state and health decide setup.
		effectiveState := connector.StateOK
		if hasStatusCap {
			effectiveState = state
		}
		configured := effectiveState != connector.StateNotConfigured || health > 0
		wantListed := capabilityOK && configured

		wantStatus := connector.Status{}
		if capabilityOK {
			if hasStatusCap {
				wantStatus = connector.Status{State: state}
				if health > 0 {
					wantStatus.SyncHealth = make([]connectorwire.SyncHealth, health)
				}
			} else {
				wantStatus = connector.Status{State: connector.StateOK}
			}
		}

		ctx := context.Background()
		listed, status := (builtinSources{}).listed(ctx, listingConnector(base, implementsInbox))
		if listed != wantListed {
			rt.Fatalf("id=%q caps=%v inboxImpl=%v state=%q statusCap=%v health=%d listed=%v, want %v",
				id, caps, implementsInbox, state, hasStatusCap, health, listed, wantListed)
		}
		if status.State != wantStatus.State || len(status.SyncHealth) != len(wantStatus.SyncHealth) {
			rt.Fatalf("status = %+v, want state=%q health=%d", status, wantStatus.State, len(wantStatus.SyncHealth))
		}

		// Renaming the source leaves the listing result and status unchanged.
		renamed := base
		renamed.id = otherID
		renamedListed, renamedStatus := (builtinSources{}).listed(ctx, listingConnector(renamed, implementsInbox))
		if renamedListed != listed || renamedStatus.State != status.State || len(renamedStatus.SyncHealth) != len(status.SyncHealth) {
			rt.Fatalf("source rename changed listing: %q -> %q: (%v,%+v) vs (%v,%+v)",
				id, otherID, listed, status, renamedListed, renamedStatus)
		}
	})

	// Explicit regression samples for the removed mail exemption.
	ctx := context.Background()
	mail := listingBase{id: "mail", state: connector.StateOK}
	if ok, _ := (builtinSources{}).listed(ctx, listingConnector(mail, true)); ok {
		t.Fatal("mail id without inbox/archive capabilities must not be listed")
	}
	mailArchive := mail
	mailArchive.caps = []connector.Capability{connector.CapArchive, connector.CapStatus}
	if ok, _ := (builtinSources{}).listed(ctx, listingConnector(mailArchive, false)); !ok {
		t.Fatal("mail connector with archive capability and ok status must still be listed")
	}
	mailUnconfigured := mailArchive
	mailUnconfigured.state = connector.StateNotConfigured
	if ok, _ := (builtinSources{}).listed(ctx, listingConnector(mailUnconfigured, false)); ok {
		t.Fatal("unconfigured mail archive connector must not be listed")
	}
	renamedArchive := mailArchive
	renamedArchive.id = "renamed-mail"
	if ok, _ := (builtinSources{}).listed(ctx, listingConnector(renamedArchive, false)); !ok {
		t.Fatal("renamed connector with archive capability must be listed identically")
	}
}
