// Package taskapp: side-conversation gone confirmation and false-handover restore (#33509).
//
// A single stale or incomplete session inventory must never prove a live side conversation
// gone. A missing-list verdict needs repeated fresh-and-complete samples: two consecutive
// sessions.list reads, each complete enough for the runtime and each omitting the id, plus the
// node's authoritative sessions.exists probe, which answers only from an inventory younger than
// its freshness bound (a stale or failed probe is unknown and fails closed). A scan-gap/degraded
// row whose Assistant identity is unconfirmed is unknown, never gone. The restore decision for
// a false handover is pure here; the root package owns the guarded ledger move.
package taskapp

import (
	"github.com/nwverse/persona/server/internal/proto"
)

// UnconfirmedSideRow reports whether a listed row for a supervised side id must not be trusted
// as proof it stopped being an assistant conversation. A Codex home scan-gap row is rebuilt
// without Assistant and may keep a live pane id; the manager cannot recognise it by directory,
// so treating it as gone is the #33509 false handover. Explicit deletion stays authoritative.
func UnconfirmedSideRow(c proto.Session) bool {
	if c.IsDeleted() {
		return false
	}
	return !c.Assistant
}

// SideConversationListedStatus is ListedSideStatus with the #33509 scan-gap guard.
func SideConversationListedStatus(c proto.Session) string {
	if UnconfirmedSideRow(c) {
		return ""
	}
	return ListedSideStatus(c)
}

// SideRow returns the listed row for id, if present.
func SideRow(list []proto.Session, id string) (proto.Session, bool) {
	for _, c := range list {
		if c.SessionID == id {
			return c, true
		}
	}
	return proto.Session{}, false
}

// ConfirmRepeatedAbsence decides whether repeated fresh complete inventories prove id absent.
// Two consecutive runtime-ready lists must both omit id, and the authoritative node
// sessions.exists probe must confirm missing (it answers only from a sub-freshness inventory).
// One stale/partial list, a failed probe, or the id reappearing between samples fails closed, so
// work moves only after repeated complete lists agree (#33509).
func ConfirmRepeatedAbsence(id string, first, second []proto.Session, probeMissing bool) bool {
	if !probeMissing || !SideRuntimeInventoryReady(id, "", first) || !SideRuntimeInventoryReady(id, "", second) {
		return false
	}
	_, inFirst := SideRow(first, id)
	_, inSecond := SideRow(second, id)
	return !inFirst && !inSecond
}

// AwayFromList reports whether an id present in a listed inventory is out of turn: it is an
// assistant row that is neither working nor starting. A scan-gap/degraded row is unknown, so it
// is never "away" and must not trigger the review-timeout handover (#33509).
func AwayFromList(list []proto.Session, id string) (found, away bool) {
	for _, c := range list {
		if c.SessionID != id {
			continue
		}
		if UnconfirmedSideRow(c) {
			return true, false
		}
		return true, !(c.Assistant && (c.Status == proto.StatusWorking || c.Starting))
	}
	return false, false
}

// Restore verdict codes for returning a falsely handed-over task to its original ordinary side.
// Untyped constants keep the application-layer domain ratchet unchanged.
const (
	// RestoreAllowed: main caller, open task, live ordinary side, still held by main.
	RestoreAllowed = iota
	RestoreNotMainCaller
	RestoreNoTarget
	RestoreClosed
	RestoreNotOrdinarySide
	RestoreTargetOffline
	RestoreReassigned
)

// PlanRestore decides whether one task may be returned to its original ordinary side after a
// false gone handover. targetIsOrigin pins the return to the task's original conversation: a
// main caller may not use this path to move a task to an arbitrary non-direction side. The
// manager supplies established facts; the decision stays independent of the database and locks.
func PlanRestore(callerMain, hasTarget, open, ordinarySide, targetLive, stillMain, targetIsOrigin bool) int {
	switch {
	case !callerMain:
		return RestoreNotMainCaller
	case !hasTarget:
		return RestoreNoTarget
	case !open:
		return RestoreClosed
	case !ordinarySide || !targetIsOrigin:
		return RestoreNotOrdinarySide
	case !targetLive:
		return RestoreTargetOffline
	case !stillMain:
		return RestoreReassigned
	default:
		return RestoreAllowed
	}
}
