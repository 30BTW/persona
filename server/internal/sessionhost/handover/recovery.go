package handover

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/sessionhost"
)

// RunnerAdapter is what the resident supplies to take runners back.
type RunnerAdapter interface {
	EntrySession(sessionhost.Hosted) string
	Restore(context.Context, sessionhost.Host, sessionhost.Hosted, sessionhost.Stream) bool
	Retire(conv string)
	Logf(string, ...any)
	// Again is the stdio-only coordinator for a second take back without terminal panes.
	Again() (*Coordinator, error)
}

// RunnerRecovery takes the reserved generation back through the resident's
// adapter. retry marks an attempt after a failed publication or commit.
type RunnerRecovery struct {
	adapter    RunnerAdapter
	host       sessionhost.Host
	retry      bool
	storageErr error
}

func NewRunnerRecovery(adapter RunnerAdapter, host sessionhost.Host, retry bool) *RunnerRecovery {
	return &RunnerRecovery{adapter: adapter, host: host, retry: retry}
}

// StorageErr is why the disk transaction of restored readers is unfinished.
func (n *RunnerRecovery) StorageErr() error { return n.storageErr }

func shortConv(id string) string { return id[:min(len(id), 8)] }

// Adopt verifies the reserved generation and returns the streams to install.
func (n *RunnerRecovery) Adopt(ctx context.Context, store Store, snap sessionhost.Snapshot, resume, unpublished bool, version string, hosts []sessionhost.Host, spawner Spawner, locker Locker) (sessionhost.Report, []sessionhost.Attached, sessionhost.Snapshot, error) {
	report := sessionhost.Report{Update: snap.Update, Generation: snap.Generation, Outcome: sessionhost.OutcomeRefused}
	opts := []Option{WithInstance(version)}
	if verify := VerifyFaultHook(); verify != nil { // fault injection for drills and tests; nil unless the explicit env is set
		opts = append(opts, WithVerify(verify))
	}
	var attached []sessionhost.Attached
	c, err := New(store, hosts, spawner, locker, opts...)
	if err == nil {
		c.retry = n.retry
		if unpublished {
			if _, err = store.publishReserved(snap); err != nil && c.retry {
				c.reserved = &snap
				c.persistenceErr = err
				err = nil
			}
		}
	}
	if err == nil {
		if resume {
			report, attached, err = c.Resume(ctx, snap.Generation)
		} else {
			report, attached, err = c.TakeBack(ctx, snap.Generation)
			if err != nil && !errors.Is(err, ErrCommit) {
				report, attached, snap, err = n.salvageRunnerHandover(ctx, c, store, snap, report, err)
			}
		}
	}
	if c != nil && c.persistenceErr != nil {
		n.storageErr = c.persistenceErr
		report = refused(report, sessionhost.StageCommit, c.persistenceErr)
	}
	return report, attached, snap, err
}

