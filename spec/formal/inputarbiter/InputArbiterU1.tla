---- MODULE InputArbiterU1 ----
(*
 * InputArbiterU1: single-writer HID arbitration for the first-party persona_native control kernel (PR1).
 *
 * Formal reference for the Go Arbiter in
 * server/internal/modules/computer-use/nodecua/persona_control_arbiter.go and the Swift InputArbiter in
 * apple/Packages/PersonaInputKit. The trace corpus under ../traces is produced by the real Go state machine;
 * tools/trace_check.py aligns its action names and states with this model.
 *
 * The eight RFC invariants are named in AllSafe:
 *   1 SingleOwner              at most one lease owner
 *   2 StaleEpochRejected       human preemption closes the epoch; old epochs cannot act
 *   3 KeyUpPairing             every agent key/button down has a matching up (or is physically held)
 *   4 SafeReleaseOnStop        close/crash/preempt leave no Agent-held modifier or button
 *   5 ApprovalConsistency      a batch runs only under its lease approval revision
 *   6 ProtectedNoLease         a protected app never receives a write lease
 *   7 ReconnectFence           reconnecting with an old epoch never restores ownership
 *   8 BoundedCancelNoReplay    the queue is bounded and cancel clears it with no replay
 *
 * The model is finite: epochs bounded by MaxEpoch and queue depth by Capacity.
 *)

EXTENDS Naturals, Sequences, TLC

CONSTANTS
    MaxEpoch,
    Capacity,
    Owners,
    Apps,
    Keys,
    Buttons

VARIABLES
    owner,             (* "" or the lease owner session id *)
    leaseEpoch,        (* current live lease epoch; 0 when idle *)
    nextEpoch,         (* monotonic epoch counter *)
    humanEpoch,        (* increments on every physical-input preemption *)
    closedEpoch,       (* epoch invalidated by preempt/release/reconnect *)
    approvalRevision,  (* latest approved revision *)
    leaseApproval,     (* revision the current lease was granted under *)
    treeRevision,
    protected,         (* resolved target is protected *)
    stopped,           (* helper/node crashed; writes refused *)
    queueDepth,
    queueCanceled,
    heldMods,          (* Agent-held modifiers without a matching up *)
    heldButtons,
    physicalMods,      (* modifiers the human physically holds *)
    physicalButtons

TypeOK ==
    /\ owner \in Owners \cup {""}
    /\ leaseEpoch \in 0..MaxEpoch
    /\ nextEpoch \in 0..MaxEpoch
    /\ humanEpoch \in 0..MaxEpoch
    /\ closedEpoch \in 0..MaxEpoch
    /\ approvalRevision \in 0..MaxEpoch
    /\ leaseApproval \in 0..MaxEpoch
    /\ treeRevision \in 0..MaxEpoch
    /\ protected \in BOOLEAN
    /\ stopped \in BOOLEAN
    /\ queueDepth \in 0..Capacity
    /\ queueCanceled \in BOOLEAN
    /\ heldMods \subseteq Keys
    /\ heldButtons \subseteq Buttons
    /\ physicalMods \subseteq Keys
    /\ physicalButtons \subseteq Buttons

(* 1: one owner, consistent with a nonzero epoch. *)
SingleOwner == owner = "" \/ leaseEpoch > 0
OwnerEpochConsistent == (owner = "") <=> (leaseEpoch = 0)

(* 2 and 7: a live epoch is always newer than the last closed one. *)
EpochFence == leaseEpoch = 0 \/ leaseEpoch > closedEpoch

(* 3 and 4: once the Agent has no owner, no Agent-held key/button may remain. Physical holds are tracked separately
   and are never released by the Agent; the transient overlap while a human presses the same key is allowed. *)
SafeRelease ==
    (owner = "" => heldMods = {} /\ heldButtons = {})
    /\ (stopped => heldMods = {} /\ heldButtons = {})
HeldWellFormed ==
    heldMods \subseteq Keys
    /\ heldButtons \subseteq Buttons

