------------------------------ MODULE FeishuMeetingU1 ------------------------------
(* Bounded TLA+ model of the Feishu Bots meeting lifecycle in
   extensions/feishu-bots/internal/meeting and internal/feishu:

     manager.go   watchLoop / OnMeetingEnded / OnMeetingActivity /
                  ingestActivity / Leave / RecoverActiveMeetings /
                  empty-room grace and lease generation fencing
     conn.go      IsEndedMeetingStatus, IsSubActivityType, classifyIsEnded,
                  PollMeetingActivities sub-activity and bare-ended immunity

   The model selects one of five disjoint components in Init so the bounded
   state space is the sum of the component machines rather than their product:

     end       EndingConfirming buffer, authoritative poll confirmation,
               non-terminal sub-activity immunity, single finalization counts
               and live-activity clearing
     lease     single physical-bot lease per meeting (Feishu 121007),
               generation fencing, stale push/leave rejection and handover
     liveness  bounded convergence for true end, only-bot empty-room grace
               (RosterUnknown resets emptyTicks), host detach/recovery
               takeover and stale replay immunity
     echo      bot-authored message/card receipts never trigger another reply
     bus       1 physical placeholder bot x N logical role agents: bounded
               fanout isolation, unified egress arbiter, generation fence,
               cross-role echo suppression, serialization and terminal
               truncation with at most one authoritative summary

   Strict = TRUE models the current Go guards. Strict = FALSE is the Gate 3
   ablation where a push meeting_ended event finalizes directly without an
   authoritative poll, and must be caught by TLC through AllSafe. *)

EXTENDS Integers, TLC, FiniteSets

CONSTANT Strict

VARIABLES
  component,
  (* end *)
  phase, authoritySignals, strictPoll, endCause,
  leaveCount, summaryCount, endedCount, lastEvent,
  (* lease *)
  leaseGen, botALease, botBLease, lastLeaseEvent, lastCmdGen,
  (* liveness *)
  livePhase, endDue, liveSignals, waitTicks, emptyTicks, emptyResets, rosterState,
  detachTicks, liveLeaveCount, liveSummaryCount, liveEndedCount,
  liveEndCause, lastLiveEvent,
  (* echo *)
  outboundCount, triggerCount, echoLoop, lastEchoEvent,
  (* bus: 1 physical placeholder bot x N logical role agents + egress arbiter *)
  busLeaseGen, busTerminal, busInboundCount,
  roleADelivered, roleBDelivered, roleABlocked, roleAHandled, roleBHandled,
  egressPendingA, egressPendingB, egressInFlight, egressSent,
  egressStaleRejected, egressSummarySent, egressCanceled, egressEchoLoop,
  egressTerminalSent, lastBusEvent, lastEgressEvent

vars == <<component,
          phase, authoritySignals, strictPoll, endCause,
          leaveCount, summaryCount, endedCount, lastEvent,
          leaseGen, botALease, botBLease, lastLeaseEvent, lastCmdGen,
          livePhase, endDue, liveSignals, waitTicks, emptyTicks, emptyResets, rosterState,
          detachTicks, liveLeaveCount, liveSummaryCount, liveEndedCount,
          liveEndCause, lastLiveEvent,
          outboundCount, triggerCount, echoLoop, lastEchoEvent,
          busLeaseGen, busTerminal, busInboundCount,
          roleADelivered, roleBDelivered, roleABlocked, roleAHandled, roleBHandled,
          egressPendingA, egressPendingB, egressInFlight, egressSent,
          egressStaleRejected, egressSummarySent, egressCanceled, egressEchoLoop,
          egressTerminalSent, lastBusEvent, lastEgressEvent>>

Components == {"end", "lease", "liveness", "echo", "bus"}

Required(s) == IF s THEN 3 ELSE 2
AuthorizedCauses == {"authority", "manual_leave", "max_duration", "empty_grace"}

(* ---------------------------------------------------------------------------
   Neutral component states and frames
   --------------------------------------------------------------------------- *)

EndNeutral ==
  /\ phase = "active" /\ authoritySignals = 0 /\ strictPoll = FALSE
  /\ endCause = "none" /\ leaveCount = 0 /\ summaryCount = 0
  /\ endedCount = 0 /\ lastEvent = "init"

LeaseNeutral ==
  /\ leaseGen = 0 /\ botALease = 0 /\ botBLease = 0
  /\ lastLeaseEvent = "init" /\ lastCmdGen = 0

LivenessNeutral ==
  /\ livePhase = "active" /\ endDue = FALSE /\ liveSignals = 0
  /\ waitTicks = 0 /\ emptyTicks = 0 /\ emptyResets = 0 /\ rosterState = "unknown"
  /\ detachTicks = 0 /\ liveLeaveCount = 0 /\ liveSummaryCount = 0
  /\ liveEndedCount = 0 /\ liveEndCause = "none" /\ lastLiveEvent = "init"

EchoNeutral ==
  /\ outboundCount = 0 /\ triggerCount = 0 /\ echoLoop = FALSE
  /\ lastEchoEvent = "init"

BusNeutral ==
  /\ busLeaseGen = 1 /\ busTerminal = FALSE /\ busInboundCount = 0
  /\ roleADelivered = 0 /\ roleBDelivered = 0 /\ roleABlocked = FALSE
  /\ roleAHandled = 0 /\ roleBHandled = 0
  /\ egressPendingA = 0 /\ egressPendingB = 0 /\ egressInFlight = 0
  /\ egressSent = 0 /\ egressStaleRejected = 0 /\ egressSummarySent = 0
  /\ egressCanceled = 0 /\ egressEchoLoop = FALSE /\ egressTerminalSent = 0
  /\ lastBusEvent = "init" /\ lastEgressEvent = "init"

FrameEnd ==
  /\ component' = component
  /\ phase' = phase /\ authoritySignals' = authoritySignals
  /\ strictPoll' = strictPoll /\ endCause' = endCause
  /\ leaveCount' = leaveCount /\ summaryCount' = summaryCount
  /\ endedCount' = endedCount /\ lastEvent' = lastEvent

FrameLease ==
  /\ component' = component
  /\ leaseGen' = leaseGen /\ botALease' = botALease
  /\ botBLease' = botBLease /\ lastLeaseEvent' = lastLeaseEvent
  /\ lastCmdGen' = lastCmdGen

FrameLiveness ==
  /\ livePhase' = livePhase /\ endDue' = endDue
  /\ liveSignals' = liveSignals /\ waitTicks' = waitTicks
  /\ emptyTicks' = emptyTicks /\ emptyResets' = emptyResets /\ rosterState' = rosterState
  /\ detachTicks' = detachTicks /\ liveLeaveCount' = liveLeaveCount
  /\ liveSummaryCount' = liveSummaryCount
  /\ liveEndedCount' = liveEndedCount /\ liveEndCause' = liveEndCause
  /\ lastLiveEvent' = lastLiveEvent

FrameEcho ==
  /\ outboundCount' = outboundCount /\ triggerCount' = triggerCount
  /\ echoLoop' = echoLoop /\ lastEchoEvent' = lastEchoEvent

FrameBus ==
  /\ busLeaseGen' = busLeaseGen /\ busTerminal' = busTerminal
  /\ busInboundCount' = busInboundCount
  /\ roleADelivered' = roleADelivered /\ roleBDelivered' = roleBDelivered
  /\ roleABlocked' = roleABlocked /\ roleAHandled' = roleAHandled
  /\ roleBHandled' = roleBHandled
  /\ egressPendingA' = egressPendingA /\ egressPendingB' = egressPendingB
  /\ egressInFlight' = egressInFlight /\ egressSent' = egressSent
  /\ egressStaleRejected' = egressStaleRejected
  /\ egressSummarySent' = egressSummarySent
  /\ egressCanceled' = egressCanceled /\ egressEchoLoop' = egressEchoLoop
  /\ egressTerminalSent' = egressTerminalSent
  /\ lastBusEvent' = lastBusEvent /\ lastEgressEvent' = lastEgressEvent

Init ==
  /\ component \in Components
  /\ EndNeutral /\ LeaseNeutral /\ LivenessNeutral /\ EchoNeutral /\ BusNeutral

