package hooks

// approvalContextMaxRunes bounds the permission-card background text.
const approvalContextMaxRunes = 1200

// ApprovalContextText is the assistant explanation attached to a permission card as its background. It keeps more of
// the message than the one-line preview (the card folds the rest), but stays bounded for the wire and store.
func ApprovalContextText(last string) string {
	return Snippet(last, approvalContextMaxRunes)
}
