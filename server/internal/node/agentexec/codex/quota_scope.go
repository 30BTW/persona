package codex

// profileAgent is the Codex agent key used in the opaque quota scope.
const profileAgent = "codex"

// ProfileDirSource answers with the home of the verified Codex thread for a session id; it never
// guesses a home from the id or another source.
type ProfileDirSource struct {
	home func(sessionID string) string
}

// NewProfileDirSource binds the verified-thread home lookup.
func NewProfileDirSource(home func(sessionID string) string) ProfileDirSource {
	return ProfileDirSource{home: home}
}

// ProfileDir implements agentexec.ProfileDirSource.
func (s ProfileDirSource) ProfileDir(sessionID, agent string) (string, string, bool) {
	if agent != profileAgent {
		return "", "", false
	}
	home := ""
	if s.home != nil {
		home = s.home(sessionID)
	}
	return profileAgent, home, true
}