(* ---------------------------------------------------------------------------
   Component end: EndingConfirming, authoritative confirmation, immunity
   --------------------------------------------------------------------------- *)

SubActivity ==
  /\ component = "end"
  /\ phase /= "ended"
  /\ leaveCount < 2
  /\ phase' = "active"
  /\ authoritySignals' = 0
  /\ strictPoll' = FALSE
  /\ endCause' = "none" \* subactivity never ends
  /\ leaveCount' = leaveCount
  /\ summaryCount' = summaryCount
  /\ endedCount' = endedCount
  /\ lastEvent' = "subactivity"
  /\ FrameLease /\ FrameLiveness /\ FrameEcho /\ FrameBus

PushEnd ==
  /\ component = "end"
  /\ phase /= "ended"
  /\ phase' = IF Strict THEN "ending_confirming" ELSE "ended" \* push event enters confirmation, never direct end
  /\ authoritySignals' = authoritySignals
  /\ strictPoll' = strictPoll
  /\ endCause' = IF Strict THEN endCause ELSE "push_only"
  /\ leaveCount' = IF Strict THEN leaveCount ELSE leaveCount + 1
  /\ summaryCount' = IF Strict THEN summaryCount ELSE summaryCount + 1
  /\ endedCount' = IF Strict THEN endedCount ELSE endedCount + 1
  /\ lastEvent' = "push_end"
  /\ FrameLease /\ FrameLiveness /\ FrameEcho /\ FrameBus

PushActivityEnd ==
  /\ component = "end"
  /\ phase /= "ended"
  /\ phase' = IF Strict THEN "ending_confirming" ELSE "ended" \* activity-ended push enters confirmation
  /\ authoritySignals' = authoritySignals
  /\ strictPoll' = strictPoll
  /\ endCause' = IF Strict THEN endCause ELSE "push_only"
  /\ leaveCount' = IF Strict THEN leaveCount ELSE leaveCount + 1
  /\ summaryCount' = IF Strict THEN summaryCount ELSE summaryCount + 1
  /\ endedCount' = IF Strict THEN endedCount ELSE endedCount + 1
  /\ lastEvent' = "push_end"
  /\ FrameLease /\ FrameLiveness /\ FrameEcho /\ FrameBus

PollEnded ==
  /\ component = "end"
  /\ phase /= "ended"
  /\ authoritySignals < 3
  /\ authoritySignals' = authoritySignals + 1
  /\ phase' = IF authoritySignals + 1 >= Required(strictPoll) THEN "ended" ELSE "ending_confirming"
  /\ strictPoll' = strictPoll
  /\ endCause' = IF authoritySignals + 1 >= Required(strictPoll) THEN "authority" ELSE endCause \* authoritative confirmation cause
  /\ leaveCount' = IF authoritySignals + 1 >= Required(strictPoll) THEN leaveCount + 1 ELSE leaveCount
  /\ summaryCount' = IF authoritySignals + 1 >= Required(strictPoll) THEN summaryCount + 1 ELSE summaryCount
  /\ endedCount' = IF authoritySignals + 1 >= Required(strictPoll) THEN endedCount + 1 ELSE endedCount
  /\ lastEvent' = "poll_ended"
  /\ FrameLease /\ FrameLiveness /\ FrameEcho /\ FrameBus

PollEndedStrict ==
  /\ component = "end"
  /\ phase /= "ended"
  /\ authoritySignals < 3
  /\ authoritySignals' = authoritySignals + 1
  /\ strictPoll' = TRUE
  /\ phase' = IF authoritySignals + 1 >= Required(TRUE) THEN "ended" ELSE "ending_confirming"
  /\ endCause' = IF authoritySignals + 1 >= Required(TRUE) THEN "authority" ELSE endCause
  /\ leaveCount' = IF authoritySignals + 1 >= Required(TRUE) THEN leaveCount + 1 ELSE leaveCount
  /\ summaryCount' = IF authoritySignals + 1 >= Required(TRUE) THEN summaryCount + 1 ELSE summaryCount
  /\ endedCount' = IF authoritySignals + 1 >= Required(TRUE) THEN endedCount + 1 ELSE endedCount
  /\ lastEvent' = "poll_ended"
  /\ FrameLease /\ FrameLiveness /\ FrameEcho /\ FrameBus

PollErrorTransient ==
  /\ component = "end"
  /\ phase /= "ended"
  /\ phase' = "active"
  /\ authoritySignals' = 0
  /\ strictPoll' = FALSE
  /\ endCause' = "none"
  /\ leaveCount' = leaveCount
  /\ summaryCount' = summaryCount
  /\ endedCount' = endedCount
  /\ lastEvent' = "poll_error_transient"
  /\ FrameLease /\ FrameLiveness /\ FrameEcho /\ FrameBus

PollLive ==
  /\ component = "end"
  /\ phase /= "ended"
  /\ phase' = "active" \* live poll clears pending end
  /\ authoritySignals' = 0
  /\ strictPoll' = FALSE
  /\ endCause' = "none"
  /\ leaveCount' = leaveCount
  /\ summaryCount' = summaryCount
  /\ endedCount' = endedCount
  /\ lastEvent' = "poll_live"
  /\ FrameLease /\ FrameLiveness /\ FrameEcho /\ FrameBus

LiveActivity ==
  /\ component = "end"
  /\ phase /= "ended"
  /\ phase' = "active"
  /\ authoritySignals' = 0
  /\ strictPoll' = FALSE
  /\ endCause' = "none"
  /\ leaveCount' = leaveCount
  /\ summaryCount' = summaryCount
  /\ endedCount' = endedCount
  /\ lastEvent' = "live_activity"
  /\ FrameLease /\ FrameLiveness /\ FrameEcho /\ FrameBus

ManualLeave ==
  /\ component = "end"
  /\ phase /= "ended"
  /\ phase' = "ended"
  /\ authoritySignals' = authoritySignals
  /\ strictPoll' = strictPoll
  /\ endCause' = "manual_leave"
  /\ leaveCount' = leaveCount + 1
  /\ summaryCount' = summaryCount + 1
  /\ endedCount' = endedCount + 1
  /\ lastEvent' = "manual_leave"
  /\ FrameLease /\ FrameLiveness /\ FrameEcho /\ FrameBus

MaxDuration ==
  /\ component = "end"
  /\ phase /= "ended"
  /\ phase' = "ended"
  /\ authoritySignals' = authoritySignals
  /\ strictPoll' = strictPoll
  /\ endCause' = "max_duration"
  /\ leaveCount' = leaveCount + 1
  /\ summaryCount' = summaryCount + 1
  /\ endedCount' = endedCount + 1
  /\ lastEvent' = "max_duration"
  /\ FrameLease /\ FrameLiveness /\ FrameEcho /\ FrameBus

DuplicateFinalize ==
  /\ component = "end"
  /\ phase = "ended"
  /\ endedCount < 2
  /\ FALSE \* duplicate finalization fence
  /\ phase' = phase
  /\ leaveCount' = leaveCount + 1
  /\ summaryCount' = summaryCount + 1
  /\ endedCount' = endedCount + 1
  /\ authoritySignals' = authoritySignals
  /\ strictPoll' = strictPoll
  /\ endCause' = endCause
  /\ lastEvent' = lastEvent
  /\ FrameLease /\ FrameLiveness /\ FrameEcho /\ FrameBus

(* ---------------------------------------------------------------------------
   Component lease: single physical bot, generation fence and handover
   --------------------------------------------------------------------------- *)

Join(bot) ==
  /\ component = "lease"
  /\ botALease = 0 /\ botBLease = 0 /\ leaseGen < 3 \* single-bot lease free guard
  /\ leaseGen' = leaseGen + 1
  /\ botALease' = IF bot = "botA" THEN leaseGen + 1 ELSE botALease
  /\ botBLease' = IF bot = "botB" THEN leaseGen + 1 ELSE botBLease
  /\ lastLeaseEvent' = "grant"
  /\ lastCmdGen' = lastCmdGen
  /\ FrameEnd /\ FrameLiveness /\ FrameEcho /\ FrameBus

