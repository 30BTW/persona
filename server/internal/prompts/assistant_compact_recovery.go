package prompts

// RenderCompactInstructions follows the owner's configured language while preserving quoted source wording.
func RenderCompactInstructions(language string) string {
	return render("assistant/compact_instructions", struct{ Language string }{language})
}

// RecoveryEntry keeps a source reference and its exact text together under one byte budget.
type RecoveryEntry struct{ Source, Text string }
type CompactRecovery struct {
	WaitCount                     int // Before fitting entries, so truncation never implies an empty ledger.
	Language, ID, About, Unknown  string
	Waits, Active, Legacy         []RecoveryEntry
	More                          [7]int
	State, Rules, Decisions, Pins []RecoveryEntry
}

func RenderCompactRecovery(d CompactRecovery) string { return render("assistant/compact_recovery", d) }
