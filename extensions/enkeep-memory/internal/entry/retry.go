package entry

import (
	"regexp"
	"strings"
)

const ToolErrorFlagPrefix = "tool_error:"

// ToolErrorKey returns the signature recorded from an observed tool failure.
func ToolErrorKey(e *Entry) string {
	if e.Facet == Tools {
		for _, flag := range e.Flags {
			if key, ok := strings.CutPrefix(flag, ToolErrorFlagPrefix); ok {
				return key
			}
		}
	}
	return ""
}

const FlagVerifiedUnchangedRetry = "verified_unchanged_retry"

// Match affirmative retry claims in the extraction languages, including a bare retry offered as the entire fix.
var unchangedRetry = regexp.MustCompile(`(?i)` +
	`\b(?:just|simply|merely)\s+(?:retry|re-?run|repeat|try again)|` +
	`\b(?:retry|re-?run|repeat|resubmit|reissue|try again)\b.{0,60}\b(?:unchanged|identical|same|verbatim|as[ -]is|without (?:any )?(?:edit|modif|chang)\w*)\b|` +
	`\b(?:same|unchanged|identical)\b.{0,45}\b(?:again|retry|works?|succeed\w*)\b|` +
	`(?:原样|原封不动|相同参数|同样.{0,4}参数|不(?:改|变).{0,5}参数|直接|只需).{0,10}(?:重试|再试|重跑|再执行|再调用)|` +
	`(?:重试|再试)(?:一下|一次)?(?:即可|就能|便可)|(?:そのまま|同じ引数で|変更せず).{0,10}(?:再試行|リトライ|再実行)`)

var negatedRetry = regexp.MustCompile(`(?i)(?:\b(?:never|avoid|do not|don't|must not)|不要|不能|禁止|避免)\s*$`)

// UnchangedRetryAdvice checks all instruction fields emitted by extraction, including the impact action.

func UnchangedRetryAdvice(e *Entry) bool {
	for _, s := range []string{e.Text, e.Fix, e.Pitfall, e.Choice, e.Situation, e.Why, e.Exception, e.Impact.Action} {
		if RetryInstruction(s) {
			return true
		}
	}
	return false
}

// RetryInstruction checks one instruction, including an exit rewrite.
func RetryInstruction(s string) bool {
	switch strings.Trim(strings.ToLower(strings.TrimSpace(s)), ".。!") {
	case "retry", "try again", "重试", "重试一次", "再试一次", "再試行", "リトライ":
		return true
	}
	for _, loc := range unchangedRetry.FindAllStringIndex(s, -1) {
		if !negatedRetry.MatchString(s[:loc[0]]) {
			return true
		}
	}
	return false
}
