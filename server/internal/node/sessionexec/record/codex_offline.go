package record

import "github.com/nwverse/persona/server/internal/proto"

// CodexRestoreCheck is the current-row eligibility evidence for reusing an
// offline Codex assistant directory. Every field is a value the root record
// keeps; the rule stays here so callers cannot drift apart on what makes a
// session restorable.
type CodexRestoreCheck struct {
	pane             string
	personaTab       bool
	orcaTerminal     bool
	orcaWorkspace    bool
	runtimeAssistant bool
	engineRuntime    string
	launchTranscript string
	remoteAgent      bool
	externalResume   bool
	isSubagent       bool
	segmentRetired   bool
	sideOf           string
	roundForkOf      string
	launcher         string
}

// NewCodexRestoreCheck collects the row fields the eligibility rule reads.
func NewCodexRestoreCheck(pane string, personaTab, orcaTerminal, orcaWorkspace, runtimeAssistant bool,
	engineRuntime, launchTranscript string, remoteAgent, externalResume, isSubagent, segmentRetired bool,
	sideOf, roundForkOf, launcher string) CodexRestoreCheck {
	return CodexRestoreCheck{
		pane: pane, personaTab: personaTab, orcaTerminal: orcaTerminal, orcaWorkspace: orcaWorkspace,
		runtimeAssistant: runtimeAssistant, engineRuntime: engineRuntime, launchTranscript: launchTranscript,
		remoteAgent: remoteAgent, externalResume: externalResume, isSubagent: isSubagent,
		segmentRetired: segmentRetired, sideOf: sideOf, roundForkOf: roundForkOf, launcher: launcher,
	}
}

// Allows reports whether the row may reuse an offline Codex assistant directory.
func (c CodexRestoreCheck) Allows() bool {
	return c.pane == "" && !c.personaTab && !c.orcaTerminal && !c.orcaWorkspace &&
		!c.runtimeAssistant && c.engineRuntime == "" && c.launchTranscript == "" && !c.remoteAgent &&
		!c.externalResume && !c.isSubagent && !c.segmentRetired && c.sideOf == "" &&
		c.roundForkOf == "" && !proto.IsExternalLauncher(c.launcher)
}
