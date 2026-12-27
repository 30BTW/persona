package meetingprompts

import (
	"bytes"
	_ "embed"
	"strings"
	"text/template"
	"unicode/utf8"
)

// roomArtifactFile is server/internal/prompts/meeting's, word for word.
//
//go:embed room_artifact.md
var roomArtifactFile string

var roomArtifactTmpl = template.Must(template.New("room_artifact.md").Funcs(template.FuncMap{"attr": attr, "ctx": contextBody}).
	Option("missingkey=zero").Parse(roomArtifactFile))

// artifactRunes is how much of a document's text its message holds; the meeting_artifacts tool has the whole.
const artifactRunes = 6000

type artifact struct {
	Lang               string
	N                  int
	Kind, Source, At   string
	Sharer, Title, URL string
	Content            string
	Caption, Note      string
	UnreadableReason   string
	Updated            bool // an earlier version went into the room
	Truncated          bool
}

// Artifact is a document, link, file or picture shared in the meeting, for its room (meeting/room_artifact).
type Artifact = artifact

// RenderArtifact renders meeting/room_artifact, a long text cut.
func RenderArtifact(a Artifact) string {
	if utf8.RuneCountInString(a.Content) > artifactRunes {
		a.Content, a.Truncated = string([]rune(a.Content)[:artifactRunes-1])+"…", true
	}
	var b bytes.Buffer
	if err := roomArtifactTmpl.Execute(&b, a); err != nil {
		return ""
	}
	return strings.TrimRight(b.String(), "\n")
}
