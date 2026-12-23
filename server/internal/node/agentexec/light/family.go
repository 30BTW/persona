package light

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The agents Persona reads as pi (pi.go in the node): pi itself, and omp (Oh My Pi), a pi fork whose extension API,
// session files and conversation model are pi's (docs/integrations/omp.md). A pane and its keys are the host's; the
// conversation and the control (send, interrupt, cards, live text) are the Persona extension in that same process.
// Both start in herdr and resume there, with their own command.

// AgentPi and AgentOmp are the family's canonical agent identifiers.
const (
	AgentPi  = "pi"
	AgentOmp = "omp"
)

// PiNoExtension is the notice a running pi without Persona's extension carries.
const PiNoExtension = "这个 pi 没有装 Persona 的扩展：手机上只能看终端。装上（pi install <Persona>/integrations/pi）再重开 pi，就能看对话、发消息"

// OmpNoExtension is the notice a running omp without Persona's extension carries.
const OmpNoExtension = "这个 omp 没有装 Persona 的扩展：手机上只能看终端。装上（omp install <Persona>/integrations/omp）再重开 omp，就能看对话、发消息"

// IsPiFamily says whether agent is one Persona reads as pi.
func IsPiFamily(agent string) bool { return agent == AgentPi || agent == AgentOmp }

// NoExtensionNotice is what a running agent of the family says without Persona's extension: its terminal only, and
// how to install the extension.
func NoExtensionNotice(agent string) string {
	if agent == AgentOmp {
		return OmpNoExtension
	}
	return PiNoExtension
}

// NoExtensionCode is the code a refused send to a running agent of the family carries without its extension (pi's own
// code is pi_no_extension, unchanged).
func NoExtensionCode(agent string) string { return agent + "_no_extension" }

// MergePiRow completes a herdr row of the family (pi, omp) with what the extension serving it lists: the title, the
// last thing said, the model, a revision that moves with the conversation, and "needs you" while it waits for the
// phone. Without one the row says what is missing.
func MergePiRow(s *proto.Session, r proto.Session, ok bool) {
	if !ok {
		s.ReadOnlyReason = NoExtensionNotice(s.Agent)
		return
	}
	if r.Title != "" {
		s.Title, s.TitleManual, s.TitleSource = r.Title, r.TitleManual, r.TitleSource
	}
	s.SetOutputTokens(int(r.OutputTokensValue()))
	if r.ContextTokens > 0 {
		s.ContextTokens = r.ContextTokens
	}
	if r.ContextWindow > 0 {
		s.ContextWindow = r.ContextWindow
	}
	if bd := r.ContextBreakdown(); bd != nil {
		s.SetContextBreakdown(bd)
	}
	if r.LastText != "" {
		s.LastText = r.LastText
	}
	s.Model, s.UpdatedAt, s.Rev = r.Model, r.UpdatedAt, r.Rev
	if r.Effort != "" {
		s.Effort = r.Effort
	}
	if len(r.Efforts) > 0 {
		s.Efforts = r.Efforts
	}
	if r.Launcher != "" && s.Launcher == "" {
		s.Launcher = r.Launcher
	}
	if r.Status == proto.StatusBlocked {
		s.Status = proto.StatusBlocked
	}
}

// WaitForExtension polls a fresh pane or a resumed Pi session until the
// extension reports it. On timeout it returns the zero value so each caller
// can include the appropriate pane diagnostics.
func WaitForExtension[T any](ctx context.Context, wait time.Duration, ready func() (T, bool)) (T, error) {
	deadline := time.Now().Add(wait)
	var zero T
	for {
		if value, ok := ready(); ok {
			return value, nil
		}
		if time.Now().After(deadline) {
			return zero, nil
		}
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}
