package update

import (
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/changelogwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const changelogRecentCommits = 50

var (
	changelogPrefix = lazyre.New(`(?i)^([a-z][a-z0-9_-]*)(?:\(([^)]+)\))?!?:\s*`)
	changelogRepo   = lazyre.New(`^[a-z0-9][a-z0-9-]*/[a-z0-9_.-]+$`)
	prReceiptOnly   = lazyre.New(`^\(head of PR [0-9]+\)$`)
)

func (l *DeploymentHistory) Head() string { return l.head }

// ChangesSince lists the visible changes newest first within each kind. A unique SHA prefix is accepted.
// When the boundary is unknown, only the last changelogRecentCommits commits are considered.
func (l *DeploymentHistory) ChangesSince(since string) (resolved string, changes []changelogwire.Change, truncated bool) {
	history := l.history
	// The deploy script may append old PR-head receipts after all real log entries.
	if i := slices.IndexFunc(history, func(c deploymentCommit) bool { return prReceiptOnly.MatchString(c.subject) }); i >= 0 {
		history = history[:i]
	}
	end := -1
	if prefix := commitPrefix(strings.TrimSpace(since)); prefix != "" {
		for i, c := range history {
			if !strings.HasPrefix(c.sha, prefix) {
				continue
			}
			if end != -1 {
				end = -1
				break
			}
			end = i
		}
	}
	if end < 0 {
		truncated = true
		end = min(len(history), changelogRecentCommits)
	} else {
		resolved = history[end].sha
	}

	byHead := map[string]int{}
	for n, receipt := range l.prs {
		if old := byHead[receipt.sha]; receipt.byHead && (old == 0 || n < old) {
			byHead[receipt.sha] = n
		}
	}
	_, repo, _ := strings.Cut(l.repo, "/")
	linkPRs := changelogRepo.MatchString(l.repo) && repo != "." && repo != ".."
	groups := map[changelogwire.ChangeKind][]changelogwire.Change{}
	seenPRs := map[int]bool{}
	for _, commit := range history[:end] {
		kind, title := changelogSubject(commit.subject)
		if !kind.Valid() {
			continue
		}
		number := commit.pr
		if number == 0 {
			number = byHead[commit.sha]
		}
		change := changelogwire.Change{Kind: kind, Title: title}
		if number > 0 && linkPRs {
			if seenPRs[number] {
				continue
			}
			seenPRs[number] = true
			change.PRNumber = number
			change.PRURL = "https://github.com/" + l.repo + "/pull/" + strconv.Itoa(number)
		}
		groups[kind] = append(groups[kind], change)
	}
	changes = []changelogwire.Change{}
	for _, kind := range []changelogwire.ChangeKind{changelogwire.Feature, changelogwire.Fix, changelogwire.Performance, changelogwire.Improvement} {
		changes = append(changes, groups[kind]...)
	}
	return resolved, changes, truncated
}

func changelogSubject(subject string) (changelogwire.ChangeKind, string) {
	title := strings.Join(strings.Fields(squashSubject.ReplaceAllString(subject, "")), " ")
	if title == "" {
		return "", ""
	}
	kind := changelogwire.Improvement
	if match := changelogPrefix.FindStringSubmatch(title); match != nil {
		switch strings.ToLower(match[2]) {
		case "ci", "internal", "test", "tests":
			return "", ""
		}
		switch strings.ToLower(match[1]) {
		case "feat", "feature":
			kind = changelogwire.Feature
		case "fix":
			kind = changelogwire.Fix
		case "perf":
			kind = changelogwire.Performance
		case "improve", "web", "ios", "macos", "android", "harmony", "watch", "visionos":
		default:
			return "", ""
		}
		title = title[len(match[0]):]
	} else {
		verb, _, _ := strings.Cut(strings.ToLower(title), " ")
		switch verb {
		case "add", "allow", "introduce":
			kind = changelogwire.Feature
		case "fix", "restore", "prevent":
			kind = changelogwire.Fix
		case "improve", "keep", "make", "remove", "show", "simplify", "support":
		default:
			return "", ""
		}
	}
	if title == "" {
		return "", ""
	}
	return kind, title
}
