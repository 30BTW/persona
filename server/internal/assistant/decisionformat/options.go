package decisionformat

import "github.com/nwverse/persona/server/internal/assistantwire"

// FullOptionLeadsToSlice chooses a full-length option explanation when present, else the short stored one.
func FullOptionLeadsToSlice(options []assistantwire.TodoDecisionOption, full []string, idx int) string {
	if idx >= 0 && idx < len(full) && full[idx] != "" {
		return full[idx]
	}
	if idx >= 0 && idx < len(options) {
		return options[idx].LeadsTo
	}
	return ""
}

// HasOptionLeadsOverflow reports whether any option has a separately stored full-length explanation.
func HasOptionLeadsOverflow(full []string) bool {
	for _, value := range full {
		if value != "" {
			return true
		}
	}
	return false
}

// FullDecisionOptions returns options with their full explanations, leaving stored short options untouched.
func FullDecisionOptions(options []assistantwire.TodoDecisionOption, full []string) []assistantwire.TodoDecisionOption {
	if len(options) == 0 {
		return nil
	}
	if !HasOptionLeadsOverflow(full) {
		return options
	}
	out := make([]assistantwire.TodoDecisionOption, len(options))
	for i, option := range options {
		option.LeadsTo = FullOptionLeadsToSlice(options, full, i)
		out[i] = option
	}
	return out
}
