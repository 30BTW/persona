package proto

// DriverDescriptorWire is the optional wire projection of an agent driver's
// capability descriptor (server/internal/agentexec.DriverDescriptor). It is
// carried on a launcher as Launcher.Driver so New-Agent and model pickers can
// render brand, modes, efforts and affordances without a second round trip.
//
// Compatibility (docs/protocol/rolling-upgrade-compatibility.md): every field
// is optional and additive. An older node never sends the block and an older
// client ignores the unknown "driver" key. A newer client must tolerate an
// unknown family and unknown fields: encoding/json ignores unknown object keys
// and family is an open string, so a future driver degrades to the generic
// driver presentation instead of failing.

// DriverDescriptorWire is one driver family's client-relevant descriptor.
type DriverDescriptorWire struct {
	Version   int             `json:"version,omitempty"`
	Family    string          `json:"family,omitempty"`
	Protocol  string          `json:"protocol,omitempty"`
	ExtID     DriverExtID     `json:"ext_id,omitempty"`
	RuntimeID DriverRuntimeID `json:"runtime_id,omitempty"`

	DisplayName string           `json:"display_name,omitempty"`
	Aliases     []string         `json:"aliases,omitempty"`
	Icon        *DriverIconWire  `json:"icon,omitempty"`
	Brand       *DriverBrandWire `json:"brand,omitempty"`
	SearchTerms []string         `json:"search_terms,omitempty"`

	PermissionModes             []string               `json:"permission_modes,omitempty"`
	RefusesStartPermissionModes bool                   `json:"refuses_start_permission_modes,omitempty"`
	ChatPermissionModes         []string               `json:"chat_permission_modes,omitempty"`
	InboxPermissionModes        []string               `json:"inbox_permission_modes,omitempty"`
	EffortLevels                []string               `json:"effort_levels,omitempty"`
	DefaultEffort               string                 `json:"default_effort,omitempty"`
	AllowAutoEffort             bool                   `json:"allow_auto_effort,omitempty"`
	ModeMapping                 *DriverModeMappingWire `json:"mode_mapping,omitempty"`

	Uses      *DriverUsesWire      `json:"uses,omitempty"`
	Dispatch  *DriverDispatchWire  `json:"dispatch,omitempty"`
	Runtime   *DriverRuntimeWire   `json:"runtime,omitempty"`
	Behaviors *DriverBehaviorsWire `json:"behaviors,omitempty"`

	Takeover          *DriverTakeoverWire `json:"takeover,omitempty"`
	OriginAttestation *DriverOriginWire   `json:"origin_attestation,omitempty"`
	GuestIsolation    bool                `json:"guest_isolation,omitempty"`
	Package           *DriverPackageWire  `json:"package,omitempty"`
}

// DriverExtID is the extension that contributes an external driver.
type DriverExtID string

// DriverRuntimeID is the connected runtime peer id for a bridged descriptor.
type DriverRuntimeID string

// DriverIconKind selects an icon reference's resolution.
type DriverIconKind string

const (
	DriverIconKindBuiltin   DriverIconKind = "builtin"
	DriverIconKindExtension DriverIconKind = "extension"
	DriverIconKindURL       DriverIconKind = "url"
)

// DriverIconWire points at a built-in key, extension asset or signed URL.
type DriverIconWire struct {
	Kind DriverIconKind `json:"kind,omitempty"`
	Key  string         `json:"key,omitempty"`
	Path string         `json:"path,omitempty"`
}

// DriverBrandWire carries optional color/glyph token references.
type DriverBrandWire struct {
	Accent string `json:"accent,omitempty"`
	Glyph  string `json:"glyph,omitempty"`
}

// DriverModeMappingWire maps canonical Persona ids to native driver values.
type DriverModeMappingWire struct {
	Permission map[string]string `json:"permission,omitempty"`
	Effort     map[string]string `json:"effort,omitempty"`
}

