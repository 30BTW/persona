package assistantwire

import (
	"errors"
	"reflect"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// PurgeLedgerSetting is the durable ledger row shared by the manager and
// the offline backup restore operator.
const PurgeLedgerSetting = "memory.purge_ledger.v1"

var (
	ErrPurgeConflict = errors.New("purge request conflicts with its durable intent")
	ErrPurgeReadback = errors.New("memory purge readback incomplete")
)

// PurgeID identifies one owner-authorized deletion, including every retry.
type PurgeID string

// PolicyEpoch is the revision of the manager's memory-use policy.
type PolicyEpoch uint64

type PurgePhase string

const (
	PurgeAccepted      PurgePhase = "accepted"
	PurgeFenced        PurgePhase = "fenced"
	PurgeLocalDone     PurgePhase = "local_done"
	PurgeEnginePending PurgePhase = "engine_pending"
	PurgeComplete      PurgePhase = "complete"
	PurgeFailed        PurgePhase = "failed"
)

// PurgeTarget identifies the storage installation and dataset, independently
// of the current extension name, enable switch or process generation.
type PurgeTarget struct {
	Installation string `json:"installation_id"`
	Dataset      string `json:"dataset_id"`
}

// PurgeSelector describes the connector's archive ownership. Aliases come
// from the manager's registry, never from the public deletion request.
type PurgeSelector struct {
	Source         string         `json:"source"`
	ArchiveSources []string       `json:"archive_sources,omitempty"`
	IncludeInbox   bool           `json:"include_inbox,omitempty"`
	Artifact       *PurgeArtifact `json:"artifact,omitempty"`
}

// PurgeArtifact locates an owner-forgotten memory file. Its scope includes
// the original target's CWD hash, preventing deletion of another space.
type PurgeArtifact struct {
	ID      ProvenanceArtifactID `json:"id"`
	Machine string               `json:"machine_id"`
	Scope   string               `json:"scope"`
	Name    string               `json:"name"`
}

// PurgeTombstone is retained after completion. It contains identifiers and a
// revision, with no source content, model input, or provider error text.
type PurgeTombstone struct {
	ID       PurgeID       `json:"purge_id"`
	Selector PurgeSelector `json:"selector"`
	Epoch    PolicyEpoch   `json:"policy_epoch"`
}

// PurgeReceipt is the result of an installation's idempotent cleanup.
// Verified is set by the coordinator only after independent readback.
type PurgeReceipt struct {
	Target          PurgeTarget `json:"target"`
	ID              PurgeID     `json:"purge_id"`
	Epoch           PolicyEpoch `json:"policy_epoch"`
	Matched         int         `json:"matched"`
	Removed         int         `json:"removed"`
	Recomputed      int         `json:"recomputed"`
	Pending         int         `json:"pending"`
	Operation       string      `json:"operation_ref,omitempty"`
	ReleasedByOwner bool        `json:"released_by_owner,omitempty"`
	Verified        bool        `json:"verified"`
	Checkpoint      PolicyEpoch `json:"checkpoint,omitempty"`
	CompletedAt     time.Time   `json:"completed_at,omitempty"`
}

// PurgeReadback is a fresh inspection of the affected dataset after cleanup.
type PurgeReadback struct {
	Target     PurgeTarget `json:"target"`
	ID         PurgeID     `json:"purge_id"`
	Epoch      PolicyEpoch `json:"policy_epoch"`
	Checkpoint PolicyEpoch `json:"checkpoint"`
	Remaining  int         `json:"remaining"`
}

// PurgeIntent tracks the local and per-installation deletion obligations.
type PurgeIntent struct {
	Tombstone    PurgeTombstone     `json:"tombstone"`
	Phase        PurgePhase         `json:"phase"`
	ArchiveDone  bool               `json:"archive_done"`
	ArtifactDone bool               `json:"artifact_done,omitempty"`
	InboxDone    bool               `json:"inbox_done"`
	Archive      KBForgotten        `json:"archive_counts"`
	Inbox        int                `json:"inbox_count"`
	Receipts     []PurgeReceipt     `json:"receipts"`
	ArchiveScope *PurgeArchiveScope `json:"archive_scope,omitempty"`
}

// PurgeArchiveScope records the connector's exact chat identities before local deletion.
// An empty scope proves no chats matched. Older intents without a scope need reconciliation.
type PurgeArchiveScope struct {
	Chats []kbwire.RetainPurgeChat `json:"chats,omitempty"`
}

// PurgeLedger resides in the manager database. Installations are retained
// even if their contribution is disabled or their package is uninstalled.
type PurgeLedger struct {
	Epoch         PolicyEpoch             `json:"policy_epoch"`
	Installations []PurgeTarget           `json:"installations"`
	Intents       map[PurgeID]PurgeIntent `json:"intents"`
}

func (s PurgeSelector) Equal(other PurgeSelector) bool {
	return s.Source == other.Source && s.IncludeInbox == other.IncludeInbox &&
		slices.Equal(s.ArchiveSources, other.ArchiveSources) && reflect.DeepEqual(s.Artifact, other.Artifact)
}

// Require adds a pending receipt for each dataset that can hold copies of the deleted source. Node memory files are
// never sent to an extension, so forgetting one requires nothing from them.
func (i *PurgeIntent) Require(targets ...PurgeTarget) {
	if i.Tombstone.Selector.Artifact != nil {
		return
	}
	for _, target := range targets {
		i.Receipts = append(i.Receipts, PurgeReceipt{Target: target, ID: i.Tombstone.ID, Epoch: i.Tombstone.Epoch, Pending: 1})
	}
}

// Blocks reports whether target still has to prove this deletion. An empty target asks for any dataset. Earlier
// ledgers can hold receipts for a memory file, which never block.
func (i PurgeIntent) Blocks(target PurgeTarget) bool {
	return i.Tombstone.Selector.Artifact == nil && slices.ContainsFunc(i.Receipts, func(r PurgeReceipt) bool {
		return !r.Verified && !r.ReleasedByOwner && (target == PurgeTarget{} || r.Target == target)
	})
}

func (i PurgeIntent) LocalSettled() bool {
	if i.Tombstone.Selector.Artifact != nil {
		return i.ArtifactDone
	}
	return i.ArchiveDone && i.InboxDone
}

func (i PurgeIntent) Pending() bool {
	return !i.LocalSettled() || i.Blocks(PurgeTarget{})
}

// Advance projects the persisted obligations onto their lifecycle phase.
func (i *PurgeIntent) Advance() {
	if !i.LocalSettled() {
		i.Phase = PurgeFenced
	} else if !i.Pending() {
		i.Phase = PurgeComplete
	} else if i.Phase == PurgeComplete || i.Phase == PurgeEnginePending {
		// A newly discovered dataset must clear its tombstones too.
		i.Phase = PurgeEnginePending
	} else {
		i.Phase = PurgeLocalDone
	}
}

// RegisterTargets records a writer before dispatch. It could not have
// received an earlier deleted source through this installation.
func (l *PurgeLedger) RegisterTargets(targets []PurgeTarget) bool {
	changed := false
	for _, target := range targets {
		if target.Installation == "" || target.Dataset == "" || slices.Contains(l.Installations, target) {
			continue
		}
		l.Installations = append(l.Installations, target)
		changed = true
	}
	return changed
}

// MergePurgeRestore reconciles the ledger of a staged backup with the live
// ledger. This operation is pure, so restore can apply it without loading a
// manager or invoking providers. Rolled-back receipts must be earned again.
func MergePurgeRestore(saved, current PurgeLedger) (PurgeLedger, error) {
	if saved.Intents == nil {
		saved.Intents = make(map[PurgeID]PurgeIntent)
	}
	saved.Epoch = max(saved.Epoch, current.Epoch)
	saved.RegisterTargets(current.Installations)
	for id, live := range current.Intents {
		if old, ok := saved.Intents[id]; ok {
			if !old.Tombstone.Selector.Equal(live.Tombstone.Selector) || old.Tombstone.Epoch != live.Tombstone.Epoch {
				return PurgeLedger{}, ErrPurgeConflict
			}
			continue
		}
		t := live.Tombstone
		i := PurgeIntent{Tombstone: t, Phase: PurgeFenced, InboxDone: !t.Selector.IncludeInbox, ArchiveScope: live.ArchiveScope}
		i.Require(saved.Installations...)
		saved.Intents[id] = i
	}
	if len(saved.Intents) != 0 {
		saved.Epoch++
	}
	return saved, nil
}
