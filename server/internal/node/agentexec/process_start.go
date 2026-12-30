package agentexec

import (
	"io"
	"os/exec"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ProcessStart is what one assistant CLI process was started with, and what a node that takes a running one over reads
// back from its handover record. The process's own state begins from it; nothing here says what the process does later.
type ProcessStart struct {
	ID                   SessionID
	Agent, Launcher, Cwd string
	Cmd                  *exec.Cmd
	Stdin                io.WriteCloser
	PIDStart             string // the start mark of its pid, "" where the system does not tell
	Born, LastActive     time.Time

	Mode, Effort string // what its start flags already set; Effort "" is not confirmed yet
	CanBypass    bool   // only a process started in bypass mode can switch to it
	FixedEffort  string // a launcher or settings override of the effort

	Fingerprint, ProcKey   string
	CatalogDigest          string
	MCPRevision            string
	NoAskSkills, NoAsk     string
	CodexRoutine           string
	WritePolicy            proto.AssistantWriteBoundary
	Categories             string
	CategoriesKnown        bool
	CategoriesFile         string
	Origin                 string
	Guest, Visitor, Direct bool
	CompactIdleAt          int
	DeclaredWindow         int
	Endpoint               string // where its requests go, "" for Anthropic's own API
	ToolSearchEnv          string
	ToolSearchOff          bool
	Round, RequireInit     bool
	ToolSet                string
	TUI                    bool
	TUINote, InputJournal  string
	InputLaunch            string // the bridge launch that owns inputs written to stdin
	PromptSuggestions      bool   // headless Claude started with --prompt-suggestions (native_suggestion.go)

	// How long a control request and the start before the first one may take; 0 for the usual time.
	ControlWait, StartupWait time.Duration
}

// ProcessRun is where a running assistant process stands: what a node that takes it over needs besides ProcessStart.
type ProcessRun struct {
	Busy, Interrupted, FinalMessage bool
	Context                         int
	ParentTextAt                    time.Time
	Partial                         string // the text of the message being written
	Tasks                           []string
	TasksObserved                   bool
	// What only a Claude Code process's lines tell.
	InitSeen, Lifecycle, CategoriesLive bool
	ClaudeVersion, ReplyModel           string
}

// VisitorID is the conversation a visitor's app-server connection answers for.
type VisitorID string

// CodexLink is what one app-server connection begins from: its keys and the source of a resume at a start, and where its
// thread stood besides when a node takes a running one over.
type CodexLink struct {
	Key                                  string // what the persona MCP server reports as its session until the thread exists
	VisitorID                            VisitorID
	MemDir                               string
	ResumeHome, ResumeThread, ResumePath string

	Thread, Turn, EndedTurn string
	NextID                  int64 // the last id a request of the node's had
	Files                   map[string][]string
	SpeedModel, ServiceTier string
	RefuseAsks              bool
	// The submission a Send now steered whose removal from the queue is not confirmed yet.
	SendNowSubmission, SendNowMessage string
	SendNowUnknown                    bool // whether its steer arrived is not known either
}
