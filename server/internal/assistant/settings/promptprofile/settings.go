// Package promptprofile says how much of Persona's standing instructions a conversation is given: the settings and
// their independent defaults. Permission and orchestration tiers never override them.
//
//persona:layer library
package promptprofile

import (
	"encoding/json"
	"strconv"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings are the prompt switches: a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	PromptWorkerSlim   *bool `json:"prompt_worker_slim,omitempty"`
	PromptRuntimeSlim  *bool `json:"prompt_runtime_slim,omitempty"`
	PromptContextDedup *bool `json:"prompt_context_dedup,omitempty"`
	PromptDirect       *bool `json:"prompt_direct,omitempty"`
	WorkGuide          *bool `json:"work_guide,omitempty"`
}

// The settings by their member name, which persona_settings prefixes with "assistant.".
const (
	WorkerSlimKey   = "prompt_worker_slim"
	RuntimeSlimKey  = "prompt_runtime_slim"
	ContextDedupKey = "prompt_context_dedup"
	DirectKey       = "prompt_direct"
	WorkGuideKey    = "work_guide"
)

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// WorkerSlim gives newly started task workers their slim first instruction: off by default, on only when saved true.
func (s Settings) WorkerSlim() bool { return s.Stored(WorkerSlimKey) }

// RuntimeSlim selects runtime-specific Assistant instructions. On by default unless saved false.
func (s Settings) RuntimeSlim() bool { return s.Stored(RuntimeSlimKey) }

// ContextDedup groups supervision entries and leaves About me out of compaction recovery. On by default unless saved false.
func (s Settings) ContextDedup() bool { return s.Stored(ContextDedupKey) }

// Direct is whether the main conversation has the direct prompt profile (docs/assistant/assistant.md "Prompt profiles"):
// off by default, on only when explicitly saved true. It supersedes RuntimeSlim for the assistant directory's
// instruction file.
func (s Settings) Direct() bool { return s.Stored(DirectKey) }

// WorkGuide says whether the on-demand work guide and its tools are offered. On unless saved off.
func (s Settings) WorkGuide() bool { return s.Stored(WorkGuideKey) }

// Stored is the saved value of key, or its independent default when it was never set.
func (s Settings) Stored(key string) bool {
	if saved := *s.toggle(key); saved != nil {
		return *saved
	}
	return key != WorkerSlimKey && key != DirectKey
}

// Status is what persona_settings' get says about key: the value in effect, where it comes from ("default" or
// "setting") and what is saved, e.g. "false (effective: false, source: default, stored: unset)".
func (s Settings) Status(key string) string {
	saved, on := *s.toggle(key), s.Stored(key)
	source := "default"
	if saved != nil {
		source = "setting"
	}
	return status(saved, on, source)
}

// TierStatus is Status for a switch that autonomous keeps on whatever is saved; on is the value in effect.
func TierStatus(saved *bool, on, autonomous bool) string {
	source := "default"
	if saved != nil {
		source = "setting"
	}
	if autonomous {
		source = "orchestration_policy=autonomous"
		if saved != nil && *saved {
			source = "setting+" + source
		}
	}
	return status(saved, on, source)
}

func status(saved *bool, on bool, source string) string {
	stored := "unset"
	if saved != nil {
		stored = strconv.FormatBool(*saved)
	}
	effective := strconv.FormatBool(on)
	return effective + " (effective: " + effective + ", source: " + source + ", stored: " + stored + ")"
}

// Turn saves the switch key names.
func (s *Settings) Turn(key string, on bool) { *s.toggle(key) = &on }

// Apply takes the members patch sets. The settings request does not change prompt_direct; only persona_settings does.
func (s *Settings) Apply(patch Settings) {
	for _, key := range []string{WorkerSlimKey, RuntimeSlimKey, ContextDedupKey, WorkGuideKey} {
		settingshape.Take(s.toggle(key), *patch.toggle(key))
	}
}

// Saved reports whether key was ever set, or sent when s is a request's.
func (s Settings) Saved(key string) bool { return *s.toggle(key) != nil }

// Sent is a copy of what a request carries for key, nil when it does not.
func (s Settings) Sent(key string) *bool {
	saved := *s.toggle(key)
	if saved == nil {
		return nil
	}
	return new(*saved)
}

// Image is the saved value of key as an undo compares it: null tells "never set" from a saved default.
func (s Settings) Image(key string) json.RawMessage { return settingshape.Image(*s.toggle(key)) }

func (s *Settings) toggle(key string) **bool {
	switch key {
	case WorkerSlimKey:
		return &s.v.PromptWorkerSlim
	case RuntimeSlimKey:
		return &s.v.PromptRuntimeSlim
	case ContextDedupKey:
		return &s.v.PromptContextDedup
	case DirectKey:
		return &s.v.PromptDirect
	case WorkGuideKey:
		return &s.v.WorkGuide
	}
	panic("no prompt setting " + key)
}
