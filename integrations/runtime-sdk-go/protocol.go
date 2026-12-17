package runtimesdk

import "encoding/json"

// ProtocolVersion is the runtime.sock wire protocol version.
const ProtocolVersion = 1

// Well-known node feature flags advertised in runtime.hello replies.
const (
	FeatureDriverSPI       = "driver_spi"
	FeaturePreferRunning   = "prefer_running"
	FeatureResumeArgv      = "resume_argv"
	FeatureHandover        = "handover"
	FeatureTranscript      = "transcript"
	FeatureLaunchers       = "launchers"
	FeatureStartParams     = "start_params"
	FeatureModes           = "modes"
	FeatureResume          = "resume"
	FeatureWorkspaces      = "workspaces"
	FeatureUsage           = "usage"
	FeatureUsageWindows    = "usage_windows"
	FeatureSessionLive     = "session_live"
	FeatureKeepSessions    = "keep_sessions"
	FeatureRuntimePools    = "runtime_pools"
	FeatureInput           = "input"
	FeatureLeaderTools     = "leader_tools"
	FeatureA2AMCP          = "a2a_mcp"
	FeatureAssistantPIDs   = "assistant_pids"
	FeatureCodexClaims     = "codex_claims"
	FeatureAgyConversation = "agy_conversation"
)

// Standard runtime.sock RPC method names (dot-delimited).
const (
	MethodRuntimeHello      = "runtime.hello"
	MethodRuntimePackage    = "runtime.package"
	MethodSessionStart      = "session.start"
	MethodSessionSend       = "session.send"
	MethodSessionSendUnseen = "session.send_unseen"
	MethodSessionItems      = "session.items"
	MethodSessionItem       = "session.item"
	MethodSessionImage      = "session.image"
	MethodSessionWatch      = "session.watch"
	MethodSessionUnwatch    = "session.unwatch"
	MethodSessionInterrupt  = "session.interrupt"
	MethodSessionRename     = "session.rename"
	MethodSessionClose      = "session.close"
	MethodSessionModes      = "session.modes"
	MethodSessionSeen       = "session.seen"
	MethodSessionArchive    = "session.archive"
	MethodSessionUnarchive  = "session.unarchive"
	MethodSessionRewind     = "session.rewind"
	MethodSessionFork       = "session.fork"
	MethodSessionsHistory   = "sessions.history"

	// Optional driver.* SPI methods (negotiated via features: ["driver_spi"] and caps.driver_spi).
	MethodDriverDescriptor = "driver.descriptor"
	MethodDriverHealth     = "driver.health"
	MethodDriverModels     = "driver.models"
	MethodDriverInvoke     = "driver.invoke"
	MethodDriverTakeover   = "driver.takeover"
)

// Standard runtime.sock one-way event names (dot-delimited).
const (
	EventRPCCancel               = "rpc.cancel"
	EventRuntimeSessions         = "runtime.sessions"
	EventRuntimeLaunchers        = "runtime.launchers"
	EventRuntimeHub              = "runtime.hub"
	EventRuntimeDriven           = "runtime.driven"
	EventRuntimeKeep             = "runtime.keep"
	EventSessionItems            = "session.items"
	EventSessionDelta            = "session.delta"
	EventDriverDescriptorChanged = "driver.descriptor.changed"
)

