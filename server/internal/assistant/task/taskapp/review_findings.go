package taskapp

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const findingDropQuestionPrefix = "Drop investigation finding "

// FindingsTakeoverEligible reports whether main-chat findings takeover may be evaluated
// for a task with the given origin and recorded supervisor.
func FindingsTakeoverEligible(callerIsMain, hasOrigin bool, supervisor, main string, isBackground, isLeaderRef bool) bool {
	return callerIsMain && hasOrigin && supervisor != "" && supervisor != main && !isBackground && !isLeaderRef
}

// FindingsTakeoverStoreUnavailable checks manager-level archive, outside-direction, deletion,
// and non-supervising origin facts. A store read error fails closed (decided=true, allowed=false).
func FindingsTakeoverStoreUnavailable(archiveStoreErr, archivedInBook, outsideDirection, deleted, inboxOrigin, asideOrigin bool) (decided, allowed bool) {
	if archiveStoreErr {
		return true, false
	}
	if archivedInBook || outsideDirection || deleted || inboxOrigin || asideOrigin {
		return true, true
	}
	return false, false
}

// FindingsTakeoverSessionUnavailable decides main-chat findings takeover from node session and
// inventory observations. Live sessions, offline or unreadable machines, incomplete inventories,
// and active direction leaders absent without archive/deletion proof stay fail-closed.
func FindingsTakeoverSessionUnavailable(sessionListed, sessionLive, archivedRow, machineOnline, inventoryReadOK, listedInInventory, inventoryRowLive, isActiveLeader, inventoryReady bool) bool {
	if sessionListed {
		return !sessionLive
	}
	if archivedRow {
		return true
	}
	if !machineOnline || !inventoryReadOK {
		return false
	}
	if listedInInventory {
		return !inventoryRowLive
	}
	if isActiveLeader {
		return false
	}
	return inventoryReady
}

// ValidInvestigationFindingID reports whether id is a valid 1-48 ASCII identifier for a finding.
func ValidInvestigationFindingID(id string) bool {
	return id != "" && len(id) <= 48 && !strings.ContainsFunc(id, func(c rune) bool {
		return !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '-' || c == '_')
	})
}

// FindingDropID extracts the finding identifier from an owner drop question.
func FindingDropID(question string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(question), findingDropQuestionPrefix)
	if !ok || !strings.HasSuffix(rest, "?") {
		return "", false
	}
	id := strings.TrimSuffix(rest, "?")
	return id, ValidInvestigationFindingID(id)
}

// FindingTextBinding accepts an explicit finding reference, not an arbitrary substring.
// A title must repeat the next action; a note may place it after Completes: or Finding:.
func FindingTextBinding(text, next string) bool {
	if SameCriterion(strings.TrimSpace(text), next) {
		return true
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		lower := strings.ToLower(line)
		for _, prefix := range []string{"completes:", "finding:"} {
			if strings.HasPrefix(lower, prefix) && SameCriterion(strings.TrimSpace(line[len(prefix):]), next) {
				return true
			}
		}
	}
	return false
}

// FindingDoneWhenHas reports whether doneWhen contains a criterion matching next.
func FindingDoneWhenHas(doneWhen []string, next string) bool {
	return slices.ContainsFunc(doneWhen, func(criterion string) bool { return SameCriterion(criterion, next) })
}

// FindingCriteriaSupervisorMet reports whether every criterion is marked met with supervisor evidence.
func FindingCriteriaSupervisorMet(criteria []db.TodoCriterion) bool {
	if len(criteria) == 0 {
		return false
	}
	for _, criterion := range criteria {
		if criterion.State != "met" || strings.TrimSpace(criterion.Evidence) == "" ||
			!strings.HasPrefix(criterion.By, "supervisor:") {
			return false
		}
	}
	return true
}

// FindingActionMet reports whether criteria contains a supervisor-verified met entry for next.
func FindingActionMet(criteria []db.TodoCriterion, next string) bool {
	return slices.ContainsFunc(criteria, func(c db.TodoCriterion) bool {
		return SameCriterion(c.Criterion, next) && c.State == "met" && strings.TrimSpace(c.Evidence) != "" &&
			strings.HasPrefix(c.By, "supervisor:")
	})
}

// ReviewChecksHaveEvidence reports whether at least one review check is met with non-empty evidence.
func ReviewChecksHaveEvidence(checks []assistantwire.ReviewCheck) bool {
	return slices.ContainsFunc(checks, func(c assistantwire.ReviewCheck) bool {
		return c.Met && strings.TrimSpace(c.Evidence) != ""
	})
}

// OrphanCoversAgent reports whether an orphan record key covers machineID/sessionID.
func OrphanCoversAgent(orphanKey, machineID, sessionID string) bool {
	body, ok := strings.CutPrefix(orphanKey, "orphaned:")
	if !ok {
		return false
	}
	idsPart, _, ok := strings.Cut(body, "@")
	if !ok || idsPart == "" {
		return false
	}
	want := machineID + "/" + sessionID
	for id := range strings.SplitSeq(idsPart, ",") {
		if id == want {
			return true
		}
	}
	return false
}

// CleanFindingDisposition normalizes and validates a finding's disposition fields, returning
// the cleaned values and whether an explicit disposition was supplied.
func CleanFindingDisposition(id, followUp string, followUps []string, waitTarget, done, drop, needsUser string) (string, []string, string, string, string, string, bool, error) {
	followUp = strings.TrimSpace(followUp)
	waitTarget = textfmt.Clip(textfmt.OneLine(waitTarget), 200)
	cleaned := make([]string, 0, len(followUps))
	seen := map[string]bool{}
	for _, item := range followUps {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if seen[item] {
			return "", nil, "", "", "", "", false, fmt.Errorf("finding %q repeats follow_up_todo_ids entry %q", id, item)
		}
		seen[item] = true
		cleaned = append(cleaned, item)
	}
	done = textfmt.Clip(textfmt.OneLine(done), 600)
	drop = strings.TrimSpace(drop)
	needsUser = strings.TrimSpace(needsUser)
	if followUp != "" && len(cleaned) > 0 {
		return "", nil, "", "", "", "", false, fmt.Errorf("finding %q must use follow_up_todo_id or follow_up_todo_ids, not both", id)
	}
	count := 0
	for _, value := range []string{waitTarget, done, drop, needsUser} {
		if value != "" {
			count++
		}
	}
	if len(cleaned) > 0 || followUp != "" {
		count++
	}
	if count > 1 {
		return "", nil, "", "", "", "", false, fmt.Errorf("give only one disposition for finding %q", id)
	}
	return followUp, cleaned, waitTarget, done, drop, needsUser, count == 1, nil
}

// CleanInvestigationFinding normalizes and validates one reported investigation finding.
func CleanInvestigationFinding(id, summary, next, source string, seen map[string]bool) (string, string, string, string, error) {
	id = strings.TrimSpace(id)
	summary = textfmt.Clip(textfmt.OneLine(summary), 200)
	next = textfmt.OneLine(next)
	source = textfmt.Clip(textfmt.OneLine(source), 600)
	if !ValidInvestigationFindingID(id) {
		return "", "", "", "", fmt.Errorf("a finding id must be 1–48 ASCII letters, digits, hyphens or underscores")
	}
	if seen[id] || summary == "" || next == "" || textfmt.Clip(next, 200) != next || source == "" {
		return "", "", "", "", fmt.Errorf("finding %q needs a unique id, summary, next action up to 200 characters, and source", id)
	}
	seen[id] = true
	return id, summary, next, source, nil
}
