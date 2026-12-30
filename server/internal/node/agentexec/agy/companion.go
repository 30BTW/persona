package agy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyplan"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

const (
	companionSchema = "persona.agy-companion/v1"
	// CompanionRuntime names the Antigravity companion in runner metadata and handover snapshots.
	CompanionRuntime = "agy-companion"
	// RuntimePipePrefix starts every Windows named pipe served by RuntimeHost.
	RuntimePipePrefix = `\\.\pipe\persona-runtime-`
	// RuntimePipeHandoverFile is the one-shot handover record name inside the handover directory.
	RuntimePipeHandoverFile = "runtime-pipe.json"
)

var (
	// StaleSocketGrace bounds how long an adopted companion pinned to a different socket or named
	// pipe may stay unconnected before the bridge replaces it on the current runtime endpoint.
	StaleSocketGrace = 5 * time.Second
	// DiscoverySocketGrace bounds how long a Windows runtime.pipe discovery companion whose
	// recorded pipe rotated may take to reconnect (exceeding runtime-sdk's 30s RETRY_MAX).
	DiscoverySocketGrace = 45 * time.Second
)

// companionState is the Antigravity companion's adapter state: the instance it registers with on runtime.sock
// (runtime.hello's instance, which marks it the node's own companion) and what it was started with. The companion
// reconnects with that same instance once the next node listens; the next node expects it under that name.
type CompanionState = companionState

type companionState struct {
	Schema        string `json:"schema"`
	Instance      string `json:"instance"`
	Socket        string `json:"socket"`
	AgyBin        string `json:"agy_bin"`
	PackageHash   string `json:"package_hash,omitempty"`
	PipeDiscovery bool   `json:"pipe_discovery,omitempty"`
}

func (s companionState) Encode() ([]byte, error) {
	s.Schema = companionSchema
	return json.Marshal(s)
}

func DecodeCompanionState(blob []byte) (companionState, error) {
	var s companionState
	if err := json.Unmarshal(blob, &s); err != nil {
		return s, fmt.Errorf("companion state: %w", err)
	}
	if s.Schema != companionSchema {
		return s, fmt.Errorf("companion state schema %q", s.Schema)
	}
	if s.Instance == "" {
		return s, errors.New("companion state names no instance")
	}
	return s, nil
}