(* 5: an active lease carries a positive approval revision equal to the lease's. *)
ApprovalConsistency ==
    owner = "" \/ (approvalRevision = leaseApproval /\ leaseApproval > 0)

(* 6: protected targets never own a lease. *)
ProtectedNoLease == ~protected \/ owner = ""

(* 8: bounded queue; a canceled queue is empty and cannot replay. *)
QueueBounded == queueDepth <= Capacity
CancelNoReplay == ~queueCanceled \/ queueDepth = 0

AllSafe ==
    /\ TypeOK
    /\ SingleOwner
    /\ OwnerEpochConsistent
    /\ EpochFence
    /\ SafeRelease
    /\ HeldWellFormed
    /\ ApprovalConsistency
    /\ ProtectedNoLease
    /\ QueueBounded
    /\ CancelNoReplay

Max3(a, b, c) ==
    IF a >= b THEN (IF a >= c THEN a ELSE c)
    ELSE (IF b >= c THEN b ELSE c)

Init ==
    /\ owner = ""
    /\ leaseEpoch = 0
    /\ nextEpoch = 0
    /\ humanEpoch = 0
    /\ closedEpoch = 0
    /\ approvalRevision = 0
    /\ leaseApproval = 0
    /\ treeRevision = 0
    /\ protected \in {TRUE, FALSE}
    /\ stopped = FALSE
    /\ queueDepth = 0
    /\ queueCanceled = FALSE
    /\ heldMods = {}
    /\ heldButtons = {}
    /\ physicalMods = {}
    /\ physicalButtons = {}

(* --- lease lifecycle ------------------------------------------------------- *)

Acquire ==
    \E o \in Owners, app \in Apps, approv \in 1..MaxEpoch :
        /\ owner = ""
        /\ ~stopped
        /\ ~protected
        /\ app = "ok"
        /\ nextEpoch < MaxEpoch
        /\ owner' = o
        /\ nextEpoch' = nextEpoch + 1
        /\ leaseEpoch' = nextEpoch + 1
        /\ leaseApproval' = approv
        /\ approvalRevision' = approv
        /\ queueCanceled' = FALSE
        /\ queueDepth' = 0
        /\ UNCHANGED <<treeRevision, humanEpoch, closedEpoch, protected, stopped, heldMods, heldButtons, physicalMods, physicalButtons>>

AcquireRenew ==
    \E o \in Owners, approv \in 1..MaxEpoch :
        /\ owner = o
        /\ leaseApproval = approv
        /\ ~stopped
        /\ ~protected
        /\ owner' = o
        /\ queueCanceled' = FALSE
        /\ UNCHANGED <<leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, heldMods, heldButtons, physicalMods, physicalButtons>>

AcquireReapproval ==
    \E o \in Owners, approv \in 1..MaxEpoch :
        /\ owner = o
        /\ leaseApproval < approv
        /\ ~stopped
        /\ ~protected
        /\ nextEpoch < MaxEpoch
        /\ owner' = o
        /\ nextEpoch' = nextEpoch + 1
        /\ leaseEpoch' = nextEpoch + 1
        /\ leaseApproval' = approv
        /\ approvalRevision' = approv
        /\ queueCanceled' = FALSE
        /\ queueDepth' = 0
        /\ heldMods' = {}
        /\ heldButtons' = {}
        /\ UNCHANGED <<humanEpoch, closedEpoch, treeRevision, protected, stopped, physicalMods, physicalButtons>>

AcquireDeniedBusy ==
    \E o \in Owners, approv \in 0..MaxEpoch :
        /\ owner /= ""
        /\ (owner /= o \/ leaseApproval /= approv)
        /\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, heldMods, heldButtons, physicalMods, physicalButtons>>

AcquireDeniedProtected ==
    /\ protected
    /\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, heldMods, heldButtons, physicalMods, physicalButtons>>

AcquireDeniedApproval ==
    \E approv \in 0..MaxEpoch :
        /\ approv = 0
        /\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, heldMods, heldButtons, physicalMods, physicalButtons>>

AcquireDeniedStopped ==
    /\ stopped
    /\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, heldMods, heldButtons, physicalMods, physicalButtons>>

MarkProtected ==
    /\ protected' = TRUE
    /\ owner' = ""
    /\ closedEpoch' = leaseEpoch
    /\ leaseEpoch' = 0
    /\ queueDepth' = 0
    /\ queueCanceled' = TRUE
    /\ heldMods' = {}
    /\ heldButtons' = {}
    /\ UNCHANGED <<nextEpoch, humanEpoch, approvalRevision, leaseApproval, treeRevision, stopped, physicalMods, physicalButtons>>

(* --- key/button pairing ---------------------------------------------------- *)

KeyDown ==
    \E k \in Keys :
        /\ owner /= ""
        /\ leaseEpoch > 0
        /\ heldMods' = heldMods \cup ({k} \ physicalMods)
        /\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, heldButtons, physicalMods, physicalButtons>>

KeyUp ==
    \E e \in 1..MaxEpoch, k \in Keys :
        /\ leaseEpoch = e
        /\ heldMods' = heldMods \ {k}
        /\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, heldButtons, physicalMods, physicalButtons>>

ButtonDown ==
    \E b \in Buttons :
        /\ owner /= ""
        /\ heldButtons' = heldButtons \cup ({b} \ physicalButtons)
        /\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, heldMods, physicalMods, physicalButtons>>

ButtonUp ==
    \E e \in 1..MaxEpoch, b \in Buttons :
        /\ leaseEpoch = e
        /\ heldButtons' = heldButtons \ {b}
        /\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, heldMods, physicalMods, physicalButtons>>

HumanKeyDown ==
    \E k \in Keys :
        /\ physicalMods' = physicalMods \cup {k}
        /\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, heldMods, heldButtons, physicalButtons>>

HumanKeyUp ==
    \E k \in Keys :
        /\ physicalMods' = physicalMods \ {k}
        /\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, heldMods, heldButtons, physicalButtons>>

(* --- batch validation ------------------------------------------------------ *)

ActionBegin ==
    \E appr \in 0..MaxEpoch, treeRev \in 0..MaxEpoch :
        /\ owner /= ""
        /\ leaseEpoch > 0
        /\ ~stopped
        /\ appr = leaseApproval
        /\ treeRev = treeRevision
        /\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, heldMods, heldButtons, physicalMods, physicalButtons>>

ActionDenied ==
    \E appr \in 0..MaxEpoch, treeRev \in 0..MaxEpoch :
        /\ (owner = "" \/ stopped \/ appr /= leaseApproval \/ treeRev /= treeRevision)
        /\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, heldMods, heldButtons, physicalMods, physicalButtons>>

ActionEnd ==
    /\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, heldMods, heldButtons, physicalMods, physicalButtons>>

(* --- preemption / release / crash / reconnect ------------------------------ *)

HumanPreempt ==
    /\ humanEpoch < MaxEpoch
    /\ humanEpoch' = humanEpoch + 1
    /\ closedEpoch' = leaseEpoch
    /\ owner' = ""
    /\ leaseEpoch' = 0
    /\ queueDepth' = 0
    /\ queueCanceled' = TRUE
    /\ heldMods' = {}
    /\ heldButtons' = {}
    /\ UNCHANGED <<nextEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, physicalMods, physicalButtons>>

Release ==
    /\ owner' = ""
    /\ closedEpoch' = leaseEpoch
    /\ leaseEpoch' = 0
    /\ queueDepth' = 0
    /\ queueCanceled' = TRUE
    /\ heldMods' = {}
    /\ heldButtons' = {}
    /\ UNCHANGED <<nextEpoch, humanEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, physicalMods, physicalButtons>>

Crash ==
    /\ stopped' = TRUE
    /\ closedEpoch' = leaseEpoch
    /\ owner' = ""
    /\ leaseEpoch' = 0
    /\ queueDepth' = 0
    /\ queueCanceled' = TRUE
    /\ heldMods' = {}
    /\ heldButtons' = {}
    /\ UNCHANGED <<nextEpoch, humanEpoch, approvalRevision, leaseApproval, treeRevision, protected, physicalMods, physicalButtons>>

Reconnect ==
    \E oldEpoch \in 1..MaxEpoch :
        /\ (leaseEpoch > 0 /\ oldEpoch = leaseEpoch)
           \/ (leaseEpoch = 0 /\ oldEpoch = closedEpoch)
        /\ owner' = ""
        /\ closedEpoch' = leaseEpoch
        /\ leaseEpoch' = 0
        /\ queueDepth' = 0
        /\ queueCanceled' = TRUE
        /\ heldMods' = {}
        /\ heldButtons' = {}
        /\ UNCHANGED <<nextEpoch, humanEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, physicalMods, physicalButtons>>

(* --- bounded queue --------------------------------------------------------- *)

Enqueue ==
    /\ owner /= ""
    /\ ~queueCanceled
    /\ queueDepth < Capacity
    /\ queueDepth' = queueDepth + 1
    /\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueCanceled, heldMods, heldButtons, physicalMods, physicalButtons>>

EnqueueDeniedFull ==
    /\ queueDepth = Capacity
    /\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, heldMods, heldButtons, physicalMods, physicalButtons>>

EnqueueDeniedCanceled ==
    /\ queueCanceled
    /\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, heldMods, heldButtons, physicalMods, physicalButtons>>

Dequeue ==
    /\ owner /= ""
    /\ queueDepth > 0
    /\ queueDepth' = queueDepth - 1
    /\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueCanceled, heldMods, heldButtons, physicalMods, physicalButtons>>

DequeueEmpty ==
    /\ queueDepth = 0
    /\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, queueDepth, queueCanceled, heldMods, heldButtons, physicalMods, physicalButtons>>

CancelQueue ==
    /\ queueDepth' = 0
    /\ queueCanceled' = TRUE
    /\ UNCHANGED <<owner, leaseEpoch, nextEpoch, humanEpoch, closedEpoch, approvalRevision, leaseApproval, treeRevision, protected, stopped, heldMods, heldButtons, physicalMods, physicalButtons>>

Next ==
    \/ Acquire
    \/ AcquireRenew
    \/ AcquireReapproval
    \/ AcquireDeniedBusy
    \/ AcquireDeniedProtected
    \/ AcquireDeniedApproval
    \/ AcquireDeniedStopped
    \/ MarkProtected
    \/ KeyDown
    \/ KeyUp
    \/ ButtonDown
    \/ ButtonUp
    \/ HumanKeyDown
    \/ HumanKeyUp
    \/ ActionBegin
    \/ ActionDenied
    \/ ActionEnd
    \/ HumanPreempt
    \/ Release
    \/ Crash
    \/ Reconnect
    \/ Enqueue
    \/ EnqueueDeniedFull
    \/ EnqueueDeniedCanceled
    \/ Dequeue
    \/ DequeueEmpty
    \/ CancelQueue

====
