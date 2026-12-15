package proto

// Protocol is the app <-> hub protocol's major version: it goes up only for a change an older app cannot live with
// (features cover everything finer). MinClientProtocol and MinAppBuild set the oldest client protocol and app
// build this hub accepts. Zero disables the corresponding floor.
const (
	Protocol          = 1
	MinClientProtocol = 0
	MinAppBuild       = 0
)
