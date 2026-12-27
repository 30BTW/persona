package kb

import (
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var (
	statusCheck      = lazyre.New(`(?i)\b(?:health[ -]?check|post[ -]?deploy|monitoring|status report)\b|巡检|巡檢|監視結果|探活|健康检查|心跳播报`) // i18n-ignore: archive vocabulary
	statusSuccess    = lazyre.New(`(?:检查|探活|巡检)(?:已)?通过|(?:服务|进程|状态)正常`)                                                           // i18n-ignore: machine status
	statusRevision   = lazyre.New(`(?i)\b[0-9a-f]{7,40}\b`)
	statusCounter    = lazyre.New(`(?i)\b[A-Za-z_][A-Za-z0-9_]*\s*[=:：]\s*\d+\b|\b(?:pending|errors?|failures?|alerts?|latency)\s+\d+(?:ms)?\b|\b\d+\s+(?:errors?|failures?|alerts?)\b|(?:错误|异常|失败|积压|延迟)数?\s*[:：]?\s*\d+(?:\s*ms)?|(?:零|无)(?:报错|异常|告警)`) // i18n-ignore: archive vocabulary
	statusPrefix     = lazyre.New(`^\s*[【\[][^】\]\n]{0,10}(?:巡检|探活|健康检查|心跳播报|[Hh]ealth [Cc]heck)[^】\]\n]{0,8}[】\]]`)                                                                                                                                      // i18n-ignore: archive vocabulary
	statusReadOnly   = lazyre.New(`(?i)巡[检檢](?:为|為|是)?只[读讀]|只[读讀]巡[检檢]|\bread[ -]only (?:health[ -]?check|monitoring|status report)\b`)                                                                                                                   // i18n-ignore: archive vocabulary
	statusNoRollback = lazyre.New(`(?i)未(?:执行|触发)?自动回(?:退|滚)|\bno automatic rollback\b`)                                                                                                                                                                  // i18n-ignore: archive vocabulary
	statusTime       = lazyre.New(`\b(?:[01]?[0-9]|2[0-3]):[0-5][0-9]\b`)
)

// AutomatedStatus recognizes the same machine report in a message or a
// paraphrased fact. A status word or a pasted revision alone is insufficient.
func AutomatedStatus(text string) bool {
	if !statusCheck.MatchString(text) || !statusCounter.MatchString(text) {
		return false
	}
	if statusPrefix.MatchString(text) || statusTime.MatchString(text) && statusSuccess.MatchString(text) || len(statusCounter.FindAllStringIndex(text, 2)) == 2 {
		return true
	}
	// A bare decimal ticket number is not evidence of a deployed revision.
	for _, rev := range statusRevision.FindAllString(text, -1) {
		if strings.ContainsAny(rev, "abcdefABCDEF") {
			return true
		}
	}
	// Summaries of repeated read-only checks can omit the deployed revision.
	return statusReadOnly.MatchString(text) && (statusNoRollback.MatchString(text) || len(statusTime.FindAllStringIndex(text, 2)) == 2)
}

// AutomatedDay checks one message at a time. A day is a digest-verified archive
// unit: editing individual rows would invalidate its digest on dispatch.
func AutomatedDay(chat *Chat, text string) bool {
	if chat.Kind != RuleDM || !statusCounter.MatchString(text) {
		return false
	}
	_, _, messages := dayLines(text)
	for _, msg := range messages {
		if AutomatedStatus(msg.text) {
			return true
		}
	}
	return false
}
