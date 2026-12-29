package syncsucc

import (
	"context"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
)

// Runtime is the manager-side process and storage operations the successor needs. The manager implements it with
// its normal apply/teardown and database paths; this package does not start another process or build a sandbox.
type Runtime interface {
	// Record returns the verified installed extension record and whether it is the declared successor id.
	Record(ctx context.Context, extensionID string) (extension.Record, bool)
	// Proc is the extension's current process, nil while it does not run.
	Proc(extensionID string) *host.Proc
	// Apply starts or restarts the extension through the registry runtime, including its spec, sandbox, grants
	// and connector registration.
	Apply(ctx context.Context, extensionID string) error
	// StopRuntime tears down the process and removes its connectors through the normal path.
	StopRuntime(ctx context.Context, extensionID string) error
	// Backend is the record engine.
	Backend() Backend
	// VerifyToken performs the same real tenant-token exchange and bot-info check as choosing the token source.
	VerifyToken(ctx context.Context) error
}

// Successor orchestrates the handover for one declared capability. The root supplies the canonical no-successor
// sentinel (larksyncwire.ErrNoSuccessor) so the scheduler's quiet-skip check matches every failure here.
type Successor struct {
	rt      Runtime
	extID   string
	missing error
}

// New builds the successor for extensionID.
func New(rt Runtime, extensionID string, missing error) *Successor {
	return &Successor{rt: rt, extID: extensionID, missing: missing}
}

// VerifyToken checks the token source before the handover copies anything, and answers the public id of the verified
// extension: the owner record keeps it, and MayRemove compares it.
func (s *Successor) VerifyToken(ctx context.Context) (string, error) {
	rec, ok := s.rt.Record(ctx, s.extID)
	if !ok || !s.verified(rec) {
		return "", s.missing
	}
	return rec.ID, s.rt.VerifyToken(ctx)
}

// Stop ends the extension process and gives its connector back through the manager's teardown. The storage handle
// is then bound to a host run so the hub can copy into the extension's records.
func (s *Successor) Stop(ctx context.Context) (*Handle, error) {
	if err := s.rt.StopRuntime(ctx, s.extID); err != nil {
		return nil, err
	}
	rec, ok := s.rt.Record(ctx, s.extID)
	if !ok {
		return nil, s.missing
	}
	return BindHostRun(ctx, s.rt.Backend(), rec)
}

// Start runs the extension again through the normal path and returns its storage on the process's own run. While the hub
// has the connector only calls start the program, so Start holds it until it is ready. The connector is registered only
// when the saved owner is the extension; the manager's registration gate decides that.
func (s *Successor) Start(ctx context.Context) (*Handle, error) {
	if err := s.rt.Apply(ctx, s.extID); err != nil {
		return nil, err
	}
	proc := s.rt.Proc(s.extID)
	if proc == nil {
		return nil, s.missing
	}
	defer proc.Hold()()
	wait, cancel := context.WithTimeout(ctx, host.ReadyWithin)
	defer cancel()
	if err := proc.Wait(wait); err != nil {
		return nil, err
	}
	return s.Records(ctx)
}

// Records is the storage beside the running process.
func (s *Successor) Records(ctx context.Context) (*Handle, error) {
	proc := s.rt.Proc(s.extID)
	if proc == nil {
		return nil, s.missing
	}
	run := proc.Run()
	if run == "" {
		return nil, s.missing
	}
	rec, found := s.rt.Record(ctx, s.extID)
	if !found {
		return nil, s.missing
	}
	return Open(s.rt.Backend(), rec, run)
}

// verified rechecks the package provenance of the installed record; the manifest claim was checked at install, but a
// same-id package installed before this rule or switched in later must not drive the handover.
func (s *Successor) verified(rec extension.Record) bool {
	if rec.ID != s.extID {
		return false
	}
	source, official := extension.ProvenanceOf(&extension.Extension{Record: rec})
	return VerifiedSource(source, official)
}
