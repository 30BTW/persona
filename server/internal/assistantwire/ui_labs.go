package assistantwire

// UILabs advertises support with null until a device saves an explicit choice.
// Older managers omit the field, so clients can keep using browser preferences.
type UILabs struct {
	FocusedDirections *bool `json:"focused_directions"`
}
