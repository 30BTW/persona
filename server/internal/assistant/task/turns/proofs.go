package turns

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/proto"
)

// proofEpochLocked is the proof generation and the current local connection time of machine; mu is held.
func (b *Ledger) proofEpochLocked(machine string) (uint64, time.Time) {
	conn := b.machineConnection(machine)
	gen := b.proofs.Gen(machine)
	return gen, conn
}

// ProofEpoch reads the proof generation and connection time of machine under the ledger lock.
func (b *Ledger) ProofEpoch(machine string) (uint64, time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.proofEpochLocked(machine)
}

// NoteProof records a closed/aborted row proof for the current generation and connection of a non-empty session.
func (b *Ledger) NoteProof(c proto.Session, conn time.Time, gen uint64, aborted bool, end string) {
	if c.MachineID == "" || c.SessionID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	curGen, curConn := b.proofEpochLocked(c.MachineID)
	if curGen == gen && curConn.Equal(conn) {
		b.proofs.NoteProof(c, conn, gen, aborted, end)
	}
}

// NoteOpen records an open-row proof after verifying the same generation and connection; now is read only after that
// verification succeeds.
func (b *Ledger) NoteOpen(c proto.Session, conn time.Time, gen uint64, now func() time.Time) {
	if c.MachineID == "" || c.SessionID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	curGen, curConn := b.proofEpochLocked(c.MachineID)
	if curGen == gen && curConn.Equal(conn) {
		b.proofs.NoteOpen(c, conn, gen, now())
	}
}

// RoundProofs builds the round proofs for agents on link, reading only rows fresh on their current connection, with the
// ledger's interrupted-turn proof as the last fallback, bound to the interruption it has a
// receipt for. It does not load the ledger; the caller has the link and fresh fact and holds no ledger lock.
func (b *Ledger) RoundProofs(id string, agents []proto.Session, link roundbind.RoundLink, fresh func(string) bool) roundbind.RoundProofs {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, hasTurn := b.doc.Turns[id]
	return roundbind.NewRoundProofs(agents, link, func(c proto.Session) (bool, bool, string) {
		if !fresh(c.MachineID) {
			return false, false, ""
		}
		gen, conn := b.proofEpochLocked(c.MachineID)
		clean, aborted, end := b.proofs.RowStatus(c, conn, gen)
		if !clean && !aborted {
			if ok, key := roundbind.LedgerInterruptedProof(hasTurn, e.State, Interrupted, e.Machine, e.Session, e.Key, e.Rev, e.Seen, c); ok {
				return false, true, key
			}
		}
		return clean, aborted, end
	}).WithInterruptedReceipt(e.State == Interrupted && e.Receipt, e.Machine, e.Session, e.Key, e.Covered)
}

// OpenCached reports whether the cached open-row proof for the generation/connection is valid at now.
func (b *Ledger) OpenCached(c proto.Session, conn time.Time, gen uint64, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.proofs.OpenCached(c, conn, gen, now)
}

// Invalidate drops the proof cache of a non-empty machine.
func (b *Ledger) Invalidate(machine string) {
	if machine == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.proofs.InvalidateMachine(machine)
}

// PeerDeferred reports whether a non-proven-stopped peer row still has a retry backoff recorded for its current look and
// connection. It reads only the ledger and local time, never the node.
func (b *Ledger) PeerDeferred(id string, c proto.Session) bool {
	b.mu.Lock()
	_, conn := b.proofEpochLocked(c.MachineID)
	r := b.retry[recoveryKey{Todo: id, Machine: c.MachineID, Session: c.SessionID}]
	match := r.look == LookOf(c) && r.conn.Equal(conn)
	at := r.at
	b.mu.Unlock()
	// The clock read follows the ledger read, after releasing L, as in the root implementation.
	return match && time.Now().Before(at)
}
