package promptprofile

// The direct prompt profile (docs/assistant/assistant.md "Prompt profiles") is an independent setting
// (assistant.prompt_direct, default false): it activates only when the owner explicitly stores true, under any
// permission or orchestration tier. Only the manager decides it and tells the node on assistant.prepare.
const (
	// ProfileDirect is what assistant.prepare's prompt_profile carries to the node for the direct profile.
	ProfileDirect = "direct"
	// ProfileStandard is what assistant.prepare's prompt_profile carries when keeping .persona-supervision.md
	// readable for already-frozen conversations without enabling the direct profile or guided slim pointer for new ones.
	ProfileStandard = "standard"
)

// ProfileFor returns the assistant.prepare prompt_profile value for the current settings:
// "direct" for the direct profile, "" for slim guided instructions (enabling the guided main pointer),
// and "standard" when neither is active so the node still updates .persona-supervision.md without shortening new chats.
func ProfileFor(direct, guidedSlim bool) string {
	switch {
	case direct:
		return ProfileDirect
	case guidedSlim:
		return ""
	default:
		return ProfileStandard
	}
}
