package prompts

// RenderUnconfirmedAnswer warns the main conversation before showing a possibly delivered answer.
func RenderUnconfirmedAnswer(answer string) string {
	return render("assistant/answer_unconfirmed", answer)
}