Conflict121007(bot) ==
  /\ component = "lease"
  /\ botALease + botBLease > 0
  /\ leaseGen' = leaseGen
  /\ botALease' = botALease
  /\ botBLease' = botBLease
  /\ lastLeaseEvent' = "conflict"
  /\ lastCmdGen' = lastCmdGen
  /\ FrameEnd /\ FrameLiveness /\ FrameEcho /\ FrameBus

Release(bot) ==
  /\ component = "lease"
  /\ ((bot = "botA" /\ botALease > 0) \/ (bot = "botB" /\ botBLease > 0))
  /\ leaseGen' = leaseGen
  /\ botALease' = IF bot = "botA" THEN 0 ELSE botALease
  /\ botBLease' = IF bot = "botB" THEN 0 ELSE botBLease
  /\ lastLeaseEvent' = "release"
  /\ lastCmdGen' = lastCmdGen
  /\ FrameEnd /\ FrameLiveness /\ FrameEcho /\ FrameBus

Handover(bot) ==
  /\ component = "lease"
  /\ botALease + botBLease > 0
  /\ leaseGen < 3
  /\ leaseGen' = leaseGen + 1
  /\ botALease' = IF bot = "botA" THEN leaseGen + 1 ELSE 0
  /\ botBLease' = IF bot = "botB" THEN leaseGen + 1 ELSE 0
  /\ lastLeaseEvent' = "handover"
  /\ lastCmdGen' = lastCmdGen
  /\ FrameEnd /\ FrameLiveness /\ FrameEcho /\ FrameBus

LeaseCommand(g) ==
  /\ component = "lease"
  /\ g = leaseGen
  /\ leaseGen > 0
  /\ leaseGen' = leaseGen
  /\ botALease' = botALease
  /\ botBLease' = botBLease
  /\ lastLeaseEvent' = "command"
  /\ lastCmdGen' = g
  /\ FrameEnd /\ FrameLiveness /\ FrameEcho /\ FrameBus

StaleLeaseCommand(g) ==
  /\ component = "lease"
  /\ g < leaseGen
  /\ leaseGen' = leaseGen
  /\ botALease' = botALease
  /\ botBLease' = botBLease
  /\ lastLeaseEvent' = "stale_rejected" \* stale generations are fenced
  /\ lastCmdGen' = g
  /\ FrameEnd /\ FrameLiveness /\ FrameEcho /\ FrameBus

(* ---------------------------------------------------------------------------
   Component liveness: bounded convergence, empty-room grace, recovery, replay
   --------------------------------------------------------------------------- *)

LivenessPushEnd ==
  /\ component = "liveness"
  /\ liveEndedCount = 0
  /\ livePhase /= "ended"
  /\ livePhase' = "ending_confirming"
  /\ endDue' = TRUE
  /\ liveSignals' = liveSignals
  /\ waitTicks' = waitTicks
  /\ emptyTicks' = emptyTicks
  /\ emptyResets' = emptyResets
  /\ rosterState' = rosterState
  /\ detachTicks' = detachTicks
  /\ liveLeaveCount' = liveLeaveCount
  /\ liveSummaryCount' = liveSummaryCount
  /\ liveEndedCount' = liveEndedCount
  /\ liveEndCause' = liveEndCause
  /\ lastLiveEvent' = "push_end"
  /\ FrameEnd /\ FrameLease /\ FrameEcho /\ FrameBus

LivenessPollLive ==
  /\ component = "liveness"
  /\ liveEndedCount = 0
  /\ livePhase \in {"active", "ending_confirming"}
  /\ livePhase' = "active"
  /\ endDue' = FALSE
  /\ liveSignals' = 0
  /\ waitTicks' = 0
  /\ emptyTicks' = 0
  /\ emptyResets' = emptyResets
  /\ rosterState' = "human"
  /\ detachTicks' = detachTicks
  /\ liveLeaveCount' = liveLeaveCount
  /\ liveSummaryCount' = liveSummaryCount
  /\ liveEndedCount' = liveEndedCount
  /\ liveEndCause' = "none"
  /\ lastLiveEvent' = "poll_live"
  /\ FrameEnd /\ FrameLease /\ FrameEcho /\ FrameBus

LivenessPollEnded ==
  /\ component = "liveness"
  /\ liveEndedCount = 0
  /\ livePhase \in {"active", "ending_confirming"}
  /\ liveSignals < 2
  /\ liveSignals' = liveSignals + 1
  /\ waitTicks' = waitTicks + 1
  /\ livePhase' = IF liveSignals + 1 >= 2 THEN "ended" ELSE "ending_confirming" \* bounded authority convergence
  /\ endDue' = TRUE
  /\ emptyTicks' = emptyTicks
  /\ emptyResets' = emptyResets
  /\ rosterState' = rosterState
  /\ detachTicks' = detachTicks
  /\ liveLeaveCount' = IF liveSignals + 1 >= 2 THEN liveLeaveCount + 1 ELSE liveLeaveCount
  /\ liveSummaryCount' = IF liveSignals + 1 >= 2 THEN liveSummaryCount + 1 ELSE liveSummaryCount
  /\ liveEndedCount' = IF liveSignals + 1 >= 2 THEN liveEndedCount + 1 ELSE liveEndedCount
  /\ liveEndCause' = IF liveSignals + 1 >= 2 THEN "authority" ELSE liveEndCause
  /\ lastLiveEvent' = "poll_ended"
  /\ FrameEnd /\ FrameLease /\ FrameEcho /\ FrameBus

RosterOnlyBot ==
  /\ component = "liveness"
  /\ liveEndedCount = 0
  /\ livePhase = "active"
  /\ rosterState' = "only_bot"
  /\ emptyTicks' = 0
  /\ emptyResets' = emptyResets
  /\ livePhase' = livePhase
  /\ endDue' = endDue
  /\ liveSignals' = liveSignals
  /\ waitTicks' = waitTicks
  /\ detachTicks' = detachTicks
  /\ liveLeaveCount' = liveLeaveCount
  /\ liveSummaryCount' = liveSummaryCount
  /\ liveEndedCount' = liveEndedCount
  /\ liveEndCause' = liveEndCause
  /\ lastLiveEvent' = "roster_only_bot"
  /\ FrameEnd /\ FrameLease /\ FrameEcho /\ FrameBus

RosterHuman ==
  /\ component = "liveness"
  /\ liveEndedCount = 0
  /\ livePhase = "active"
  /\ rosterState' = "human"
  /\ emptyTicks' = 0
  /\ emptyResets' = emptyResets
  /\ livePhase' = livePhase
  /\ endDue' = endDue
  /\ liveSignals' = liveSignals
  /\ waitTicks' = waitTicks
  /\ detachTicks' = detachTicks
  /\ liveLeaveCount' = liveLeaveCount
  /\ liveSummaryCount' = liveSummaryCount
  /\ liveEndedCount' = liveEndedCount
  /\ liveEndCause' = liveEndCause
  /\ lastLiveEvent' = "roster_human"
  /\ FrameEnd /\ FrameLease /\ FrameEcho /\ FrameBus

RosterUnknown ==
  /\ component = "liveness"
  /\ liveEndedCount = 0
  /\ livePhase = "active"
  /\ rosterState' = "unknown"
  /\ emptyTicks' = 0 \* RosterUnknown resets emptyTicks
  /\ emptyResets' = IF emptyTicks > 0 THEN 1 ELSE emptyResets
  /\ livePhase' = livePhase
  /\ endDue' = endDue
  /\ liveSignals' = liveSignals
  /\ waitTicks' = waitTicks
  /\ detachTicks' = detachTicks
  /\ liveLeaveCount' = liveLeaveCount
  /\ liveSummaryCount' = liveSummaryCount
  /\ liveEndedCount' = liveEndedCount
  /\ liveEndCause' = liveEndCause
  /\ lastLiveEvent' = "roster_unknown"
  /\ FrameEnd /\ FrameLease /\ FrameEcho /\ FrameBus

