package prompts

// The weekly review's model prompts (internal/modules/weekly-review, docs/assistant/weekly-review.md): a day's digest
// and the review's highlights, next steps and spoken scripts (the evidence goes in the user message as JSON the module
// builds; these are the instructions), and the first message of the review meeting's call conversation.

// WeeklyReviewPrompt carries the owner's language name for the answer (`English`, `日本語`; empty for Simplified
// Chinese). It is the prompt-rendering input only; the wire contract is the generated
// assistantwire.WeeklyReview type in schema/wire/weekly-review.schema.json.
type WeeklyReviewPrompt struct {
	Language  string
	Assistant string // what the owner calls the assistant (the narrative's speaker); "" is Persona
}

// RenderWeeklyReviewDigest is the system prompt of one day's digest.
func RenderWeeklyReviewDigest(data WeeklyReviewPrompt) string {
	return render("assistant/weekly_review_digest", data)
}

// RenderWeeklyReviewNarrative is the system prompt of the review's highlights, next steps and scripts.
func RenderWeeklyReviewNarrative(data WeeklyReviewPrompt) string {
	return render("assistant/weekly_review_narrative", data)
}

// WeeklyReviewMeetingBrief is the first message of a weekly review meeting's call conversation (#19127): the review as
// the call walks through it, so the owner's questions during the call are answered from it. Title and Period name the
// review; each page carries its title, lead, spoken script and items as the review shows them.
type WeeklyReviewMeetingBrief struct {
	Language  string
	Assistant string // what the owner calls the assistant; "" is Persona
	Title     string
	Period    string
	Pages     []WeeklyReviewMeetingBriefPage
}

// WeeklyReviewMeetingBriefPage is one page of the review in WeeklyReviewMeetingBrief; each item is one line ("text:
// detail").
type WeeklyReviewMeetingBriefPage struct {
	Title, Lead, Script string
	Items               []string
}

// RenderWeeklyReviewMeetingBrief is the review meeting conversation's first message.
func RenderWeeklyReviewMeetingBrief(data WeeklyReviewMeetingBrief) string {
	return render("assistant/weekly_review_meeting", data)
}
