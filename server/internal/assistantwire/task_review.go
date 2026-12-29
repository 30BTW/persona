package assistantwire

// ReviewCheck carries a task criterion, its result and the reviewer’s evidence.
// Index is an optional one-based selector resolved before the review is recorded.
type ReviewCheck struct {
	Artifacts []CriterionArtifact `json:"artifacts,omitempty"`
	Criterion string              `json:"criterion"`
	Index     *int                `json:"index,omitempty"`
	Met       bool                `json:"met"`
	Evidence  string              `json:"evidence,omitempty"`
}

// CompositeBotMessage is the follow_up_message carried by a review option
// and saved with the corresponding decision. It has no authority on its own.
type CompositeBotMessage struct {
	Channel           string   `json:"channel"`
	Identity          string   `json:"identity"`
	Target            string   `json:"target"`
	Text              string   `json:"text"`
	PlainTextMentions []string `json:"plain_text_mentions,omitempty"`
}
