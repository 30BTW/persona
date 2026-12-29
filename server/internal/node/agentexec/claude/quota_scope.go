package claude

import (
	"path/filepath"

	"github.com/nwverse/persona/server/internal/tokenuse"
)

// ProfileDirSource resolves a Claude session's profile directory from its own transcript: the
// parent of the transcript's projects directory. Old rows with an empty agent name are Claude too.
type ProfileDirSource struct {
	transcript func(sessionID string) string
}

// NewProfileDirSource binds the session-id transcript lookup.
func NewProfileDirSource(transcript func(sessionID string) string) ProfileDirSource {
	return ProfileDirSource{transcript: transcript}
}

// ProfileDir implements agentexec.ProfileDirSource.
func (s ProfileDirSource) ProfileDir(sessionID, agent string) (string, string, bool) {
	if agent != "" && agent != tokenuse.Claude {
		return "", "", false
	}
	path := ""
	if s.transcript != nil {
		path = s.transcript(sessionID)
	}
	if path == "" {
		return tokenuse.Claude, "", true
	}
	projects := filepath.Dir(filepath.Dir(path))
	if filepath.Base(projects) != "projects" {
		return tokenuse.Claude, "", true
	}
	return tokenuse.Claude, filepath.Dir(projects), true
}