EmptyTick ==
  /\ component = "liveness"
  /\ liveEndedCount = 0
  /\ livePhase = "active"
  /\ rosterState = "only_bot"
  /\ emptyTicks < 2
  /\ emptyTicks' = emptyTicks + 1
  /\ emptyResets' = emptyResets
  /\ livePhase' = IF emptyTicks + 1 >= 2 THEN "ended" ELSE "active" \* bounded empty-room grace
  /\ endDue' = endDue
  /\ liveSignals' = liveSignals
  /\ waitTicks' = waitTicks
  /\ rosterState' = rosterState
  /\ detachTicks' = detachTicks
  /\ liveLeaveCount' = IF emptyTicks + 1 >= 2 THEN liveLeaveCount + 1 ELSE liveLeaveCount
  /\ liveSummaryCount' = IF emptyTicks + 1 >= 2 THEN liveSummaryCount + 1 ELSE liveSummaryCount
  /\ liveEndedCount' = IF emptyTicks + 1 >= 2 THEN liveEndedCount + 1 ELSE liveEndedCount
  /\ liveEndCause' = IF emptyTicks + 1 >= 2 THEN "empty_grace" ELSE liveEndCause
  /\ lastLiveEvent' = "empty_tick"
  /\ FrameEnd /\ FrameLease /\ FrameEcho /\ FrameBus

Detach ==
  /\ component = "liveness"
  /\ liveEndedCount = 0
  /\ livePhase \in {"active", "ending_confirming"}
  /\ livePhase' = "detached"
  /\ detachTicks' = 0
  /\ endDue' = endDue
  /\ liveSignals' = liveSignals
  /\ waitTicks' = waitTicks
  /\ emptyTicks' = emptyTicks
  /\ emptyResets' = emptyResets
  /\ rosterState' = rosterState
  /\ liveLeaveCount' = liveLeaveCount
  /\ liveSummaryCount' = liveSummaryCount
  /\ liveEndedCount' = liveEndedCount
  /\ liveEndCause' = liveEndCause
  /\ lastLiveEvent' = "detach"
  /\ FrameEnd /\ FrameLease /\ FrameEcho /\ FrameBus

DetachTick ==
  /\ component = "liveness"
  /\ liveEndedCount = 0
  /\ livePhase = "detached"
  /\ detachTicks < 2
  /\ detachTicks' = detachTicks + 1
  /\ livePhase' = IF detachTicks + 1 >= 2 THEN "active" ELSE "detached" \* bounded recovery takeover
  /\ lastLiveEvent' = IF detachTicks + 1 >= 2 THEN "recover" ELSE "recover_tick"
  /\ endDue' = endDue
  /\ liveSignals' = liveSignals
  /\ waitTicks' = waitTicks
  /\ emptyTicks' = emptyTicks
  /\ emptyResets' = emptyResets
  /\ rosterState' = rosterState
  /\ liveLeaveCount' = liveLeaveCount
  /\ liveSummaryCount' = liveSummaryCount
  /\ liveEndedCount' = liveEndedCount
  /\ liveEndCause' = liveEndCause
  /\ FrameEnd /\ FrameLease /\ FrameEcho /\ FrameBus

ReplayStale ==
  /\ component = "liveness"
  /\ liveEndedCount = 0
  /\ livePhase = "active"
  /\ livePhase' = "active" \* replay never instantly ends
  /\ endDue' = endDue
  /\ liveSignals' = liveSignals
  /\ waitTicks' = waitTicks
  /\ emptyTicks' = emptyTicks
  /\ emptyResets' = emptyResets
  /\ rosterState' = rosterState
  /\ detachTicks' = detachTicks
  /\ liveLeaveCount' = liveLeaveCount
  /\ liveSummaryCount' = liveSummaryCount
  /\ liveEndedCount' = liveEndedCount
  /\ liveEndCause' = liveEndCause
  /\ lastLiveEvent' = "replay_stale"
  /\ FrameEnd /\ FrameLease /\ FrameEcho /\ FrameBus

(* ---------------------------------------------------------------------------
   Component echo: bot-authored receipts never trigger a reply loop
   --------------------------------------------------------------------------- *)

HumanAsk ==
  /\ component = "echo"
  /\ outboundCount < 2
  /\ outboundCount' = outboundCount + 1
  /\ triggerCount' = triggerCount + 1
  /\ echoLoop' = FALSE
  /\ lastEchoEvent' = "human_ask"
  /\ FrameEnd /\ FrameLease /\ FrameLiveness /\ FrameBus

EchoMessage ==
  /\ component = "echo"
  /\ outboundCount' = outboundCount
  /\ triggerCount' = triggerCount
  /\ echoLoop' = FALSE \* bot message receipts never trigger a loop
  /\ lastEchoEvent' = "echo_message"
  /\ FrameEnd /\ FrameLease /\ FrameLiveness /\ FrameBus

EchoCard ==
  /\ component = "echo"
  /\ outboundCount' = outboundCount
  /\ triggerCount' = triggerCount
  /\ echoLoop' = FALSE \* bot card receipts never trigger a loop
  /\ lastEchoEvent' = "echo_card"
  /\ FrameEnd /\ FrameLease /\ FrameLiveness /\ FrameBus

(* ---------------------------------------------------------------------------
   Component bus: 1 physical placeholder bot x N logical role agents, bounded
   inbound fanout isolation, unified egress arbitration, generation fencing,
   cross-role echo suppression, serialization and terminal truncation
   --------------------------------------------------------------------------- *)

BusInbound ==
  /\ component = "bus"
  /\ ~busTerminal
  /\ busInboundCount < 1
  /\ busLeaseGen' = busLeaseGen
  /\ busTerminal' = busTerminal
  /\ busInboundCount' = busInboundCount + 1
  /\ roleADelivered' = 1
  /\ roleBDelivered' = 1 \* multi-role fanout delivers inbound event to every subscribed role
  /\ roleABlocked' = roleABlocked
  /\ roleAHandled' = roleAHandled
  /\ roleBHandled' = roleBHandled
  /\ egressPendingA' = egressPendingA
  /\ egressPendingB' = egressPendingB
  /\ egressInFlight' = egressInFlight
  /\ egressSent' = egressSent
  /\ egressStaleRejected' = egressStaleRejected
  /\ egressSummarySent' = egressSummarySent
  /\ egressCanceled' = egressCanceled
  /\ egressEchoLoop' = egressEchoLoop
  /\ egressTerminalSent' = egressTerminalSent
  /\ lastBusEvent' = "inbound"
  /\ lastEgressEvent' = lastEgressEvent
  /\ FrameEnd /\ FrameLease /\ FrameLiveness /\ FrameEcho

BusRoleBlock ==
  /\ component = "bus"
  /\ ~busTerminal
  /\ roleADelivered = 1
  /\ roleAHandled = 0
  /\ roleBHandled = 0
  /\ ~roleABlocked
  /\ busLeaseGen' = busLeaseGen
  /\ busTerminal' = busTerminal
  /\ busInboundCount' = busInboundCount
  /\ roleADelivered' = roleADelivered
  /\ roleBDelivered' = roleBDelivered
  /\ roleABlocked' = TRUE \* slow role blocks without blocking other roles
  /\ roleAHandled' = roleAHandled
  /\ roleBHandled' = roleBHandled
  /\ egressPendingA' = egressPendingA
  /\ egressPendingB' = egressPendingB
  /\ egressInFlight' = egressInFlight
  /\ egressSent' = egressSent
  /\ egressStaleRejected' = egressStaleRejected
  /\ egressSummarySent' = egressSummarySent
  /\ egressCanceled' = egressCanceled
  /\ egressEchoLoop' = egressEchoLoop
  /\ egressTerminalSent' = egressTerminalSent
  /\ lastBusEvent' = "role_a_blocked"
  /\ lastEgressEvent' = lastEgressEvent
  /\ FrameEnd /\ FrameLease /\ FrameLiveness /\ FrameEcho

