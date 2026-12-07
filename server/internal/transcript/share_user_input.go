package transcript

import (
	"errors"
	"regexp"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	shareUserInputInclude = iota
	shareUserInputSkip
	shareUserInputInterrupt
	shareUserInputOmit
)

type shareUserInputResult struct {
	outcome   int
	text      string
	reason    string
	omissions []string
}

var (
	shareAgyUserRequestRe   = lazyre.New(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)
	shareAgyContextLabelRe  = lazyre.New(`(?m)^Content of persona-context://[^\s<>]+:\r?\n`)
	shareSystemReminderRe   = lazyre.New(`(?s)<system-reminder>.*?</system-reminder>`)
	shareContextPairTokenRe = lazyre.New(`(?s)<` + compat.ContextPattern() + `(?:\s+[^<>]*)?/?>|</` + compat.ContextPattern() + `\s*>`)
	shareContextDanglingRe  = lazyre.New(`</?` + compat.ContextPattern() + `(?:\s+[^<>]*)?$`)
	shareFilePairTokenRe    = lazyre.New(`(?s)<` + compat.FilePattern() + `(?:\s+[^<>]*)?/?>|</` + compat.FilePattern() + `\s*>`)
	shareFileDanglingRe     = lazyre.New(`</?` + compat.FilePattern() + `(?:\s+[^<>]*)?$`)
	shareFileStripRe        = lazyre.New(`(?s)<` + compat.FilePattern() + `\b[^>]*?/?>(?:\s*</` + compat.FilePattern() + `>)?`)
	shareViewErrPairTokenRe = lazyre.New(`(?s)<persona-view-errors(?:\s+[^<>]*)?/?>|</persona-view-errors\s*>`)
	shareViewErrDanglingRe  = lazyre.New(`</?persona-view-errors(?:\s+[^<>]*)?$`)
	shareImagesPairTokenRe  = lazyre.New(`(?s)<attached_images(?:\s+[^<>]*)?/?>|</attached_images\s*>`)
	shareImagesDanglingRe   = lazyre.New(`</?attached_images(?:\s+[^<>]*)?$`)
	shareImagesStripRe      = lazyre.New(`(?s)<attached_images>.*?</attached_images>`)
	shareImageNumStripRe    = lazyre.New(`\[Image #\d+\]\s?`)
	sharePastedCloseStripRe = lazyre.New(`</[\\/]*pasted_content(?:\s+id="[^"]*")?\s*>`)
)

func shareBalancedTags(s string, tokRe, danglingRe *regexp.Regexp) bool {
	if danglingRe.MatchString(s) {
		return false
	}
	depth := 0
	for _, loc := range tokRe.FindAllStringIndex(s, -1) {
		tok := s[loc[0]:loc[1]]
		if strings.HasPrefix(tok, "</") {
			depth--
			if depth < 0 {
				return false
			}
			continue
		}
		if strings.HasSuffix(tok, "/>") {
			continue
		}
		depth++
	}
	return depth == 0
}

func shareHasUnclosedStructuralTag(s string) bool {
	if strings.Contains(s, "-context") && !shareBalancedTags(s, shareContextPairTokenRe.Regexp(), shareContextDanglingRe.Regexp()) {
		return true
	}
	if strings.Contains(s, "-file") && !shareBalancedTags(s, shareFilePairTokenRe.Regexp(), shareFileDanglingRe.Regexp()) {
		return true
	}
	if strings.Contains(s, "persona-view-errors") && !shareBalancedTags(s, shareViewErrPairTokenRe.Regexp(), shareViewErrDanglingRe.Regexp()) {
		return true
	}
	if strings.Contains(s, "attached_images") && !shareBalancedTags(s, shareImagesPairTokenRe.Regexp(), shareImagesDanglingRe.Regexp()) {
		return true
	}
	return false
}

func isShareLocalCLICommand(trimmed string) bool {
	return strings.HasPrefix(trimmed, "<command-name>") ||
		strings.HasPrefix(trimmed, "<command-message>") ||
		strings.HasPrefix(trimmed, "<local-command-stdout>") ||
		strings.HasPrefix(trimmed, "<local-command-stderr>") ||
		strings.HasPrefix(trimmed, "<bash-input>") ||
		strings.HasPrefix(trimmed, "<bash-stdout>") ||
		strings.HasPrefix(trimmed, "<bash-stderr>")
}

