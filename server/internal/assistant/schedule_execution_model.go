package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
)

// A local alias on another computer is a different provider, even when its name matches Main chat's.
// Resolve inheritance before applying task overrides; an explicit task choice is never substituted.
func (s *Service) taskModelBaseline(ctx context.Context, machine string) (ModelBinding, error) {
	b, err := s.models().ResolveModel(ctx, "assistant")
	if err != nil || machine == "" || machine == s.settings(ctx).MachineID {
		return b, err
	}
	name := strings.TrimPrefix(b.Provider, "launcher.")
	if managed, ok := s.models().ManagedNamed(ctx, name); ok && s.models().UsableOn(ctx, managed, machine) {
		return b, nil // a managed provider retains its identity across computers in its scope
	}
	local := ModelBinding{Provider: b.Provider}
	r := s.models().MainChatFitState(ctx, machine, name, false)
	wait, fallbacks := s.models().LauncherRecovery(ctx, machine, name)
	// A task view can use today's fallback as soon as discovery answers (#22219).
	recovered := r.Fit == models.MainChatGone && r.Transient && wait > 0 && models.TaskViewMemoFrom(ctx) == nil
	if recovered {
		r = s.models().WaitMainChatLauncher(ctx, machine, name, wait)
	}
	if ctx.Err() != nil {
		return local, ctx.Err()
	}
	if r.Fit == models.MainChatFits {
		return local, nil
	}
	if !recovered && r.Launchers == nil && r.DiscoveryErr == nil {
		// A managed provider outside this machine's scope has no picker snapshot and is not a transient shell miss.
		r.Launchers, r.DiscoveryErr = s.models().AssistantLaunchers(ctx, machine)
	}
	if r.DiscoveryErr != nil {
		return local, nil // unknown discovery is not proof that an exact launcher is absent
	}
	d, _ := s.device(ctx, machine)
	kind := s.models().MainChatLauncherKind(ctx, s.settings(ctx).MachineID, name)
	if replacement := s.models().MainChatInstead(ctx, d, name, kind, r.Launchers, fallbacks); replacement != "" {
		local.Provider = models.LauncherProvider(replacement)
		return local, nil
	}
	// An inherited launcher is still the user's resolved backend. Never replace it with an arbitrary local default;
	// normal validation reports the authoritative unavailable configuration when no explicit substitute fits.
	return local, nil
}

// recoverTaskLauncher applies Main chat's launcher recovery to an admitted task on the assistant's own computer.
// Keep the inherited binding if its launcher returns. A configured substitute runs with its own defaults;
// otherwise normal task validation still decides whether the original binding can run.
func (s *Service) recoverTaskLauncher(ctx context.Context, machine string, b ModelBinding) (ModelBinding, error) {
	name := strings.TrimPrefix(b.Provider, "launcher.")
	r := s.models().MainChatFitState(ctx, machine, name, false)
	if r.Fit == models.MainChatFits && !r.Verified && r.DiscoveryErr == nil {
		// Unlike a conversation turn, a task treats a successfully read catalog without the launcher as absence.
		if picker, fits, known := s.taskLauncherCatalog(ctx, machine, name); known && !slices.ContainsFunc(picker, func(l ConfiguredLauncher) bool { return l.Name == name }) {
			r = models.MainChatFitResult{Fit: models.MainChatGone, Transient: true, Launchers: fits}
		}
	}
	if r.Fit != models.MainChatGone || r.DiscoveryErr != nil {
		return b, nil // present, refused for another reason, or unknown: normal validation decides
	}
	wait, fallbacks := s.models().LauncherRecovery(ctx, machine, name)
	if deadline, ok := ctx.Deadline(); ok {
		// Leave time for launch validation and dispatch in the same run context.
		const dispatchReserve = 15 * time.Second
		wait = min(wait, time.Until(deadline)-dispatchReserve)
	}
	refresh := r.Transient && wait > 0
	if refresh {
		r = s.models().WaitMainChatLauncher(ctx, machine, name, wait)
	}
	if err := ctx.Err(); err != nil {
		return b, err
	}
	if r.Fit != models.MainChatGone || r.DiscoveryErr != nil {
		return b, nil
	}
	if !refresh && r.Launchers == nil {
		r.Launchers, r.DiscoveryErr = s.models().AssistantLaunchers(ctx, machine)
		if r.DiscoveryErr != nil {
			return b, nil
		}
	}
	d, _ := s.device(ctx, machine)
	kind := s.models().MainChatLauncherKind(ctx, machine, name)
	if replacement := s.models().MainChatInstead(ctx, d, name, kind, r.Launchers, fallbacks); replacement != "" {
		return ModelBinding{Provider: models.LauncherProvider(replacement), PermissionMode: b.PermissionMode}, nil
	}
	return b, nil
}

// Compare the binding even when the selected computer cannot report a launcher identity.
func (s *Service) taskExecutionFingerprints(ctx context.Context, machine string, b ModelBinding) (binding, observed string) {
	prefix := s.models().ModelBindingFingerprint(ctx, b) + "\x00" + machine + "\x00"
	fingerprint := func(identity models.TaskLauncherIdentity) string {
		raw, _ := json.Marshal(identity)
		sum := sha256.Sum256(append([]byte(prefix), raw...))
		return hex.EncodeToString(sum[:])
	}
	binding = fingerprint(models.TaskLauncherIdentity{}) // also the digest older tasks stored when the catalog was unknown
	name := strings.TrimPrefix(b.Provider, "launcher.")
	if identity := s.taskObservedLauncher(ctx, machine, name); identity != nil {
		return binding, fingerprint(*identity)
	}
	return binding, ""
}

func (s *Service) taskObservedLauncher(ctx context.Context, machine, name string) *models.TaskLauncherIdentity {
	if memo := models.TaskViewMemoFrom(ctx); memo != nil {
		return memo.Identity(machine, name, func() *models.TaskLauncherIdentity {
			return s.readTaskObservedLauncher(ctx, machine, name)
		})
	}
	return s.readTaskObservedLauncher(ctx, machine, name)
}

func (s *Service) readTaskObservedLauncher(ctx context.Context, machine, name string) *models.TaskLauncherIdentity {
	if list, known := s.models().LaunchersHere(models.WithUnhidden(ctx, name), machine); known {
		for _, l := range list {
			if l.Name == name {
				return &models.TaskLauncherIdentity{Agent: l.Agent, Source: proto.CanonicalLauncherSource(l.Source), BaseURL: l.BaseURL, Model: l.Model}
			}
		}
	}
	return nil
}