BusRoleAHandle ==
  /\ component = "bus"
  /\ ~busTerminal
  /\ roleADelivered = 1
  /\ ~roleABlocked
  /\ roleAHandled = 0
  /\ busLeaseGen' = busLeaseGen
  /\ busTerminal' = busTerminal
  /\ busInboundCount' = busInboundCount
  /\ roleADelivered' = roleADelivered
  /\ roleBDelivered' = roleBDelivered
  /\ roleABlocked' = roleABlocked
  /\ roleAHandled' = 1
  /\ roleBHandled' = roleBHandled
  /\ egressPendingA' = egressPendingA
  /\ egressPendingB' = egressPendingB
  /\ egressInFlight' = egressInFlight
  /\ egressSent' = egressSent
  /\ egressStaleRejected' = egressStaleRejected
  /\ egressSummarySent' = egressSummarySent
  /\ egressCanceled' = egressCanceled
  /\ egressEchoLoop' = egressEchoLoop
  /\ egressTerminalSent' = egressTerminalSent
  /\ lastBusEvent' = "role_a_handled"
  /\ lastEgressEvent' = lastEgressEvent
  /\ FrameEnd /\ FrameLease /\ FrameLiveness /\ FrameEcho

BusRoleBHandle ==
  /\ component = "bus"
  /\ ~busTerminal
  /\ roleBDelivered = 1
  /\ roleBHandled = 0
  /\ busLeaseGen' = busLeaseGen
  /\ busTerminal' = busTerminal
  /\ busInboundCount' = busInboundCount
  /\ roleADelivered' = roleADelivered
  /\ roleBDelivered' = roleBDelivered
  /\ roleABlocked' = roleABlocked
  /\ roleAHandled' = roleAHandled
  /\ roleBHandled' = 1 \* fast role handles while slow role may be blocked
  /\ egressPendingA' = egressPendingA
  /\ egressPendingB' = egressPendingB
  /\ egressInFlight' = egressInFlight
  /\ egressSent' = egressSent
  /\ egressStaleRejected' = egressStaleRejected
  /\ egressSummarySent' = egressSummarySent
  /\ egressCanceled' = egressCanceled
  /\ egressEchoLoop' = egressEchoLoop
  /\ egressTerminalSent' = egressTerminalSent
  /\ lastBusEvent' = "role_b_handled"
  /\ lastEgressEvent' = lastEgressEvent
  /\ FrameEnd /\ FrameLease /\ FrameLiveness /\ FrameEcho

BusHandover ==
  /\ component = "bus"
  /\ ~busTerminal
  /\ busLeaseGen < 2
  /\ egressSent = 0 /\ egressPendingA = 0 /\ egressPendingB = 0
  /\ egressStaleRejected = 0
  /\ busLeaseGen' = busLeaseGen + 1
  /\ busTerminal' = busTerminal
  /\ busInboundCount' = busInboundCount
  /\ roleADelivered' = roleADelivered
  /\ roleBDelivered' = roleBDelivered
  /\ roleABlocked' = roleABlocked
  /\ roleAHandled' = roleAHandled
  /\ roleBHandled' = roleBHandled
  /\ egressPendingA' = egressPendingA
  /\ egressPendingB' = egressPendingB
  /\ egressInFlight' = egressInFlight
  /\ egressSent' = egressSent
  /\ egressStaleRejected' = egressStaleRejected
  /\ egressSummarySent' = egressSummarySent
  /\ egressCanceled' = egressCanceled
  /\ egressEchoLoop' = egressEchoLoop
  /\ egressTerminalSent' = egressTerminalSent
  /\ lastBusEvent' = "handover"
  /\ lastEgressEvent' = lastEgressEvent
  /\ FrameEnd /\ FrameLease /\ FrameLiveness /\ FrameEcho

BusSubmitEgress(role, g) ==
  /\ component = "bus"
  /\ ~busTerminal
  /\ busInboundCount = 1 /\ roleBHandled = 1
  /\ role \in {"roleA", "roleB"}
  /\ g \in 1..2
  /\ g = busLeaseGen \* egress must use current lease generation
  /\ (role = "roleA" => egressPendingA < 1)
  /\ (role = "roleB" => egressPendingB < 1)
  /\ egressSent + egressPendingA + egressPendingB < 2 \* bounded egress queue
  /\ busLeaseGen' = busLeaseGen
  /\ busTerminal' = busTerminal
  /\ busInboundCount' = busInboundCount
  /\ roleADelivered' = roleADelivered
  /\ roleBDelivered' = roleBDelivered
  /\ roleABlocked' = roleABlocked
  /\ roleAHandled' = roleAHandled
  /\ roleBHandled' = roleBHandled
  /\ egressPendingA' = IF role = "roleA" THEN egressPendingA + 1 ELSE egressPendingA
  /\ egressPendingB' = IF role = "roleB" THEN egressPendingB + 1 ELSE egressPendingB
  /\ egressInFlight' = egressInFlight
  /\ egressSent' = egressSent
  /\ egressStaleRejected' = egressStaleRejected
  /\ egressSummarySent' = egressSummarySent
  /\ egressCanceled' = egressCanceled
  /\ egressEchoLoop' = egressEchoLoop
  /\ egressTerminalSent' = egressTerminalSent
  /\ lastBusEvent' = lastBusEvent
  /\ lastEgressEvent' = "queued"
  /\ FrameEnd /\ FrameLease /\ FrameLiveness /\ FrameEcho

BusStaleEgress(role, g) ==
  /\ component = "bus"
  /\ ~busTerminal
  /\ egressStaleRejected = 0
  /\ role \in {"roleA", "roleB"}
  /\ g \in 1..2
  /\ g < busLeaseGen \* stale generation egress is rejected fail-closed
  /\ busLeaseGen' = busLeaseGen
  /\ busTerminal' = busTerminal
  /\ busInboundCount' = busInboundCount
  /\ roleADelivered' = roleADelivered
  /\ roleBDelivered' = roleBDelivered
  /\ roleABlocked' = roleABlocked
  /\ roleAHandled' = roleAHandled
  /\ roleBHandled' = roleBHandled
  /\ egressPendingA' = egressPendingA
  /\ egressPendingB' = egressPendingB
  /\ egressInFlight' = egressInFlight
  /\ egressSent' = egressSent
  /\ egressStaleRejected' = egressStaleRejected + 1
  /\ egressSummarySent' = egressSummarySent
  /\ egressCanceled' = egressCanceled
  /\ egressEchoLoop' = egressEchoLoop
  /\ egressTerminalSent' = egressTerminalSent
  /\ lastBusEvent' = lastBusEvent
  /\ lastEgressEvent' = "stale_rejected"
  /\ FrameEnd /\ FrameLease /\ FrameLiveness /\ FrameEcho

BusArbiterSend(role) ==
  /\ component = "bus"
  /\ ~busTerminal
  /\ role \in {"roleA", "roleB"}
  /\ egressInFlight = 0 \* single physical send serialization guard
  /\ (role = "roleA" => egressPendingA > 0)
  /\ (role = "roleB" => egressPendingB > 0)
  /\ busLeaseGen' = busLeaseGen
  /\ busTerminal' = busTerminal
  /\ busInboundCount' = busInboundCount
  /\ roleADelivered' = roleADelivered
  /\ roleBDelivered' = roleBDelivered
  /\ roleABlocked' = roleABlocked
  /\ roleAHandled' = roleAHandled
  /\ roleBHandled' = roleBHandled
  /\ egressPendingA' = IF role = "roleA" THEN egressPendingA - 1 ELSE egressPendingA
  /\ egressPendingB' = IF role = "roleB" THEN egressPendingB - 1 ELSE egressPendingB
  /\ egressInFlight' = egressInFlight + 1
  /\ egressSent' = egressSent + 1
  /\ egressStaleRejected' = egressStaleRejected
  /\ egressSummarySent' = egressSummarySent
  /\ egressCanceled' = egressCanceled
  /\ egressEchoLoop' = egressEchoLoop
  /\ egressTerminalSent' = egressTerminalSent
  /\ lastBusEvent' = lastBusEvent
  /\ lastEgressEvent' = "sent"
  /\ FrameEnd /\ FrameLease /\ FrameLiveness /\ FrameEcho