// classifyAndCleanShareUserInput classifies a native runtime user input record,
// separates positively identified peer/relayed/unattended/approval/compaction
// traffic from owner-entered prompts, strips Persona model-context envelopes,
// and redacts credentials before display clipping.
func classifyAndCleanShareUserInput(raw string, isAgy bool) shareUserInputResult {
	s := raw
	if isAgy {
		if m := shareAgyUserRequestRe.FindStringSubmatch(s); m != nil {
			s = m[1]
		}
	}
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return shareUserInputResult{outcome: shareUserInputSkip}
	}
	if trimmed == "[Request interrupted by user]" || trimmed == "[Request interrupted by user for tool use]" {
		return shareUserInputResult{outcome: shareUserInputInterrupt}
	}

	s = dropTagged(caveatRe, "<local-command-caveat>", s)
	s = dropTagged(shareSystemReminderRe, "<system-reminder>", s)
	trimmed = strings.TrimSpace(s)
	if trimmed == "" || isShareLocalCLICommand(trimmed) {
		return shareUserInputResult{outcome: shareUserInputSkip}
	}

	// Positively identified non-owner or automated inputs stay omitted under explicit reasons.
	if strings.HasPrefix(trimmed, "<CONTEXT_SUMMARY>") {
		return shareUserInputResult{outcome: shareUserInputOmit, reason: "compaction_summary"}
	}
	if strings.HasPrefix(trimmed, "<task-notification>") ||
		strings.HasPrefix(trimmed, queuedNoticePrefix) ||
		prompts.IsSuperviseRound(trimmed) {
		return shareUserInputResult{outcome: shareUserInputOmit, reason: "unattended_turn"}
	}
	if _, ok := codexHeartbeatPrompt(trimmed); ok {
		return shareUserInputResult{outcome: shareUserInputOmit, reason: "unattended_turn"}
	}
	if strings.Contains(trimmed, "<persona-approval-result") || strings.Contains(trimmed, "<persona-action") {
		return shareUserInputResult{outcome: shareUserInputOmit, reason: "card_or_approval"}
	}
	if _, _, ok := CrossSession(trimmed); ok || teammateRe.MatchString(trimmed) {
		return shareUserInputResult{outcome: shareUserInputOmit, reason: "relayed_turn"}
	}
	if prompts.ParseRelaySource(trimmed) != nil || prompts.ParseRelayQuoteID(trimmed) != "" || prompts.IsSideConversation(trimmed) {
		return shareUserInputResult{outcome: shareUserInputOmit, reason: "relayed_turn"}
	}
	if envelopes := paseoEnvelopes(trimmed); len(envelopes) > 0 {
		allUser := true
		hasRelayed := false
		var userBodies []string
		for _, env := range envelopes {
			switch env.kind {
			case "user-message":
				if body := strings.TrimSpace(env.body); body != "" {
					userBodies = append(userBodies, body)
				}
			case "agent-message", "agent-notification":
				allUser = false
				hasRelayed = true
			default:
				allUser = false
			}
		}
		if !allUser {
			if hasRelayed {
				return shareUserInputResult{outcome: shareUserInputOmit, reason: "relayed_turn"}
			}
			return shareUserInputResult{outcome: shareUserInputOmit, reason: "unattended_turn"}
		}
		s = strings.Join(userBodies, "\n\n")
		trimmed = strings.TrimSpace(s)
		if trimmed == "" {
			return shareUserInputResult{outcome: shareUserInputSkip}
		}
	}

	// Fail closed on unclosed/truncated Persona structural envelopes rather than leaking context.
	if shareHasUnclosedStructuralTag(s) {
		return shareUserInputResult{outcome: shareUserInputOmit, reason: "component_incomplete"}
	}

	var strippedOmissions []string
	if strings.Contains(s, "<persona-view-errors") {
		replaced := ViewErrorsRe.Regexp().ReplaceAllString(s, "")
		if replaced != s {
			strippedOmissions = append(strippedOmissions, "context_snapshot")
			s = replaced
		}
	}
	if blocks := compat.FindContextBlocks(s); len(blocks) > 0 {
		var out strings.Builder
		out.Grow(len(s))
		prev := 0
		for _, b := range blocks {
			if b.Start() < prev {
				continue
			}
			before := s[prev:b.Start()]
			if isAgy && strings.Contains(before, "persona-context://") {
				if loc := shareAgyContextLabelRe.FindAllStringIndex(before, -1); len(loc) > 0 && loc[len(loc)-1][1] == len(before) {
					before = before[:loc[len(loc)-1][0]]
				}
			}
			out.WriteString(before)
			if strings.TrimSpace(b.Attrs()) == "" {
				strippedOmissions = append(strippedOmissions, "context_snapshot")
			} else {
				strippedOmissions = append(strippedOmissions, "forwarded_content")
			}
			end := b.End()
			for end < len(s) && (s[end] == ' ' || s[end] == '\t' || s[end] == '\n' || s[end] == '\r') {
				end++
			}
			prev = end
		}
		out.WriteString(s[prev:])
		s = out.String()
	}
	if replaced := shareFileStripRe.Regexp().ReplaceAllString(s, ""); replaced != s {
		strippedOmissions = append(strippedOmissions, "forwarded_content")
		s = replaced
	}
	if replaced := shareImagesStripRe.Regexp().ReplaceAllString(s, ""); replaced != s {
		strippedOmissions = append(strippedOmissions, "forwarded_content")
		s = replaced
	}
	if replaced := shareImageNumStripRe.Regexp().ReplaceAllString(s, ""); replaced != s {
		strippedOmissions = append(strippedOmissions, "forwarded_content")
		s = replaced
	}

	s = dropTagged(pastedRe, "pasted_content", s)
	s = dropTagged(sharePastedCloseStripRe, "pasted_content", s)
	s = WithoutInlineReferenceAnchors(s)
	s = strings.TrimSpace(s)
	if s == "" {
		if len(strippedOmissions) > 0 {
			return shareUserInputResult{outcome: shareUserInputOmit, reason: strippedOmissions[0]}
		}
		return shareUserInputResult{outcome: shareUserInputSkip}
	}

	clean, err := SanitizeShareText(s)
	if err != nil {
		return shareUserInputResult{outcome: shareUserInputOmit, reason: "component_limit"}
	}
	clean = strings.TrimSpace(clean)
	if clean == "" {
		return shareUserInputResult{outcome: shareUserInputSkip}
	}
	return shareUserInputResult{
		outcome:   shareUserInputInclude,
		text:      ShareDisplayText(clean),
		omissions: strippedOmissions,
	}
}

func shareArgSanitizeOmission(err error) string {
	if errors.Is(err, ErrShareComponentLimit) {
		return "component_limit"
	}
	return "component_incomplete"
}