// DriverUsesWire is the entry-point affordance matrix.
type DriverUsesWire struct {
	InteractiveSession bool `json:"interactive_session,omitempty"`
	HostedAssistant    bool `json:"hosted_assistant,omitempty"`
	ModelInvocation    bool `json:"model_invocation,omitempty"`
	ModelDiscovery     bool `json:"model_discovery,omitempty"`
	HealthProbe        bool `json:"health_probe,omitempty"`
	TerminalPane       bool `json:"terminal_pane,omitempty"`
	ResumeSession      bool `json:"resume_session,omitempty"`
}

// DriverDispatchWire is the inbox/review/headless matrix.
type DriverDispatchWire struct {
	NativeInbox           bool `json:"native_inbox,omitempty"`
	NativeReview          bool `json:"native_review,omitempty"`
	Companion             bool `json:"companion,omitempty"`
	Headless              bool `json:"headless,omitempty"`
	NeedsAssistantBackend bool `json:"needs_assistant_backend,omitempty"`
	ChatModes             bool `json:"chat_modes,omitempty"`
}

// DriverRuntimeWire is the execution-spec declaration subset.
type DriverRuntimeWire struct {
	WireProtocols       []WireProtocol `json:"wire_protocols,omitempty"`
	EffortVia           EffortVia      `json:"effort_via,omitempty"`
	LiveSwitch          []string       `json:"live_switch,omitempty"`
	ResumeAcrossChannel bool           `json:"resume_across_channel,omitempty"`
	ModelFamilies       []string       `json:"model_families,omitempty"`
	Managed             bool           `json:"managed,omitempty"`
}

// DriverTranscriptKind is a transcript store identifier.
type DriverTranscriptKind string

// DriverBehaviorsWire is the client-rendered session behavior subset.
type DriverBehaviorsWire struct {
	FirstMessageDirectStart bool                   `json:"first_message_direct_start,omitempty"`
	Rewind                  bool                   `json:"rewind,omitempty"`
	Fork                    bool                   `json:"fork,omitempty"`
	RunHere                 bool                   `json:"run_here,omitempty"`
	TerminalClaim           bool                   `json:"terminal_claim,omitempty"`
	TranscriptKinds         []DriverTranscriptKind `json:"transcript_kinds,omitempty"`
	History                 bool                   `json:"history,omitempty"`
	Checkpoint              bool                   `json:"checkpoint,omitempty"`
	Assistant               bool                   `json:"assistant,omitempty"`
	ModelRun                bool                   `json:"model_run,omitempty"`
	ModelCatalog            bool                   `json:"model_catalog,omitempty"`
	UsageReader             bool                   `json:"usage_reader,omitempty"`
	HookInstall             bool                   `json:"hook_install,omitempty"`
}

// DriverTakeoverKind is the unified takeover mechanism.
type DriverTakeoverKind string

const (
	DriverTakeoverClaude DriverTakeoverKind = "claude"
	DriverTakeoverCodex  DriverTakeoverKind = "codex"
	DriverTakeoverDriver DriverTakeoverKind = "driver"
)

// DriverTakeoverWire is the strong-typed driver-level takeover affordance.
type DriverTakeoverWire struct {
	Supported bool               `json:"supported,omitempty"`
	Kind      DriverTakeoverKind `json:"kind,omitempty"`
}

// DriverAttestation is the origin/policy verification mechanism.
type DriverAttestation string

const (
	DriverAttestationNone              DriverAttestation = "none"
	DriverAttestationPIDLineage        DriverAttestation = "pid-lineage"
	DriverAttestationVerifiedCompanion DriverAttestation = "verified-companion"
	DriverAttestationSandboxRelay      DriverAttestation = "sandbox-relay"
)

// DriverOriginWire is the security/policy attestation block.
type DriverOriginWire struct {
	InboxPolicy bool              `json:"inbox_policy,omitempty"`
	Attestation DriverAttestation `json:"attestation,omitempty"`
}

// DriverPackageKind selects a package reference source.
type DriverPackageKind string

const (
	DriverPackageBuiltin   DriverPackageKind = "builtin"
	DriverPackageExtension DriverPackageKind = "extension"
)

// DriverPackageWire mirrors the runtime hello package identity.
type DriverPackageWire struct {
	Kind    DriverPackageKind `json:"kind,omitempty"`
	Name    string            `json:"name,omitempty"`
	Version string            `json:"version,omitempty"`
	Path    string            `json:"path,omitempty"`
}