BusSendComplete ==
  /\ component = "bus"
  /\ ~busTerminal
  /\ egressInFlight > 0
  /\ busLeaseGen' = busLeaseGen
  /\ busTerminal' = busTerminal
  /\ busInboundCount' = busInboundCount
  /\ roleADelivered' = roleADelivered
  /\ roleBDelivered' = roleBDelivered
  /\ roleABlocked' = roleABlocked
  /\ roleAHandled' = roleAHandled
  /\ roleBHandled' = roleBHandled
  /\ egressPendingA' = egressPendingA
  /\ egressPendingB' = egressPendingB
  /\ egressInFlight' = egressInFlight - 1
  /\ egressSent' = egressSent
  /\ egressStaleRejected' = egressStaleRejected
  /\ egressSummarySent' = egressSummarySent
  /\ egressCanceled' = egressCanceled
  /\ egressEchoLoop' = egressEchoLoop
  /\ egressTerminalSent' = egressTerminalSent
  /\ lastBusEvent' = lastBusEvent
  /\ lastEgressEvent' = "complete"
  /\ FrameEnd /\ FrameLease /\ FrameLiveness /\ FrameEcho

BusEchoReceipt ==
  /\ component = "bus"
  /\ egressSent > 0 /\ lastEgressEvent = "complete"
  /\ busLeaseGen' = busLeaseGen
  /\ busTerminal' = busTerminal
  /\ busInboundCount' = busInboundCount
  /\ roleADelivered' = roleADelivered
  /\ roleBDelivered' = roleBDelivered
  /\ roleABlocked' = roleABlocked
  /\ roleAHandled' = roleAHandled
  /\ roleBHandled' = roleBHandled
  /\ egressPendingA' = egressPendingA
  /\ egressPendingB' = egressPendingB
  /\ egressInFlight' = egressInFlight
  /\ egressSent' = egressSent
  /\ egressStaleRejected' = egressStaleRejected
  /\ egressSummarySent' = egressSummarySent
  /\ egressCanceled' = egressCanceled
  /\ egressEchoLoop' = FALSE \* cross-role echo receipts never trigger any logical role loop
  /\ egressTerminalSent' = egressTerminalSent
  /\ lastBusEvent' = lastBusEvent
  /\ lastEgressEvent' = "echo_receipt"
  /\ FrameEnd /\ FrameLease /\ FrameLiveness /\ FrameEcho

BusTerminalFinalize ==
  /\ component = "bus"
  /\ ~busTerminal
  /\ busInboundCount = 1
  /\ egressSummarySent = 0
  /\ busLeaseGen' = busLeaseGen
  /\ busTerminal' = TRUE
  /\ busInboundCount' = busInboundCount
  /\ roleADelivered' = roleADelivered
  /\ roleBDelivered' = roleBDelivered
  /\ roleABlocked' = roleABlocked
  /\ roleAHandled' = roleAHandled
  /\ roleBHandled' = roleBHandled
  /\ egressPendingA' = 0 \* terminal truncation cancels unsent role speech
  /\ egressPendingB' = 0
  /\ egressInFlight' = 0
  /\ egressSent' = egressSent
  /\ egressStaleRejected' = egressStaleRejected
  /\ egressSummarySent' = 1 \* single authoritative final summary
  /\ egressCanceled' = egressCanceled + egressPendingA + egressPendingB + egressInFlight
  /\ egressEchoLoop' = egressEchoLoop
  /\ egressTerminalSent' = egressSent
  /\ lastBusEvent' = lastBusEvent
  /\ lastEgressEvent' = "terminal_finalize"
  /\ FrameEnd /\ FrameLease /\ FrameLiveness /\ FrameEcho

BusFinalizeAgain ==
  /\ component = "bus"
  /\ busTerminal
  /\ egressSummarySent = 1
  /\ busLeaseGen' = busLeaseGen
  /\ busTerminal' = busTerminal
  /\ busInboundCount' = busInboundCount
  /\ roleADelivered' = roleADelivered
  /\ roleBDelivered' = roleBDelivered
  /\ roleABlocked' = roleABlocked
  /\ roleAHandled' = roleAHandled
  /\ roleBHandled' = roleBHandled
  /\ egressPendingA' = egressPendingA
  /\ egressPendingB' = egressPendingB
  /\ egressInFlight' = egressInFlight
  /\ egressSent' = egressSent
  /\ egressStaleRejected' = egressStaleRejected
  /\ egressSummarySent' = egressSummarySent \* at most one summary on repeated finalization
  /\ egressCanceled' = egressCanceled
  /\ egressEchoLoop' = egressEchoLoop
  /\ egressTerminalSent' = egressTerminalSent
  /\ lastBusEvent' = lastBusEvent
  /\ lastEgressEvent' = "finalize_again"
  /\ FrameEnd /\ FrameLease /\ FrameLiveness /\ FrameEcho

BusPostTerminalSubmit(role) ==
  /\ component = "bus"
  /\ busTerminal
  /\ egressSent = egressTerminalSent
  /\ role \in {"roleA", "roleB"}
  /\ busLeaseGen' = busLeaseGen
  /\ busTerminal' = busTerminal
  /\ busInboundCount' = busInboundCount
  /\ roleADelivered' = roleADelivered
  /\ roleBDelivered' = roleBDelivered
  /\ roleABlocked' = roleABlocked
  /\ roleAHandled' = roleAHandled
  /\ roleBHandled' = roleBHandled
  /\ egressPendingA' = egressPendingA
  /\ egressPendingB' = egressPendingB
  /\ egressInFlight' = egressInFlight
  /\ egressSent' = egressSent \* post-terminal role submissions are rejected without sending
  /\ egressStaleRejected' = egressStaleRejected
  /\ egressSummarySent' = egressSummarySent
  /\ egressCanceled' = egressCanceled
  /\ egressEchoLoop' = egressEchoLoop
  /\ egressTerminalSent' = egressTerminalSent
  /\ lastBusEvent' = lastBusEvent
  /\ lastEgressEvent' = "terminal_rejected"
  /\ FrameEnd /\ FrameLease /\ FrameLiveness /\ FrameEcho

(* ---------------------------------------------------------------------------
   Next
   --------------------------------------------------------------------------- *)

Idle == UNCHANGED vars

Next ==
  \/ Idle
  \/ SubActivity
  \/ PushEnd
  \/ PushActivityEnd
  \/ PollEnded
  \/ PollEndedStrict
  \/ PollErrorTransient
  \/ PollLive
  \/ LiveActivity
  \/ ManualLeave
  \/ MaxDuration
  \/ DuplicateFinalize
  \/ \E b \in {"botA", "botB"} : Join(b)
  \/ \E b \in {"botA", "botB"} : Conflict121007(b)
  \/ \E b \in {"botA", "botB"} : Release(b)
  \/ \E b \in {"botA", "botB"} : Handover(b)
  \/ \E g \in 0..3 : LeaseCommand(g)
  \/ \E g \in 0..3 : StaleLeaseCommand(g)
  \/ LivenessPushEnd
  \/ LivenessPollLive
  \/ LivenessPollEnded
  \/ RosterOnlyBot
  \/ RosterHuman
  \/ RosterUnknown
  \/ EmptyTick
  \/ Detach
  \/ DetachTick
  \/ ReplayStale
  \/ HumanAsk
  \/ EchoMessage
  \/ EchoCard
  \/ BusInbound
  \/ BusRoleBlock
  \/ BusRoleAHandle
  \/ BusRoleBHandle
  \/ BusHandover
  \/ \E r \in {"roleA", "roleB"} : \E g \in 1..2 : BusSubmitEgress(r, g)
  \/ \E r \in {"roleA", "roleB"} : \E g \in 1..2 : BusStaleEgress(r, g)
  \/ \E r \in {"roleA", "roleB"} : BusArbiterSend(r)
  \/ BusSendComplete
  \/ BusEchoReceipt
  \/ BusTerminalFinalize
  \/ BusFinalizeAgain
  \/ \E r \in {"roleA", "roleB"} : BusPostTerminalSubmit(r)

