package assistantwire

// VoiceModels is the cached response payload from a voice extension's GET /models endpoint.
type VoiceModels struct {
	Models  []ModelChoice `json:"models"`
	Default string        `json:"default"`
}
