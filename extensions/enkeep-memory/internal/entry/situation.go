package entry

import (
	"regexp"
	"strings"
)

// An opening reference to a previous case has no antecedent in a standalone entry.
var situationReference = regexp.MustCompile(`(?i)^(?:(?:in|under|for)\s+(?:(?:this|that|these|those|such)(?:\s+an?)?)\s+(?:cases?|situations?|circumstances?|scenarios?)\b|在?(?:(?:这|那|此)(?:种|类|些)?|上述|同样的)(?:场合|情况|情形|情境|场景)(?:的时候|下|中|时|里)?)`)

// ContextualText attaches a stored condition when text starts with a dangling reference.
// A condition that is itself a dangling reference supplies no context.
func ContextualText(text, situation string) (string, bool) {
	line := strings.TrimLeft(strings.TrimSpace(text), " -*_\t\"'“‘「『>•")
	prefix := situationReference.FindStringIndex(line)
	if prefix == nil {
		return text, true
	}
	situation = strings.TrimSpace(situation)
	condition := strings.TrimLeft(situation, " -*_\t\"'“‘「『>•")
	rest := strings.TrimLeft(line[prefix[1]:], " \t\r\n,，:：、—-")
	if condition == "" || situationReference.MatchString(condition) || rest == "" || situationReference.MatchString(rest) {
		return "", false
	}
	return strings.TrimRight(situation, " \t,，:：。.") + " — " + rest, true
}
