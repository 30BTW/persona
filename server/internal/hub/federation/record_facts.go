package federation

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// recordFacts are the hub-core facts needed to assemble a mesh record outside
// the center-only section. The alias over an unexported record keeps the
// application package's exported-record count at zero.
type recordFacts struct {
	Endpoints    []string
	Machines     []RecMachine
	AppOrigins   []string
	ShareOrigins []string
}

// RecordFacts is the exported alias for the host port.
type RecordFacts = recordFacts

// centerRecordFacts are the facts only a center publishes.
type centerRecordFacts struct {
	SharingOrigin          string
	SharingDedicated       bool
	ArtifactsOrigin        string
	ArtifactsAliasOrigins  []string
	ArtifactsAllowIndexing bool
	SignIn                 *SignInIdentity
	RevokedMachines        []wireids.MachineID
	RevokedNodeUIDs        []devicewire.NodeUID
	RevokedEntries         []devicewire.RevokedNodeEntry
}

// CenterRecordFacts is the exported alias for the host port.
type CenterRecordFacts = centerRecordFacts

// meshSignInTimeout bounds the local sign-in identity read while building a
// center record.
const meshSignInTimeout = 2 * time.Second

// BuildRecord assembles this hub's current topology record. Epoch and rev are
// assigned when the record is published.
func (h *peer) BuildRecord() *Record {
	port, fp, fpNext := h.tlsPins()
	rec := &Record{
		HubID:          h.hubID(),
		Name:           h.hubName(),
		Version:        h.version(),
		TLSPort:        port,
		FP:             fp,
		FPNext:         fpNext,
		PlainEndpoints: h.PlainEndpoints(),
		Instance:       h.DRInstance(),
		CenterInstance: h.DRCenterInstance(),
	}
	facts := h.Host.RecordFacts()
	rec.Endpoints = facts.Endpoints
	rec.Neighbors, rec.Center, rec.Term = h.RecordHeader()
	rec.Machines = facts.Machines
	rec.AppOrigins = facts.AppOrigins
	rec.ShareOrigins = facts.ShareOrigins

	if h.IsCenter() {
		ctx, cancel := context.WithTimeout(context.Background(), meshSignInTimeout)
		center := h.Host.CenterRecordFacts(ctx)
		cancel()
		if center.SharingOrigin != "" {
			rec.SharingOrigin = center.SharingOrigin
			rec.SharingDedicated = center.SharingDedicated
		}
		if center.ArtifactsOrigin != "" {
			rec.ArtifactsOrigin = center.ArtifactsOrigin
			rec.ArtifactsAliasOrigins = center.ArtifactsAliasOrigins
			rec.ArtifactsAllowIndexing = center.ArtifactsAllowIndexing
		}
		rec.SignIn = center.SignIn
		rec.RevokedSync = true
		rec.RevokedMachines = center.RevokedMachines
		rec.RevokedNodeUIDs = center.RevokedNodeUIDs
		rec.RevokedEntries = center.RevokedEntries
	}
	return rec
}
