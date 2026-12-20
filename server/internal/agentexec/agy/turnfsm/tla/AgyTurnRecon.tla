---- MODULE AgyTurnRecon ----
(* Clean-room model for Issue #35511 (PR2) / #32423.
   Antigravity cross-process turn lifecycle + disk queue + crash reconciliation.
   Frozen invariants I1..I5 in SPEC_FROZEN.md; anchors in REPORT.md.
   FIXED=TRUE ideal/PR2 semantics; FIXED=FALSE faithful Actual origin/main@88ab8851
   (stale bgSettledIndex survives steer -> settle skipped; non-eligible SendNow rejects).
   Bounded classes: 3 messages, queue cap 2, <=2 crashes. *)
EXTENDS Naturals, Sequences

CONSTANT FIXED

Msgs  == {1, 2, 3}
QMax  == 2
MaxCr == 2
NoM   == [i |-> 0, g |-> 0]
Mk(r) == [i |-> r, g |-> r]

VARIABLES
  queue,   (* 1 FIFO of queued message ids (durable persona-queue files) *)
  mstat,   (* 2 Msg -> new|q|f|d|c *)
  cur,     (* 3 active prompt message id; 0 = none *)
  round,   (* 4 monotonic admitted-input generation / fence *)
  disk,    (* 5 rec comp=.persona-turn-completion, steered=.persona-steered-inputs, stale *)
  bgmark,  (* 6 TS volatile bgSettledIndex marker; g=0 means none *)
  fg,      (* 7 idle|active|aligned|due|stuck|rejected *)
  bg,      (* 8 none|run|done background hold *)
  busy,    (* 9 Go/client working projection *)
  procs,   (* 10 [ts up|down|boot, go up|down|recon] *)
  applied, (* 11 last Go-applied completion generation; 0 none *)
  crashN   (* 12 bounded crash count *)

Init ==
  /\ queue = <<>> /\ mstat = [m \in Msgs |-> "new"]
  /\ cur = 0 /\ round = 0
  /\ disk = [comp |-> NoM, steered |-> {}, stale |-> FALSE]
  /\ bgmark = NoM /\ fg = "idle" /\ bg = "none" /\ busy = FALSE
  /\ procs = [ts |-> "up", go |-> "up"] /\ applied = 0 /\ crashN = 0

InQ(m) == \E i \in 1..Len(queue) : queue[i] = m
CurSt  == IF cur = 0 THEN "none" ELSE mstat[cur]
CGen   == disk.comp.g
BGen   == bgmark.g

CorrectGate == fg = "due" /\ (bgmark = NoM \/ BGen = round)
ActualGate  == fg = "due" /\ bgmark = NoM
Gate == IF FIXED THEN CorrectGate ELSE ActualGate

Enqueue(m) ==
  /\ m \in Msgs /\ mstat[m] = "new" /\ Len(queue) < QMax
  /\ queue' = Append(queue, m) /\ mstat' = [mstat EXCEPT ![m] = "q"]
  /\ UNCHANGED <<cur, round, disk, bgmark, fg, bg, busy, procs, applied, crashN>>

AdmitFresh ==
  /\ procs.ts = "up" /\ procs.go = "up" /\ cur = 0
  /\ queue # <<>> /\ fg = "idle"
  /\ LET h == Head(queue) IN
     /\ mstat[h] = "q"
     /\ queue' = Tail(queue) /\ mstat' = [mstat EXCEPT ![h] = "f"]
     /\ cur' = h /\ round' = round + 1 /\ fg' = "active" /\ busy' = TRUE
     /\ bgmark' = NoM
     /\ disk' = [disk EXCEPT !.steered = disk.steered \union {h}, !.stale = FALSE]
     /\ UNCHANGED <<bg, applied, crashN, procs>>

