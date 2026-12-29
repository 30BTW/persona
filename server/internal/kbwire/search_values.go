package kbwire

// Like EngineState, these string types retain newer spellings on the wire.
// Known maps missing and unrecognized values to the explicit zero case for decisions.

// ProjectStatus is a project's lifecycle state. Merged projects are hidden from lists.
type ProjectStatus string

const (
	ProjectStatusUnknown ProjectStatus = ""
	ProjectStatusActive  ProjectStatus = "active"
	ProjectStatusPaused  ProjectStatus = "paused"
	ProjectStatusDone    ProjectStatus = "done"
	ProjectStatusIgnored ProjectStatus = "ignored"
	ProjectStatusMerged  ProjectStatus = "merged"
)

func (s ProjectStatus) Known() ProjectStatus {
	switch s {
	case ProjectStatusActive, ProjectStatusPaused, ProjectStatusDone, ProjectStatusIgnored, ProjectStatusMerged:
		return s
	default:
		return ProjectStatusUnknown
	}
}

// CitationKind identifies the entry to open. Extra notes have no entry kind.
type CitationKind string

const (
	CitationKindUnknown   CitationKind = ""
	CitationKindProject   CitationKind = "projects"
	CitationKindChat      CitationKind = "chats"
	CitationKindPerson    CitationKind = "people"
	CitationKindDoc       CitationKind = "docs"
	CitationKindMeeting   CitationKind = "meetings"
	CitationKindEvent     CitationKind = "events"
	CitationKindRecording CitationKind = "recordings"
	CitationKindTopic     CitationKind = "topics"
)

func (k CitationKind) Known() CitationKind {
	switch k {
	case CitationKindProject, CitationKindChat, CitationKindPerson, CitationKindDoc,
		CitationKindMeeting, CitationKindEvent, CitationKindRecording, CitationKindTopic:
		return k
	default:
		return CitationKindUnknown
	}
}

// CitationLayer distinguishes primary records from curated summaries and logs.
type CitationLayer string

const (
	CitationLayerUnknown  CitationLayer = ""
	CitationLayerOriginal CitationLayer = "original"
	CitationLayerDerived  CitationLayer = "derived"
)

func (l CitationLayer) Known() CitationLayer {
	switch l {
	case CitationLayerOriginal, CitationLayerDerived:
		return l
	default:
		return CitationLayerUnknown
	}
}
