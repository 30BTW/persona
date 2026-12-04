package prompts

// WebBundleReview is the system instruction for one restricted review. The
// sealed page is sent as a separate user message containing only JSON data.
type WebBundleReview struct{ Language string }

func RenderWebBundleReview(p WebBundleReview) string { return render("assistant/web_bundle_review", p) }