// wireFrame is the JSON-lines envelope shared with personad's internal/rpc.
type wireFrame struct {
	ID     string          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Event  string          `json:"event,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *RPCError       `json:"error,omitempty"`
}

// CancelEvent is the payload of an rpc.cancel notification.
type CancelEvent struct {
	ID string `json:"id"`
}

// HelloRequest is the runtime → node payload for runtime.hello.
type HelloRequest struct {
	Runtime          string            `json:"runtime"`
	Name             string            `json:"name,omitempty"`
	Agent            string            `json:"agent,omitempty"`
	Version          string            `json:"version,omitempty"`
	Instance         string            `json:"instance,omitempty"`
	CompanionSource  string            `json:"companion_source,omitempty"`
	CompanionHash    string            `json:"companion_hash,omitempty"`
	CompanionVersion string            `json:"companion_version,omitempty"`
	DataDir          string            `json:"data_dir,omitempty"`
	Launcher         string            `json:"launcher,omitempty"`
	LauncherModel    string            `json:"launcher_model,omitempty"`
	Launchers        []HelloLauncher   `json:"launchers,omitempty"`
	HostPIDs         []int             `json:"host_pids,omitempty"`
	Package          *HelloPackage     `json:"package,omitempty"`
	Caps             HelloCaps         `json:"caps"`
	Driver           *DriverDescriptor `json:"driver,omitempty"`
	CodexClaims      []CodexClaim      `json:"codex_claims,omitempty"`
}

// HelloPackage identifies the runtime code package for auto-update negotiation.
type HelloPackage struct {
	Name string `json:"name"`
	Hash string `json:"hash"`
}

// HelloLauncher describes a launcher advertised in runtime.hello or runtime.launchers.
type HelloLauncher struct {
	Name            string                 `json:"name"`
	Model           string                 `json:"model,omitempty"`
	Agent           string                 `json:"agent,omitempty"`
	Models          []string               `json:"models,omitempty"`
	PromptOptional  bool                   `json:"prompt_optional,omitempty"`
	AutoAccept      bool                   `json:"auto_accept,omitempty"`
	DisplayName     string                 `json:"display_name,omitempty"`
	PermissionModes []DriverPermissionMode `json:"permission_modes,omitempty"`
	AssistantFor    string                 `json:"assistant_for,omitempty"`
}

// CodexClaim names a Codex app-server instance served by a local runtime.
type CodexClaim struct {
	Home     string `json:"home,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
}

// HelloCaps declares the operations supported by the runtime connection.
type HelloCaps struct {
	Start                    bool `json:"start"`
	Send                     bool `json:"send"`
	Steer                    bool `json:"steer,omitempty"`
	Interrupt                bool `json:"interrupt"`
	Rename                   bool `json:"rename"`
	Close                    bool `json:"close"`
	Rewind                   bool `json:"rewind,omitempty"`
	Fork                     bool `json:"fork,omitempty"`
	Input                    bool `json:"input,omitempty"`
	QueueEdit                bool `json:"queue_edit,omitempty"`
	QueueSendNow             bool `json:"queue_send_now,omitempty"`
	Assistant                bool `json:"assistant,omitempty"`
	RemoteAgent              bool `json:"remote_agent,omitempty"`
	SupervisionPolicy        bool `json:"supervision_policy,omitempty"`
	SupervisionPolicyRotates bool `json:"supervision_policy_rotates,omitempty"`
	InboxPolicy              bool `json:"inbox_policy,omitempty"`
	GuestIsolation           bool `json:"guest_isolation,omitempty"`
	AssistantEnvironment     bool `json:"assistant_environment,omitempty"`
	AssistantWriteBoundary   bool `json:"assistant_write_boundary,omitempty"`
	AssistantWriteProfiles   bool `json:"assistant_write_profiles,omitempty"`
	Execution                bool `json:"execution,omitempty"`
	Modes                    bool `json:"modes,omitempty"`
	Model                    bool `json:"model,omitempty"`
	Models                   bool `json:"models,omitempty"`
	Check                    bool `json:"check,omitempty"`
	Resume                   bool `json:"resume,omitempty"`
	KeepAlways               bool `json:"keep_always,omitempty"`
	Seen                     bool `json:"seen,omitempty"`
	Archive                  bool `json:"archive,omitempty"`
	Readonly                 bool `json:"readonly,omitempty"`
	BackendWorkspaceRoot     bool `json:"backend_workspace_root,omitempty"`
	SameKind                 bool `json:"same_kind,omitempty"`
	Workspaces               bool `json:"workspaces,omitempty"`
	History                  bool `json:"history,omitempty"`
	BinaryUpdate             bool `json:"binary_update,omitempty"`
	VerifySession            bool `json:"verify_session,omitempty"`
	ResolveCall              bool `json:"resolve_call,omitempty"`
	DriverSPI                bool `json:"driver_spi,omitempty"`
}

// HelloResponse is the node → runtime reply to runtime.hello.
type HelloResponse struct {
	Protocol     int          `json:"protocol"`
	NodeVersion  string       `json:"node_version,omitempty"`
	Hub          *bool        `json:"hub,omitempty"`
	Features     []string     `json:"features,omitempty"`
	KeepSessions []string     `json:"keep_sessions,omitempty"`
	Update       *UpdateOffer `json:"update,omitempty"`
}

// HubConnected reports whether the node indicated a live hub connection.
// Older nodes omit the hub field, which defaults to true.
func (r HelloResponse) HubConnected() bool {
	if r.Hub == nil {
		return true
	}
	return *r.Hub
}

// HasFeature reports whether feature is present in r.Features.
func (r HelloResponse) HasFeature(feature string) bool {
	for _, f := range r.Features {
		if f == feature {
			return true
		}
	}
	return false
}

