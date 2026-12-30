package curate

import (
	"regexp"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func itemPastDeadline(it *store.Item, today string) bool {
	return it.Class == store.Fact && it.Kind == "commitment" && !it.Pinned &&
		entry.PastDeadlineGrace(entry.CommitmentDueDate(it.Claim), today)
}

// Age the legacy items while their sidecar is already open for the daily pass.
func (c *Curator) ageItemCommitments(today string, run *store.Run) {
	for id, it := range c.St.S.Items {
		if (it.Status == "active" || it.Status == "candidate" || it.Status == "stale") && itemPastDeadline(it, today) {
			c.St.MutateItems()[id].Status = "dormant"
			run.Counts["status_dormant"]++
		}
	}
}

var (
	itemStatusSuffix = regexp.MustCompile(`(?i)(?:\b(pending|open|in[ _-]progress|in review|approved|done|completed|merged|closed)|待审批|待处理|进行中|审批中|审核中|已通过|已完成|已合并|已关闭)$`)
	itemStatusVerb   = regexp.MustCompile(`(?i)(?:\b(?:is|was|has been|is now|was marked|moved to)|状态(?:为|是))\s*$`)
	itemNegation     = regexp.MustCompile(`(?i)(?:\b(?:not|never|no longer)|未|未被|不是|没有|尚未|不再)\s*$`)
)

func itemStatusClaim(it *store.Item) (subject string, stage int) {
	if it.Class != store.Fact || it.Kind != "status" {
		return "", 0
	}
	claim := strings.TrimRight(strings.TrimSpace(it.Claim), "。.!！")
	match := itemStatusSuffix.FindStringIndex(claim)
	if match == nil {
		return "", 0
	}
	head := strings.TrimRight(claim[:match[0]], " \t:：,，")
	if itemNegation.MatchString(head) {
		return "", 0
	}
	stage = 3
	switch norm.Q(claim[match[0]:]) {
	case "pending", "open", "待审批", "待处理":
		stage = 1
	case "inprogress", "inreview", "进行中", "审批中", "审核中":
		stage = 2
	}
	return norm.Q(itemStatusVerb.ReplaceAllString(head, "")), stage
}

func itemStatusPrecedes(early, late *store.Item) bool {
	oldDay, newDay := early.LastSeen, late.FirstSeen
	if claimRereadValidDay(early.When) && claimRereadValidDay(late.When) {
		oldDay, newDay = early.When, late.When
	}
	if !claimRereadValidDay(oldDay) || !claimRereadValidDay(newDay) || oldDay > newDay {
		return false
	}
	if oldDay < newDay {
		return true
	}
	ordered := false
	for _, prev := range early.Evidence {
		for _, next := range late.Evidence {
			if prev.Chat != "" && prev.Chat == next.Chat && prev.Day == oldDay && next.Day == newDay &&
				prev.N > 0 && next.N > 0 {
				if prev.N >= next.N {
					return false
				}
				ordered = true
			}
		}
	}
	return ordered
}

func itemStatusProgresses(from, to *store.Item) bool {
	a, before := itemStatusClaim(from)
	b, after := itemStatusClaim(to)
	if before > after {
		from, to = to, from
		before, after = after, before
	}
	return a != "" && a == b && before < after &&
		norm.Q(from.About) == norm.Q(to.About) && norm.Q(from.Scope) == norm.Q(to.Scope) &&
		itemStatusPrecedes(from, to)
}