// ValidRuntimePipeName reports whether name is a Persona Windows runtime named pipe with a
// 16-64 lowercase hex token.
func ValidRuntimePipeName(name string) bool {
	token, ok := strings.CutPrefix(name, RuntimePipePrefix)
	if !ok || len(token) < 16 || len(token) > 64 {
		return false
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// HandoverPipeName returns the first valid Windows runtime named pipe recorded by an agy-companion
// entry in companions, or "" when none carries one. Used during Windows startup recovery when
// runtime-pipe.json is absent (such as after a crash or non-Spawn service restart) so the new node
// can reclaim the surviving companion's pipe exclusively.
func HandoverPipeName(companions []sessionhost.Hosted) string {
	for _, e := range companions {
		if e.Runtime != CompanionRuntime {
			continue
		}
		state, err := DecodeCompanionState(e.AdapterBlob)
		if err == nil && ValidRuntimePipeName(state.Socket) {
			return state.Socket
		}
	}
	return ""
}

// CompanionSocketCompatible reports whether a recorded companion can reach dialPath directly or
// through Windows runtime.pipe discovery.
func CompanionSocketCompatible(state CompanionState, dialPath string, hostPipeDiscovery bool) bool {
	return state.Socket == dialPath || (state.PipeDiscovery && hostPipeDiscovery)
}

// BridgeArgs constructs the CLI arguments for the built-in Antigravity companion. An empty socket
// omits --socket so Windows companions resolve runtime.pipe on connect and every reconnect.
func BridgeArgs(dir, dataDir, socket, agyBin, instance, personadBin string) []string {
	args := []string{filepath.Join(dir, "antigravity", "companion.mjs")}
	if socket != "" {
		args = append(args, "--socket", socket)
	}
	args = append(args, "--agy-bin", agyBin, "--no-update", "--parent-stdin",
		"--native-proxy-file", filepath.Join(dataDir, "agy-proxy"),
		"--companion-source", "builtin")
	if instance != "" {
		args = append(args, "--instance", instance)
	}
	if personadBin != "" {
		args = append(args, "--personad-bin", personadBin)
	}
	return args
}

// ApplyRuntimeEndpointEnv configures runtime endpoint environment variables for the built-in
// Antigravity companion. In Windows runtime.pipe discovery mode it clears any ambient
// PERSONA_RUNTIME_SOCKET (case-insensitively, keeping an empty entry so runtime-sdk shadows legacy
// env names) and pins PERSONA_HOME to dataDir so runtime-sdk reads <dataDir>\runtime.pipe on every
// reconnect.
func ApplyRuntimeEndpointEnv(env []string, dialPath, dataDir string, pipeDiscovery bool) []string {
	if !pipeDiscovery {
		return setEnvFold(env, "PERSONA_RUNTIME_SOCKET", dialPath)
	}
	env = setEnvFold(env, "PERSONA_RUNTIME_SOCKET", "")
	if dataDir != "" {
		env = setEnvFold(env, "PERSONA_HOME", dataDir)
	}
	return env
}

func setEnvFold(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if ok && strings.EqualFold(k, key) {
			if !replaced {
				out = append(out, key+"="+value)
				replaced = true
			}
			continue
		}
		out = append(out, kv)
	}
	if !replaced {
		out = append(out, key+"="+value)
	}
	return out
}

// SocketWatch arms a one-shot reconnect deadline when an adopted companion's recorded socket
// differs from the node's current dial path. Same-socket or empty-socket handovers arm no timer.
type SocketWatch = socketWatch

type socketWatch struct {
	recorded string
	current  string
	grace    time.Duration
	timer    *time.Timer
	settled  bool
}

// NewSocketWatch starts a reconnect watch when recorded differs from current.
func NewSocketWatch(recorded, current string, companionDiscovery, hostDiscovery bool) *SocketWatch {
	if recorded == "" || current == "" || recorded == current {
		return &socketWatch{recorded: recorded, current: current, settled: true}
	}
	grace := StaleSocketGrace
	if companionDiscovery && hostDiscovery {
		grace = DiscoverySocketGrace
	}
	return &socketWatch{
		recorded: recorded,
		current:  current,
		grace:    grace,
		timer:    time.NewTimer(grace),
	}
}

func (w *socketWatch) Timer() <-chan time.Time {
	if w == nil || w.settled || w.timer == nil {
		return nil
	}
	return w.timer.C
}

func (w *socketWatch) Stop() {
	if w == nil || w.timer == nil {
		return
	}
	w.timer.Stop()
	w.timer = nil
}

// Connected marks the companion as having reached current, stops any pending timer, and reports
// whether the recorded socket changed so the caller can refresh its handover record.
func (w *socketWatch) Connected() bool {
	if w == nil || w.settled {
		return false
	}
	w.settled = true
	w.Stop()
	return w.current != "" && w.recorded != w.current
}

func (w *socketWatch) Grace() time.Duration {
	if w == nil {
		return 0
	}
	return w.grace
}

func (w *socketWatch) Recorded() string {
	if w == nil {
		return ""
	}
	return w.recorded
}

type runtimePipeHandoverRecord struct {
	Pipe string `json:"pipe"`
}

// SaveRuntimePipeHandover writes pipeName atomically into handoverDir after calling ensureDir.
func SaveRuntimePipeHandover(handoverDir, pipeName string, ensureDir func(string) error) error {
	if !ValidRuntimePipeName(pipeName) {
		return fmt.Errorf("invalid runtime pipe name %q", pipeName)
	}
	if ensureDir != nil {
		if err := ensureDir(handoverDir); err != nil {
			return err
		}
	}
	data, err := json.Marshal(runtimePipeHandoverRecord{Pipe: pipeName})
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(handoverDir, ".tmp-pipe-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	dst := filepath.Join(handoverDir, RuntimePipeHandoverFile)
	if err == nil {
		err = os.Rename(tmpName, dst)
	}
	if err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// TakeRuntimePipeHandover reads and removes a one-shot runtime pipe handover record from handoverDir.
func TakeRuntimePipeHandover(handoverDir string) (string, error) {
	path := filepath.Join(handoverDir, RuntimePipeHandoverFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	_ = os.Remove(path)
	var rec runtimePipeHandoverRecord
	if err := json.Unmarshal(data, &rec); err != nil || !ValidRuntimePipeName(rec.Pipe) {
		return "", nil
	}
	return rec.Pipe, nil
}

// ClearRuntimePipeHandover removes any pending runtime pipe handover record from handoverDir.
func ClearRuntimePipeHandover(handoverDir string) {
	if handoverDir != "" {
		_ = os.Remove(filepath.Join(handoverDir, RuntimePipeHandoverFile))
	}
}

// FillFromCompanion completes s, the row of a terminal's agy, with what the companion's row of the same conversation
// says and the terminal does not. The conversation is listed once, as s.
func FillFromCompanion(s, row *proto.Session) {
	if row.AgentIntroduced() {
		s.SetAgentIntroduced(true)
	}
	if s.Model == "" {
		s.Model = row.Model
	}
	if s.ContextTokens == 0 && row.ContextTokens > 0 {
		s.ContextTokens = row.ContextTokens
	}
	if s.ContextWindow == 0 && row.ContextWindow > 0 {
		s.ContextWindow = row.ContextWindow
	}
	if s.OutputTokensValue() == 0 && row.OutputTokensValue() > 0 {
		s.SetOutputTokens(int(row.OutputTokensValue()))
	}
	if s.UpdatedAt.IsZero() && !row.UpdatedAt.IsZero() {
		s.UpdatedAt = row.UpdatedAt
	}
	if s.Status != proto.StatusWorking {
		if s.TurnError == "" {
			s.TurnError = row.TurnError
		}
		if s.TurnErrorKind == "" {
			s.TurnErrorKind = row.TurnErrorKind
		}
		if s.TurnErrorCode == "" {
			s.TurnErrorCode = row.TurnErrorCode
		}
		if s.TurnErrorResetsAt == nil && row.TurnErrorResetsAt != nil {
			resetsAt := *row.TurnErrorResetsAt
			s.TurnErrorResetsAt = &resetsAt
		}
		if !s.TurnErrorAfterWork {
			s.TurnErrorAfterWork = row.TurnErrorAfterWork
		}
		if !s.TurnErrorResumes {
			s.TurnErrorResumes = row.TurnErrorResumes
		}
	}
	s.Plan = agyplan.Fresher(s.Plan, row.Plan)
	// The companion has already applied the native rewind cut.
	NewBackgroundTasks(row.Background, row.BackgroundEnded()).Apply(s)
	if bd := row.ContextBreakdown(); bd != nil {
		if existing := s.ContextBreakdown(); existing == nil || existing.Source != proto.ContextBreakdownExact {
			s.SetContextBreakdown(bd)
		}
	}
}