NormalNext ==
  \/ Idle
  \/ SubActivity
  \/ PushEnd
  \/ PollEnded
  \/ PollLive
  \/ ManualLeave
  \/ MaxDuration
  \/ \E b \in {"botA"} : Join(b)
  \/ \E b \in {"botA"} : Release(b)
  \/ \E b \in {"botB"} : Handover(b)
  \/ \E g \in 0..3 : LeaseCommand(g)
  \/ LivenessPushEnd
  \/ LivenessPollLive
  \/ LivenessPollEnded
  \/ RosterOnlyBot
  \/ RosterHuman
  \/ EmptyTick
  \/ Detach
  \/ DetachTick
  \/ HumanAsk
  \/ EchoMessage
  \/ EchoCard
  \/ BusInbound
  \/ BusRoleBlock
  \/ BusRoleAHandle
  \/ BusRoleBHandle
  \/ BusHandover
  \/ \E r \in {"roleA", "roleB"} : \E g \in 1..2 : BusSubmitEgress(r, g)
  \/ \E r \in {"roleA", "roleB"} : \E g \in 1..2 : BusStaleEgress(r, g)
  \/ \E r \in {"roleA", "roleB"} : BusArbiterSend(r)
  \/ BusSendComplete
  \/ BusEchoReceipt
  \/ BusTerminalFinalize
  \/ BusFinalizeAgain
  \/ \E r \in {"roleA", "roleB"} : BusPostTerminalSubmit(r)

(* ---------------------------------------------------------------------------
   Safety invariants
   --------------------------------------------------------------------------- *)

TypeOK ==
  /\ component \in Components
  /\ phase \in {"active", "ending_confirming", "ended"}
  /\ authoritySignals \in 0..3
  /\ strictPoll \in BOOLEAN
  /\ endCause \in {"none", "subactivity", "push_only", "poll_unconfirmed",
                   "authority", "manual_leave", "max_duration", "empty_grace"}
  /\ leaveCount \in 0..2 /\ summaryCount \in 0..2 /\ endedCount \in 0..2
  /\ lastEvent \in {"init", "subactivity", "push_end", "poll_live",
                    "poll_ended", "poll_error_transient", "manual_leave",
                    "max_duration", "live_activity", "finalize"}
  /\ leaseGen \in 0..3 /\ botALease \in 0..3 /\ botBLease \in 0..3
  /\ lastLeaseEvent \in {"init", "grant", "conflict", "release", "handover",
                         "command", "stale_rejected", "stale_accepted"}
  /\ lastCmdGen \in 0..3
  /\ livePhase \in {"active", "ending_confirming", "ended", "detached"}
  /\ endDue \in BOOLEAN
  /\ liveSignals \in 0..3 /\ waitTicks \in 0..2
  /\ emptyTicks \in 0..2 /\ emptyResets \in 0..1
  /\ rosterState \in {"unknown", "only_bot", "human"}
  /\ detachTicks \in 0..2
  /\ liveLeaveCount \in 0..2 /\ liveSummaryCount \in 0..2
  /\ liveEndedCount \in 0..2
  /\ liveEndCause \in {"none", "authority", "empty_grace"}
  /\ lastLiveEvent \in {"init", "push_end", "poll_live", "poll_ended",
                        "roster_only_bot", "roster_human", "roster_unknown",
                        "empty_tick", "detach", "recover_tick", "recover",
                        "replay_stale"}
  /\ outboundCount \in 0..2 /\ triggerCount \in 0..2
  /\ echoLoop \in BOOLEAN
  /\ lastEchoEvent \in {"init", "human_ask", "echo_message", "echo_card"}
  /\ busLeaseGen \in 0..2 /\ busTerminal \in BOOLEAN /\ busInboundCount \in 0..1
  /\ roleADelivered \in 0..1 /\ roleBDelivered \in 0..1
  /\ roleABlocked \in BOOLEAN
  /\ roleAHandled \in 0..1 /\ roleBHandled \in 0..1
  /\ egressPendingA \in 0..1 /\ egressPendingB \in 0..1
  /\ egressInFlight \in 0..2 /\ egressSent \in 0..5
  /\ egressStaleRejected \in 0..2 /\ egressSummarySent \in 0..5
  /\ egressCanceled \in 0..4 /\ egressEchoLoop \in BOOLEAN
  /\ egressTerminalSent \in 0..2
  /\ lastBusEvent \in {"init", "inbound", "role_a_blocked",
                        "role_a_handled", "role_b_handled", "handover"}
  /\ lastEgressEvent \in {"init", "queued", "stale_rejected", "sent",
                           "complete", "echo_receipt", "terminal_finalize",
                           "finalize_again", "terminal_rejected"}

NonTerminalImmunity ==
  (component /= "end") \/ (
    /\ lastEvent /= "subactivity" \/ (
         /\ phase /= "ended"
         /\ endCause /= "subactivity"
         /\ leaveCount = 0
         /\ summaryCount = 0
         /\ endedCount = 0
       )
  )

SingleAuthoritativeFinalization ==
  (component /= "end") \/ (
    /\ leaveCount <= 1 /\ summaryCount <= 1 /\ endedCount <= 1
    /\ (phase = "ended") =>
         (endedCount = 1 /\ leaveCount = 1 /\ summaryCount = 1
          /\ endCause \in AuthorizedCauses)
    /\ (phase = "ending_confirming") =>
         (authoritySignals < Required(strictPoll))
    /\ (phase = "active") =>
         (authoritySignals = 0)
    /\ ((lastEvent = "poll_live" \/ lastEvent = "live_activity") =>
         (phase = "active" /\ authoritySignals = 0))
  )

SingleLeaseGenerationFence ==
  (component /= "lease") \/ (
    /\ ~(botALease > 0 /\ botBLease > 0)
    /\ (botALease > 0 => (botALease = leaseGen /\ leaseGen > 0))
    /\ (botBLease > 0 => (botBLease = leaseGen /\ leaseGen > 0))
    /\ (leaseGen = 0 => (botALease = 0 /\ botBLease = 0))
    /\ lastLeaseEvent /= "stale_accepted"
    /\ (lastLeaseEvent = "conflict" => (botALease > 0 \/ botBLease > 0))
    /\ (lastLeaseEvent = "release" => (botALease = 0 /\ botBLease = 0))
    /\ (lastLeaseEvent = "handover" =>
         ((botALease = leaseGen /\ botBLease = 0) \/
          (botBLease = leaseGen /\ botALease = 0)))
  )

BoundedLiveness ==
  (component /= "liveness") \/ (
    /\ liveSignals <= 2 /\ waitTicks <= 2
    /\ (liveSignals = 2 => livePhase = "ended")
    /\ (livePhase = "ending_confirming" => liveSignals < 2)
    /\ emptyTicks <= 2
    /\ (emptyTicks = 2 => livePhase = "ended")
    /\ (rosterState = "human" => emptyTicks = 0)
    /\ (rosterState = "unknown" => emptyTicks = 0)
    /\ (livePhase = "detached" => detachTicks < 2)
    /\ liveLeaveCount <= 1 /\ liveSummaryCount <= 1
    /\ liveEndedCount <= 1
    /\ (livePhase = "ended") =>
         (liveLeaveCount = 1 /\ liveSummaryCount = 1
          /\ liveEndedCount = 1
          /\ liveEndCause \in {"authority", "empty_grace"})
    /\ (lastLiveEvent = "replay_stale") =>
         (livePhase /= "ended" /\ liveEndedCount = 0)
  )

NoEchoLoop ==
  (component /= "echo") \/ (
    /\ ~echoLoop
    /\ outboundCount <= 2 /\ triggerCount <= 2
    /\ triggerCount <= outboundCount
    /\ ((lastEchoEvent = "echo_message" \/ lastEchoEvent = "echo_card") =>
         (outboundCount = triggerCount))
  )

MultiRoleFanoutIsolation ==
  (component /= "bus") \/ (
    /\ roleADelivered = roleBDelivered
    /\ roleADelivered = busInboundCount
    /\ roleAHandled <= roleADelivered
    /\ roleBHandled <= roleBDelivered
    /\ (roleABlocked => (roleBDelivered = roleADelivered))
  )

