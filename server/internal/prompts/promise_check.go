package prompts

// RenderPromiseCheckReminder is an advisory, never a tool authorization.
func RenderPromiseCheckReminder(language string) string {
	return render("agents/promise_check", struct{ Language string }{language})
}