// UpdateOffer describes a runtime package update offered by the node.
type UpdateOffer struct {
	Name    string `json:"name"`
	Hash    string `json:"hash"`
	Version string `json:"version,omitempty"`
}

// RuntimeHubEvent is the payload of a node → runtime runtime.hub notification.
type RuntimeHubEvent struct {
	Connected *bool `json:"connected,omitempty"`
}

// RuntimeDrivenEvent is the payload of a node → runtime runtime.driven notification.
type RuntimeDrivenEvent struct {
	SessionID string `json:"session_id"`
}

// RuntimeKeepEvent is the payload of a node → runtime runtime.keep notification.
type RuntimeKeepEvent struct {
	Sessions []string `json:"sessions"`
}

// SessionRow is one session snapshot entry sent in runtime.sessions.
type SessionRow struct {
	SessionID        string               `json:"session_id"`
	Title            string               `json:"title,omitempty"`
	CWD              string               `json:"cwd,omitempty"`
	Status           string               `json:"status,omitempty"`
	Agent            string               `json:"agent,omitempty"`
	AgentLabel       string               `json:"agent_label,omitempty"`
	Model            string               `json:"model,omitempty"`
	UpdatedAt        string               `json:"updated_at,omitempty"`
	StartedAt        string               `json:"started_at,omitempty"`
	LastText         string               `json:"last_text,omitempty"`
	Rev              int64                `json:"rev,omitempty"`
	SpaceID          string               `json:"space_id,omitempty"`
	SpaceName        string               `json:"space_name,omitempty"`
	WorkspaceID      string               `json:"workspace_id,omitempty"`
	Launcher         string               `json:"launcher,omitempty"`
	PermissionMode   DriverPermissionMode `json:"permission_mode,omitempty"`
	Effort           DriverEffortLevel    `json:"effort,omitempty"`
	Starting         bool                 `json:"starting,omitempty"`
	StartError       string               `json:"start_error,omitempty"`
	StartedByPersona bool                 `json:"started_by_persona,omitempty"`
	IsSubagent       bool                 `json:"is_subagent,omitempty"`
	ParentSessionID  string               `json:"parent_session_id,omitempty"`
	Archived         bool                 `json:"archived,omitempty"`
	Deleted          bool                 `json:"deleted,omitempty"`
}

// SessionsEvent is the payload of a runtime.sessions notification.
type SessionsEvent struct {
	Sessions            []SessionRow `json:"sessions"`
	UnlistedTranscripts []string     `json:"unlisted_transcripts,omitempty"`
}

// SessionItem is one strongly typed transcript item sent in session.items.
type SessionItem struct {
	ID          string          `json:"id,omitempty"`
	Seq         int64           `json:"seq,omitempty"`
	Kind        string          `json:"kind,omitempty"`
	Role        string          `json:"role,omitempty"`
	Text        string          `json:"text,omitempty"`
	Timestamp   string          `json:"ts,omitempty"`
	ClientMsgID string          `json:"client_msg_id,omitempty"`
	ToolName    string          `json:"tool_name,omitempty"`
	ToolUseID   string          `json:"tool_use_id,omitempty"`
	ToolInput   json.RawMessage `json:"tool_input,omitempty"`
	IsError     bool            `json:"is_error,omitempty"`
	Lazy        bool            `json:"lazy,omitempty"`
	FullSize    int             `json:"full_size,omitempty"`
}

// SessionItemsEvent is the payload of a session.items notification.
type SessionItemsEvent struct {
	SessionID string        `json:"session_id"`
	Items     []SessionItem `json:"items"`
	History   string        `json:"history,omitempty"`
	FromSeq   int64         `json:"from_seq,omitempty"`
	ToSeq     int64         `json:"to_seq"`
	MoreAfter bool          `json:"more_after,omitempty"`
	Update    bool          `json:"update,omitempty"`
}

// SessionDeltaEvent is the payload of a session.delta notification.
type SessionDeltaEvent struct {
	SessionID string `json:"session_id"`
	Text      string `json:"text"`
}

// SendImage is an image attachment carried on session.send.
type SendImage struct {
	Mime string `json:"mime"`
	Data string `json:"data"`
	Name string `json:"name,omitempty"`
}

