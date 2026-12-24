package supervisepure

// RepeatedIncompleteStop reports whether an idle stop has repeated enough rounds to warrant a
// bounded drift re-check. A single round stays quiet; two or more rounds of unfinished stops
// trigger the repeated_incomplete_stop drift audit.
func RepeatedIncompleteStop(round int) bool {
	return round >= 2
}
