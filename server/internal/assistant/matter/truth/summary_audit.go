package truth

import (
	"regexp"
	"sync/atomic"
)

var unsupported atomic.Uint64
var ownerClaim = regexp.MustCompile(`(?i)(waiting (?:on|for) (?:the )?(?:user|owner)|等(?:待)?用户|用户待确认|ユーザー待ち)\s*[:：]?\s*([^\n]*)`) // i18n-ignore: Match multilingual summary input verbatim.
var empty = regexp.MustCompile(`(?i)^(none|无|なし|0)[.。 ]*$`)                                                                       // i18n-ignore: Match multilingual summary input verbatim.

// AuditSummary counts suspect segment summaries without logging their contents.
func (p Projection) AuditSummary(summary string, logf func(string, ...any)) {
	if logf == nil || !p.Complete() || len(p.cards) != 0 {
		return
	}
	for _, m := range ownerClaim.FindAllStringSubmatch(summary, -1) {
		if !empty.MatchString(m[2]) {
			logf("event=unsupported_owner_wait source=segment_summary mode=shadow count=%d", unsupported.Add(1))
			return
		}
	}
}