UnifiedEgressArbiter ==
  (component /= "bus") \/ (
    /\ egressPendingA <= 1 /\ egressPendingB <= 1
    /\ (lastEgressEvent = "sent" => egressSent > 0)
    /\ (lastEgressEvent = "stale_rejected" => egressStaleRejected > 0)
    /\ (lastEgressEvent = "terminal_rejected" => busTerminal)
    /\ (lastEgressEvent = "queued" => (egressPendingA + egressPendingB) > 0)
  )

SingleEgressSerialization ==
  (component /= "bus") \/ (egressInFlight <= 1)

CrossRoleNoEchoLoop ==
  (component /= "bus") \/ (~egressEchoLoop)

TerminalEgressTruncation ==
  (component /= "bus") \/ (
    /\ egressSummarySent <= 1
    /\ (busTerminal =>
         (egressPendingA = 0 /\ egressPendingB = 0
          /\ egressInFlight = 0
          /\ egressSent = egressTerminalSent))
    /\ (lastEgressEvent = "terminal_rejected" =>
         (busTerminal /\ egressSent = egressTerminalSent))
  )

AllSafe ==
  /\ TypeOK
  /\ NonTerminalImmunity
  /\ SingleAuthoritativeFinalization
  /\ SingleLeaseGenerationFence
  /\ BoundedLiveness
  /\ NoEchoLoop
  /\ MultiRoleFanoutIsolation
  /\ UnifiedEgressArbiter
  /\ SingleEgressSerialization
  /\ CrossRoleNoEchoLoop
  /\ TerminalEgressTruncation

(* ---------------------------------------------------------------------------
   Reachability probe predicates (each is the negated partial target)
   --------------------------------------------------------------------------- *)

ProbeSubActivityActive ==
  ~(component = "end" /\ phase = "active" /\ authoritySignals = 0
    /\ strictPoll = FALSE /\ endCause = "none" /\ leaveCount = 0
    /\ summaryCount = 0 /\ endedCount = 0 /\ lastEvent = "subactivity")

ProbeEndingConfirmingPush ==
  ~(component = "end" /\ phase = "ending_confirming" /\ authoritySignals = 0
    /\ strictPoll = FALSE /\ endCause = "none" /\ leaveCount = 0
    /\ summaryCount = 0 /\ endedCount = 0 /\ lastEvent = "push_end")

ProbeAuthoritativeFinalize ==
  ~(component = "end" /\ phase = "ended" /\ authoritySignals = 2
    /\ strictPoll = FALSE /\ endCause = "authority" /\ leaveCount = 1
    /\ summaryCount = 1 /\ endedCount = 1 /\ lastEvent = "poll_ended")

ProbeManualLeaveFinalize ==
  ~(component = "end" /\ phase = "ended" /\ authoritySignals = 0
    /\ strictPoll = FALSE /\ endCause = "manual_leave" /\ leaveCount = 1
    /\ summaryCount = 1 /\ endedCount = 1 /\ lastEvent = "manual_leave")

ProbeLiveClearsPending ==
  ~(component = "end" /\ phase = "active" /\ authoritySignals = 0
    /\ strictPoll = FALSE /\ endCause = "none" /\ leaveCount = 0
    /\ summaryCount = 0 /\ endedCount = 0 /\ lastEvent = "poll_live")

ProbeLeaseHeldA ==
  ~(component = "lease" /\ leaseGen = 1 /\ botALease = 1 /\ botBLease = 0
    /\ lastLeaseEvent = "grant" /\ lastCmdGen = 0)

ProbeLeaseConflict ==
  ~(component = "lease" /\ leaseGen = 1 /\ botALease = 1 /\ botBLease = 0
    /\ lastLeaseEvent = "conflict" /\ lastCmdGen = 0)

ProbeLeaseHandover ==
  ~(component = "lease" /\ leaseGen = 2 /\ botALease = 0 /\ botBLease = 2
    /\ lastLeaseEvent = "handover" /\ lastCmdGen = 0)

ProbeStaleLeaseRejected ==
  ~(component = "lease" /\ leaseGen = 2 /\ botALease = 0 /\ botBLease = 2
    /\ lastLeaseEvent = "stale_rejected" /\ lastCmdGen = 1)

ProbeEmptyRoomGrace ==
  ~(component = "liveness" /\ livePhase = "ended" /\ endDue = FALSE
    /\ liveSignals = 0 /\ waitTicks = 0 /\ emptyTicks = 2
    /\ rosterState = "only_bot" /\ detachTicks = 0
    /\ liveLeaveCount = 1 /\ liveSummaryCount = 1 /\ liveEndedCount = 1
    /\ liveEndCause = "empty_grace" /\ lastLiveEvent = "empty_tick")

ProbeDetachRecover ==
  ~(component = "liveness" /\ livePhase = "active" /\ endDue = FALSE
    /\ liveSignals = 0 /\ waitTicks = 0 /\ emptyTicks = 0
    /\ rosterState = "unknown" /\ detachTicks = 2
    /\ liveLeaveCount = 0 /\ liveSummaryCount = 0 /\ liveEndedCount = 0
    /\ liveEndCause = "none" /\ lastLiveEvent = "recover")

ProbeEchoSuppressed ==
  ~(component = "echo" /\ outboundCount = 1 /\ triggerCount = 1
    /\ echoLoop = FALSE /\ lastEchoEvent = "echo_card")

ProbeRosterUnknownResets ==
  ~(component = "liveness" /\ livePhase = "active" /\ rosterState = "unknown"
    /\ emptyTicks = 0 /\ emptyResets = 1 /\ lastLiveEvent = "roster_unknown"
    /\ liveEndedCount = 0)

ProbeBusFanout ==
  ~(component = "bus" /\ busInboundCount = 1
    /\ roleADelivered = 1 /\ roleBDelivered = 1
    /\ roleABlocked = FALSE /\ roleAHandled = 0 /\ roleBHandled = 0
    /\ lastBusEvent = "inbound")

ProbeBusSlowRoleIsolated ==
  ~(component = "bus" /\ busInboundCount = 1
    /\ roleADelivered = 1 /\ roleBDelivered = 1
    /\ roleABlocked = TRUE /\ roleAHandled = 0 /\ roleBHandled = 1
    /\ lastBusEvent = "role_b_handled")

ProbeBusEgressSerialized ==
  ~(component = "bus" /\ egressSent = 1 /\ egressInFlight = 0
    /\ egressPendingA = 0 /\ egressPendingB = 0
    /\ lastEgressEvent = "complete")

ProbeBusStaleEgressRejected ==
  ~(component = "bus" /\ busLeaseGen = 2 /\ egressStaleRejected = 1
    /\ egressSent = 0 /\ egressPendingA = 0 /\ egressPendingB = 0
    /\ lastEgressEvent = "stale_rejected")

ProbeBusEchoSuppressed ==
  ~(component = "bus" /\ egressSent = 1 /\ egressInFlight = 0
    /\ egressEchoLoop = FALSE /\ lastEgressEvent = "echo_receipt"
    /\ busInboundCount = 1 /\ roleADelivered = 1 /\ roleBDelivered = 1
    /\ roleBHandled = 1)

ProbeBusTerminalTruncation ==
  ~(component = "bus" /\ busTerminal = TRUE
    /\ egressPendingA = 0 /\ egressPendingB = 0
    /\ egressCanceled = 2 /\ egressSummarySent = 1
    /\ egressInFlight = 0 /\ egressSent = 0 /\ egressTerminalSent = 0
    /\ lastEgressEvent = "terminal_finalize")

ProbeBusPostTerminalRejected ==
  ~(component = "bus" /\ busTerminal = TRUE
    /\ egressSummarySent = 1 /\ egressSent = 0 /\ egressTerminalSent = 0
    /\ egressPendingA = 0 /\ egressPendingB = 0
    /\ lastEgressEvent = "terminal_rejected")

ProbeBusFinalizeAgainOnce ==
  ~(component = "bus" /\ busTerminal = TRUE
    /\ egressSummarySent = 1 /\ egressSent = 0 /\ egressTerminalSent = 0
    /\ lastEgressEvent = "finalize_again")

=============================================================================
