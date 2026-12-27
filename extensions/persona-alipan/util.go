package main

import "strings"

// clip truncates a string for model-visible messages.
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…[truncated]"
}

// safeErr redacts transport/response material before clipping into a
// model-visible failure message.
func safeErr(err error, n int) string {
	if err == nil {
		return ""
	}
	return clip(redactOutput(err.Error()), n)
}

// safeText redacts free-form text before clipping (paths, targets, summaries).
func safeText(s string, n int) string {
	return clip(redactOutput(s), n)
}