// Retry the surviving entries without claiming or reclaiming names that
// failed verification. The startup sweep owns orphan cleanup.
func (n *RunnerRecovery) salvageRunnerHandover(ctx context.Context, c *Coordinator, store Store, snap sessionhost.Snapshot, report sessionhost.Report, cause error) (sessionhost.Report, []sessionhost.Attached, sessionhost.Snapshot, error) {
	n.adapter.Logf("runner handover: take back of generation %d failed: %v; keeping what can be kept", snap.Generation, cause)
	lost := map[sessionhost.ConvID]bool{}
	panes := map[sessionhost.ConvID]bool{} // herdr panes: herdr keeps them, so they are never released here
	for _, e := range append(slices.Clone(snap.Entries), snap.Companions...) {
		if e.HostImpl.Kind() == sessionhost.KindPTY {
			panes[e.Conv] = true
		}
	}
	// Verification does not confer ownership. In particular, a replacement
	// with the same name is neither a failed reader nor safe to release.
	for _, conv := range report.Missing {
		lost[conv] = true
	}
	for _, conv := range report.Unexpected {
		lost[conv] = true
	}
	// Only a take back that named what it could not account for is worth another try without those sessions; one that
	// failed otherwise (a digest or generation mismatch, a host that could not be listed) would fail the same way again.
	err := errors.New("nothing to leave out, so not tried again")
	if len(lost) > 0 {
		for conv := range lost {
			n.adapter.Logf("runner %s: its process is not the one generation %d names; it is not stopped, and has no reader unless this node already runs it", conv, snap.Generation)
		}
		// The second try takes back the headless sessions alone: a herdr pane needs nothing taken back, and one the first
		// try could not account for may still be listed by herdr, which would fail the second try the same way.
		drop := func(e sessionhost.Hosted) bool { return lost[e.Conv] || panes[e.Conv] }
		again := snap
		again.Entries = slices.DeleteFunc(slices.Clone(snap.Entries), drop)
		again.Companions = slices.DeleteFunc(slices.Clone(snap.Companions), drop)
		retry := c
		err = nil
		if len(panes) > 0 {
			retry, err = n.adapter.Again()
		}
		var written sessionhost.Snapshot
		if err == nil {
			retry.retry = true
			retry.reserved = nil
			written, err = store.Write(again)
			if err != nil {
				// Failed to publish the reduced set. The surviving readers
				// still belong to the pending generation.
				return report, nil, written, fmt.Errorf("%w: %w", ErrPublish, err)
			}
		}
		if err == nil {
			var retried sessionhost.Report
			var attached []sessionhost.Attached
			retried, attached, err = retry.TakeBack(ctx, written.Generation)
			if errors.Is(err, ErrCommit) {
				return report, nil, written, err
			}
			if err == nil {
				c.persistenceErr = retry.persistenceErr
				retried.Missing = append(retried.Missing, report.Missing...)
				retried.Unexpected = append(retried.Unexpected, report.Unexpected...)
				retried.Before = report.Before
				retried.Cause = cause.Error()
				return retried, attached, written, nil
			}
		}
	}
	return report, nil, snap, fmt.Errorf("%w; taking back the rest: %w", cause, err)
}

// Install hands verified streams to their adapters before clearing the
// installation marker. A finished child may still have its cache listener.
func (n *RunnerRecovery) Install(ctx context.Context, snap sessionhost.Snapshot, attached []sessionhost.Attached, report *sessionhost.Report, resume bool) map[string]bool {
	host := n.host
	accounted := map[string]bool{}
	held := map[sessionhost.ConvID]bool{}
	var lost []string
	for _, a := range attached {
		held[a.Entry.Conv] = true
		if a.Entry.HostImpl.Kind() == sessionhost.KindPTY { // a herdr pane: verified alive, and herdr keeps it; nothing to rebuild
			_ = a.Stream.Close()
			accounted[string(a.Entry.Conv)] = true
			continue
		}
		if n.adapter.Restore(ctx, host, a.Entry, a.Stream) {
			accounted[n.adapter.EntrySession(a.Entry)] = true
		} else {
			report.Reattached--
			report.Missing = append(report.Missing, a.Entry.Conv)
			lost = append(lost, shortConv(string(a.Entry.Conv)))
		}
	}
	if len(lost) > 0 {
		// The state machine reattached them, but this node could not rebuild them: the handover did not keep every
		// session, so the report must not say it did (Committed with Missing). Their conversations stay unadopted,
		// and node.update.confirm stays refused.
		report.Outcome = sessionhost.OutcomeRollbackFailed
		report.FailedStage = sessionhost.StageVerify
		if !resume {
			report.FailedStage = sessionhost.StageRollback // where a take back fails (handover.Coordinator.TakeBack)
		}
		cause := fmt.Sprintf("restore failed for %s", strings.Join(lost, ", "))
		if report.Cause != "" {
			cause = report.Cause + "; " + cause
		}
		report.Cause = cause
	}
	for _, e := range append(slices.Clone(snap.Entries), snap.Companions...) {
		if held[e.Conv] || slices.Contains(report.Missing, e.Conv) || e.HostImpl.Kind() == sessionhost.KindPTY {
			continue
		}
		accounted[n.adapter.EntrySession(e)] = true // finished with evidence
		if s, err := host.Attach(ctx, e.Ref(), e.Cursor()); err == nil {
			n.adapter.Restore(ctx, host, e, s)
			continue
		}
		n.adapter.Retire(string(e.Conv))
		if err := host.Release(ctx, e.Ref(), "finished"); err != nil {
			n.adapter.Logf("runner conv=%s: release a finished session: %v", shortConv(string(e.Conv)), err)
		}
	}
	return accounted
}