// SendRequest is the strongly typed node → runtime payload for session.send and session.send_unseen.
type SendRequest struct {
	SessionID               string               `json:"session_id"`
	Text                    string               `json:"text,omitempty"`
	Images                  []SendImage          `json:"images,omitempty"`
	ClientMsgID             string               `json:"client_msg_id,omitempty"`
	Steer                   bool                 `json:"steer,omitempty"`
	Assistant               bool                 `json:"assistant,omitempty"`
	Context                 string               `json:"context,omitempty"`
	Mode                    DriverPermissionMode `json:"mode,omitempty"`
	MemoryDir               string               `json:"memory_dir,omitempty"`
	SupervisionInstructions *string              `json:"supervision_instructions,omitempty"`
	A2AWakeOnSend           bool                 `json:"a2a_wake_on_send,omitempty"`
}

// SendResult is the runtime → node reply for session.send and session.send_unseen.
type SendResult struct {
	OK           bool `json:"ok"`
	Queued       bool `json:"queued,omitempty"`
	ContextReset bool `json:"context_reset,omitempty"`
}

// SendErrorData is the optional structured RPCError.Data on a failed session.send.
type SendErrorData struct {
	Delivered string `json:"delivered,omitempty"`
}

// DriverDescriptorResult is the reply to driver.descriptor.
type DriverDescriptorResult struct {
	Descriptor DriverDescriptor `json:"descriptor"`
}

// DriverDescriptorChangedEvent is the payload of driver.descriptor.changed.
type DriverDescriptorChangedEvent struct {
	Descriptor DriverDescriptor `json:"descriptor"`
}

// DriverHealthRequest is the optional request payload for driver.health.
type DriverHealthRequest struct {
	Launcher string `json:"launcher,omitempty"`
	CWD      string `json:"cwd,omitempty"`
}

// DriverHealthResult is the reply to driver.health.
type DriverHealthResult struct {
	OK      bool   `json:"ok"`
	Version string `json:"version,omitempty"`
	Detail  string `json:"detail,omitempty"`
	Error   string `json:"error,omitempty"`
	Code    string `json:"code,omitempty"`
}

// DriverModelsRequest is the optional request payload for driver.models.
type DriverModelsRequest struct {
	Launcher string `json:"launcher,omitempty"`
	Refresh  bool   `json:"refresh,omitempty"`
}

// DriverModelInfo describes one model returned by driver.models.
type DriverModelInfo struct {
	ID            string              `json:"id"`
	Name          string              `json:"name,omitempty"`
	Efforts       []DriverEffortLevel `json:"efforts,omitempty"`
	DefaultEffort DriverEffortLevel   `json:"default_effort,omitempty"`
	ContextWindow int                 `json:"context_window,omitempty"`
}

// DriverModelsResult is the reply to driver.models.
type DriverModelsResult struct {
	Models       []DriverModelInfo `json:"models"`
	DefaultModel string            `json:"default_model,omitempty"`
	Locked       bool              `json:"locked,omitempty"`
}

// DriverInvokeRequest is the optional request payload for driver.invoke.
type DriverInvokeRequest struct {
	Model     string            `json:"model,omitempty"`
	Prompt    string            `json:"prompt"`
	System    string            `json:"system,omitempty"`
	Effort    DriverEffortLevel `json:"effort,omitempty"`
	MaxTokens int               `json:"max_tokens,omitempty"`
	TimeoutMS int               `json:"timeout_ms,omitempty"`
}

// DriverInvokeResult is the reply to driver.invoke.
type DriverInvokeResult struct {
	OK    bool   `json:"ok"`
	Model string `json:"model,omitempty"`
	Text  string `json:"text,omitempty"`
	Error string `json:"error,omitempty"`
	Code  string `json:"code,omitempty"`
}

// DriverTakeoverAction selects prepare or commit for driver.takeover.
type DriverTakeoverAction string

const (
	DriverTakeoverPrepare DriverTakeoverAction = "prepare"
	DriverTakeoverCommit  DriverTakeoverAction = "commit"
)

// DriverTakeoverRequest is the optional request payload for driver.takeover.
type DriverTakeoverRequest struct {
	Action    DriverTakeoverAction `json:"action"`
	SessionID string               `json:"session_id"`
	CWD       string               `json:"cwd,omitempty"`
	Token     string               `json:"token,omitempty"`
}

// DriverTakeoverResult is the reply to driver.takeover.
type DriverTakeoverResult struct {
	OK        bool   `json:"ok"`
	SessionID string `json:"session_id,omitempty"`
	Token     string `json:"token,omitempty"`
	Error     string `json:"error,omitempty"`
	Code      string `json:"code,omitempty"`
}