(* #35511 defect site: Actual advances round but leaves the prior bgmark. *)
Steer ==
  /\ procs.ts = "up" /\ queue # <<>> /\ cur # 0 /\ fg # "stuck"
  /\ mstat[Head(queue)] = "q"
  /\ LET h == Head(queue) IN
     /\ queue' = Tail(queue) /\ mstat' = [mstat EXCEPT ![h] = "f"]
     /\ cur' = h /\ round' = round + 1 /\ fg' = "active" /\ busy' = TRUE
     /\ disk' = [disk EXCEPT !.steered = disk.steered \union {h}]
     /\ bgmark' = IF FIXED THEN NoM ELSE bgmark
     /\ UNCHANGED <<bg, applied, crashN, procs>>

FgWork == /\ fg = "active" /\ fg' = "active"
  /\ UNCHANGED <<queue, mstat, cur, round, disk, bgmark, bg, busy, applied, crashN, procs>>

FgAlign == /\ fg = "active" /\ fg' = "aligned"
  /\ UNCHANGED <<queue, mstat, cur, round, disk, bgmark, bg, busy, applied, crashN, procs>>

QuietElapse == /\ fg = "aligned" /\ fg' = "due"
  /\ UNCHANGED <<queue, mstat, cur, round, disk, bgmark, bg, busy, applied, crashN, procs>>

(* TS durable completion write (B3). *)
TsSettle ==
  /\ Gate /\ fg' = "idle"
  /\ disk' = [disk EXCEPT !.comp = Mk(round), !.stale = FALSE]
  /\ bgmark' = IF bg = "run" THEN Mk(round) ELSE NoM
  /\ UNCHANGED <<queue, mstat, cur, round, bg, busy, applied, crashN, procs>>

(* Buggy poll skips completion -> permanent false-working. *)
SkipPoll ==
  /\ fg = "due" /\ ~Gate /\ fg' = "stuck" /\ busy' = TRUE
  /\ UNCHANGED <<queue, mstat, cur, round, disk, bgmark, bg, applied, crashN, procs>>

(* Go applies durable completion exactly once (B4), generation-aligned. *)
GoApply ==
  /\ procs.go = "up" /\ CGen > 0 /\ CGen = round /\ applied # CGen
  /\ cur # 0 /\ mstat[cur] = "f"
  /\ mstat' = [mstat EXCEPT ![cur] = "d"] /\ applied' = CGen /\ busy' = FALSE
  /\ cur' = IF bg = "run" THEN cur ELSE 0
  /\ UNCHANGED <<queue, round, disk, bgmark, fg, bg, crashN, procs>>

BgStart == /\ bg \in {"none", "done"} /\ bg' = "run"
  /\ UNCHANGED <<queue, mstat, cur, round, disk, bgmark, fg, busy, applied, crashN, procs>>

BgFinish == /\ bg = "run" /\ bg' = "done"
  /\ UNCHANGED <<queue, mstat, cur, round, disk, bgmark, fg, busy, applied, crashN, procs>>

(* Required Send-Now/Stop escape (#32423): cancel wait, keep queue, admit head. *)
SendNowDeliver ==
  /\ procs.ts = "up" /\ procs.go = "up" /\ cur # 0 /\ bg = "run" /\ queue # <<>>
  /\ LET h == Head(queue) IN /\ mstat[h] = "q"
     /\ queue' = Tail(queue) /\ mstat' = [mstat EXCEPT ![h] = "f"]
     /\ cur' = h /\ round' = round + 1 /\ fg' = "active" /\ busy' = TRUE
     /\ bg' = "none" /\ bgmark' = NoM
     /\ disk' = [disk EXCEPT !.steered = disk.steered \union {h}, !.stale = FALSE]
     /\ UNCHANGED <<applied, crashN, procs>>

(* Actual non-eligible Send-Now rejects "session is busy" instead of cancelling. *)
SendNowReject ==
  /\ FIXED = FALSE /\ procs.ts = "up" /\ cur # 0 /\ bg = "run" /\ queue # <<>>
  /\ fg' = "rejected" /\ busy' = TRUE
  /\ UNCHANGED <<queue, mstat, cur, round, disk, bgmark, bg, applied, crashN, procs>>

CrashTs ==
  /\ procs.ts = "up" /\ crashN < MaxCr
  /\ procs' = [procs EXCEPT !.ts = "down"] /\ crashN' = crashN + 1
  /\ fg' = "idle" /\ bgmark' = NoM /\ bg' = "none"
  /\ disk' = [disk EXCEPT !.stale = TRUE]
  /\ UNCHANGED <<queue, mstat, cur, round, busy, applied>>

RestartTs ==
  /\ procs.ts = "down" /\ procs' = [procs EXCEPT !.ts = "boot"]
  /\ UNCHANGED <<queue, mstat, cur, round, disk, bgmark, fg, bg, busy, applied, crashN>>

ReconcileTs ==
  /\ procs.ts = "boot" /\ procs' = [procs EXCEPT !.ts = "up"]
  /\ disk' = [disk EXCEPT !.stale = FALSE] /\ bgmark' = NoM
  /\ UNCHANGED <<queue, mstat, cur, round, fg, bg, busy, applied, crashN>>

CrashGo ==
  /\ procs.go = "up" /\ crashN < MaxCr
  /\ procs' = [procs EXCEPT !.go = "down"] /\ crashN' = crashN + 1
  /\ UNCHANGED <<queue, mstat, cur, round, disk, bgmark, fg, bg, busy, applied>>

RestartGo ==
  /\ procs.go = "down" /\ procs' = [procs EXCEPT !.go = "recon"]
  /\ UNCHANGED <<queue, mstat, cur, round, disk, bgmark, fg, bg, busy, applied, crashN>>

ReconcileGo ==
  /\ procs.go = "recon" /\ procs' = [procs EXCEPT !.go = "up"]
  /\ busy' = IF CGen = round /\ cur # 0 /\ mstat[cur] = "f" THEN FALSE ELSE busy
  /\ UNCHANGED <<queue, mstat, cur, round, disk, bgmark, fg, bg, applied, crashN>>

Redeliver(m) ==
  /\ m \in Msgs /\ mstat[m] # "new"
  /\ UNCHANGED <<queue, mstat, cur, round, disk, bgmark, fg, bg, busy, procs, applied, crashN>>

NormalNext ==
  \/ Enqueue(1) \/ Enqueue(2) \/ Enqueue(3)
  \/ AdmitFresh \/ Steer \/ FgWork \/ FgAlign \/ QuietElapse
  \/ TsSettle \/ SkipPoll \/ GoApply \/ BgStart \/ BgFinish
  \/ SendNowDeliver \/ SendNowReject
  \/ Redeliver(1) \/ Redeliver(2) \/ Redeliver(3)

FaultNext ==
  \/ CrashTs \/ RestartTs \/ ReconcileTs
  \/ CrashGo \/ RestartGo \/ ReconcileGo

Next == NormalNext \/ FaultNext

Vars == <<queue, mstat, cur, round, disk, bgmark, fg, bg, busy, procs, applied, crashN>>
NormalSpec == Init /\ [][NormalNext]_Vars
Spec == Init /\ [][Next]_Vars

QCons ==
  /\ \A m \in Msgs : (mstat[m] = "q") = InQ(m)
  /\ Len(queue) ≤ QMax
  /\ \A i,j \in 1..Len(queue) : i # j => queue[i] # queue[j]

I1Conserve  == QCons
I2NoStuck   == fg # "stuck"
I3Fence     == bgmark = NoM \/ BGen = round
I4NoReject  == fg # "rejected"
I5Align     == CGen ≤ round /\ applied ≤ round /\ ~(CurSt = "d" /\ fg = "active")
AllSafe     == I1Conserve /\ I2NoStuck /\ I3Fence /\ I4NoReject /\ I5Align

NeverDone        == \A m \in Msgs : mstat[m] # "d"
NeverSteerAfterBg == ~(round ≥ 2 /\ cur = 2 /\ bg = "run" /\ CGen = 1)
NeverCrashRecover == ~(crashN > 0 /\ procs.ts = "up" /\ procs.go = "up")
CancelEscReached  == round ≥ 2 /\ bg = "none" /\ fg = "active" /\ cur # 0 /\ mstat[cur] = "f"
NeverCancelEscape == ~CancelEscReached
====
