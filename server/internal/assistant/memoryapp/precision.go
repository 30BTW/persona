package memoryapp

// inferredMarker marks a synthesized observation for the model without naming
// its internal source coordinates. It is model-facing data, not user UI copy.
const inferredMarker = "[Inferred summary, not a verbatim quote] "

// PromptText is the entry text as it reaches a model prompt. Inferred records
// carry a short content-kind marker; SourceRefs remain available structurally
// for authorization and the UI, never embedded in the text.
func (e Entry) PromptText(lang string) string {
	text := e.Guarded(lang)
	if e.record.Observation {
		text = inferredMarker + text
	}
	return text
}

// HasFactSubject rules out filler and one incidental keyword.
func HasFactSubject(query string) bool { return len(sceneTerms(query)) >= relevantTerms }
