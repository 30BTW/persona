package assistant

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// Model profiles (docs/assistant/model-profiles.md): a named set of model choices the user switches between in one
// step — "performance" while the strong models' quota lasts, "economy" when it runs short. A profile holds each
// category's choice (the model configuration's records, models.go), the model fields of providers added in Persona
// (launchers.managed, models_launchers.go) and named tiers an Agent can be started on (agent_start, task_plan). A
// switch writes all of it in one transaction and keeps what it replaced, so one rollback undoes it; every switch,
// rollback and edit is in the history. Users can create profiles or use their model settings directly.

const (
	modelProfilesKey     = "model_profiles"       // modelProfiles: the profiles
	modelProfileStateKey = "model_profiles.state" // modelProfileState: which one is in use, the rollback, the history

	maxModelProfiles    = 20
	maxModelTiers       = 12
	maxTierCandidates   = 6 // the ordered candidates one tier lists (#14700)
	maxTierAliases      = 8 // older names one tier answers to
	maxProfileEvents    = 50
	maxProfileRollbacks = 10
	modelProfileName    = 40  // runes
	modelProfileAbout   = 300 // runes
	modelTierAbout      = 100 // runes: a tier's description is in every turn's snapshot
	modelProfileValue   = 200 // bytes of a provider, model or launcher name
	shownProfileEvents  = 20
	modelProfileRolling = "rollback" // not an id: POST /api/v1/model-profiles/rollback
	legacyRollbackID    = "previous" // fallback rollback id for legacy single-slot Previous images

	candidatePolicyPace    = assistantwire.CandidatePolicyPace
	candidatePolicyOrdered = assistantwire.CandidatePolicyOrdered
)

var (
	modelProfileID = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)
)

// Model profiles share these REST records with the Settings component.
type ModelProfile = assistantwire.ModelProfile
type LauncherModels = assistantwire.LauncherModels
type ModelTier = assistantwire.ModelTier
type TierCandidate = assistantwire.TierCandidate

// launcherModelFields pairs each model field of a managed launcher a profile can set (by its JSON name) with its value in m and
// the field of l it sets (nil: only m's).
func launcherModelFields(m *LauncherModels, l *proto.ManagedLauncher) []launcherField {
	if l == nil {
		l = &proto.ManagedLauncher{}
	}
	return []launcherField{{"model", &m.Model, &l.Model}, {"small_model", &m.SmallModel, &l.SmallModel},
		{"subagent_model", &m.SubagentModel, &l.SubagentModel}, {"opus_model", &m.OpusModel, &l.OpusModel},
		{"sonnet_model", &m.SonnetModel, &l.SonnetModel}, {"haiku_model", &m.HaikuModel, &l.HaikuModel},
		{"fable_model", &m.FableModel, &l.FableModel}, {"effort", &m.Effort, &l.Effort}}
}

type launcherField struct {
	name     string
	set      **string // the profile's value
	launcher *string  // the launcher's
}

func profileValue(v string) *string { return &v }

// ProfileActor is who switched or edited a profile: a device (its name, from the hub), the hub's own token, the
// assistant (a conversation's tool call), or the manager itself (system: the templates' first use).
type ProfileActor struct {
	Kind string `json:"kind"` // device, hub, assistant, system
	Name string `json:"name,omitempty"`
}

// ModelProfileEvent is one entry of the history.
type ModelProfileEvent struct {
	At      time.Time    `json:"at"`
	Action  string       `json:"action"` // switch, rollback, save, delete, seed
	From    string       `json:"from,omitempty"`
	To      string       `json:"to,omitempty"` // switch, rollback: the profile now in use; save, delete: the profile
	By      ProfileActor `json:"by"`
	Changed []string     `json:"changed,omitempty"` // what a switch or rollback changed: categories, <launcher>.<field>; a tier edit: tiers.<name>
}

type modelProfiles struct {
	Revision int64          `json:"revision"`
	Profiles []ModelProfile `json:"profiles"`
}

type modelProfileState struct {
	Active         string              `json:"active,omitempty"` // the profile in use ("" none)
	At             time.Time           `json:"at,omitzero"`
	By             ProfileActor        `json:"by,omitzero"`
	Previous       *modelProfileImage  `json:"previous,omitempty"`         // latest rollback point (synced with Rollbacks for backward compatibility)
	Rollbacks      []modelProfileImage `json:"rollbacks,omitempty"`        // oldest first, up to maxProfileRollbacks
	NextRollbackID int64               `json:"next_rollback_id,omitempty"` // monotonic id sequence for rollback points
	Events         []ModelProfileEvent `json:"events,omitempty"`           // oldest first, the last maxProfileEvents
}

// modelProfileImage is what a switch replaced: the categories' and launcher fields' values before it, and the profile
// that was in use.
type modelProfileImage struct {
	ID        string                    `json:"id,omitempty"`
	Profile   string                    `json:"profile,omitempty"`
	At        time.Time                 `json:"at"`
	Purposes  map[string]ModelBinding   `json:"purposes,omitempty"`
	Launchers map[string]LauncherModels `json:"launchers,omitempty"`
	Redo      bool                      `json:"redo,omitempty"` // true when this single entry redoes a rollback
}

func cloneLauncherModels(m LauncherModels) LauncherModels {
	var out LauncherModels
	dst := launcherModelFields(&out, nil)
	for i, f := range launcherModelFields(&m, nil) {
		if *f.set != nil {
			*dst[i].set = profileValue(**f.set)
		}
	}
	return out
}

func cloneModelProfiles(ps modelProfiles) modelProfiles {
	out := modelProfiles{Revision: ps.Revision, Profiles: make([]ModelProfile, len(ps.Profiles))}
	for i, profile := range ps.Profiles {
		out.Profiles[i] = cloneModelProfile(profile)
	}
	return out
}

// cloneModelProfile detaches every mutable map, pointer and slice before a managed edit or an exact before/after check.
func cloneModelProfile(p ModelProfile) ModelProfile {
	p.Purposes = maps.Clone(p.Purposes)
	if p.Launchers != nil {
		launchers := make(map[string]LauncherModels, len(p.Launchers))
		for name, fields := range p.Launchers {
			launchers[name] = cloneLauncherModels(fields)
		}
		p.Launchers = launchers
	}
	if p.Tiers != nil {
		tiers := make(map[string]ModelTier, len(p.Tiers))
		for name, tier := range p.Tiers {
			if tier.Host != nil {
				tier.Host = new(*tier.Host)
			}
			tier.Candidates = slices.Clone(tier.Candidates)
			tier.Aliases = slices.Clone(tier.Aliases)
			tiers[name] = tier
		}
		p.Tiers = tiers
	}
	return p
}

func cloneProfileImage(img modelProfileImage) modelProfileImage {
	out := img
	if img.Purposes != nil {
		out.Purposes = maps.Clone(img.Purposes)
	}
	if img.Launchers != nil {
		out.Launchers = make(map[string]LauncherModels, len(img.Launchers))
		for name, m := range img.Launchers {
			out.Launchers[name] = cloneLauncherModels(m)
		}
	}
	return out
}

// rollbackStack returns the ordered rollback points (oldest first, newest last), reading legacy single-slot Previous
// when Rollbacks is empty.
func (st *modelProfileState) rollbackStack() []modelProfileImage {
	if len(st.Rollbacks) > 0 {
		out := make([]modelProfileImage, len(st.Rollbacks))
		for i, img := range st.Rollbacks {
			out[i] = cloneProfileImage(img)
		}
		return out
	}
	if st.Previous != nil {
		return []modelProfileImage{cloneProfileImage(*st.Previous)}
	}
	return nil
}

func (st *modelProfileState) nextRollbackID() string {
	st.NextRollbackID++
	return strconv.FormatInt(st.NextRollbackID, 10)
}

func (st *modelProfileState) setRollbacks(stack []modelProfileImage) {
	if n := len(stack) - maxProfileRollbacks; n > 0 {
		stack = slices.Delete(stack, 0, n)
	}
	if len(stack) == 0 {
		st.Rollbacks = nil
		st.Previous = nil
		return
	}
	out := make([]modelProfileImage, len(stack))
	for i, img := range stack {
		img = cloneProfileImage(img)
		if img.ID == "" {
			img.ID = st.nextRollbackID()
		}
		out[i] = img
	}
	st.Rollbacks = out
	top := cloneProfileImage(out[len(out)-1])
	st.Previous = &top
}

// pushRollback appends a new switch's before-image to the bounded rollback stack, clearing any redo entry so undo
// history stays strictly chronological across quick round-trip switches.
func (st *modelProfileState) pushRollback(img modelProfileImage) {
	stack := st.rollbackStack()
	stack = slices.DeleteFunc(stack, func(entry modelProfileImage) bool { return entry.Redo })
	img = cloneProfileImage(img)
	img.Redo = false
	img.ID = st.nextRollbackID()
	stack = append(stack, img)
	st.setRollbacks(stack)
}

// composeRollbackImage folds the delta images from the top of stack down to targetIdx into one atomic restore image
// matching the exact configuration before stack[targetIdx]'s switch.
func composeRollbackImage(stack []modelProfileImage, targetIdx int) modelProfileImage {
	target := stack[targetIdx]
	out := modelProfileImage{
		ID:        target.ID,
		Profile:   target.Profile,
		At:        target.At,
		Purposes:  map[string]ModelBinding{},
		Launchers: map[string]LauncherModels{},
		Redo:      target.Redo,
	}
	for i := len(stack) - 1; i >= targetIdx; i-- {
		for cat, b := range stack[i].Purposes {
			out.Purposes[cat] = b
		}
		for name, m := range stack[i].Launchers {
			cur := out.Launchers[name]
			dst := launcherModelFields(&cur, nil)
			for k, f := range launcherModelFields(&m, nil) {
				if *f.set != nil {
					*dst[k].set = profileValue(**f.set)
				}
			}
			out.Launchers[name] = cur
		}
	}
	return out
}

func rollbackEntryID(img modelProfileImage) string {
	if img.ID != "" {
		return img.ID
	}
	return legacyRollbackID
}

func findRollbackIndex(stack []modelProfileImage, id string) int {
	if len(stack) == 0 {
		return -1
	}
	if id == "" {
		return len(stack) - 1
	}
	for i := len(stack) - 1; i >= 0; i-- {
		if rollbackEntryID(stack[i]) == id {
			return i
		}
	}
	return -1
}

// migratableProvider returns provider when it names a configured provider suitable for pinning a legacy model-only
// binding, or "" when no configured provider exists (for example an unconfigured legacy.* baseline with no BaseURL).
func (s *Service) migratableProvider(ctx context.Context, provider string) string {
	if provider == "" {
		return ""
	}
	if strings.HasPrefix(provider, "legacy.") && s.legacyModelConfig(ctx, provider).BaseURL == "" {
		return ""
	}
	return provider
}

// assistantDefaultLauncher returns the main chat's effective default launcher without mutating s.prefs' cache.
func (s *Service) assistantDefaultLauncher(ctx context.Context) string {
	var v Settings
	s.prefs.mu.Lock()
	if s.prefs.cached != nil && (s.store() == nil || time.Since(s.prefs.at) < settingsFresh) {
		v = *s.prefs.cached
		s.prefs.mu.Unlock()
		return s.effective(ctx, v).Launcher
	}
	s.prefs.mu.Unlock()
	if st := s.store(); st != nil {
		_, _ = st.Setting(ctx, settingsKey, &v)
	}
	return s.effective(ctx, v).Launcher
}

// resolveLegacyModelProvider resolves the predictable provider for a legacy model-only binding (Provider == "" and
// Model != "") on category id, preferring overlay (the profile's own bindings) over live records and reusing any
// already-loaded records without extra store reads.
func (s *Service) resolveLegacyModelProvider(ctx context.Context, id string, overlay map[string]ModelBinding, records map[string]modelRecord, stored []storedLauncher) (string, error) {
	switch id {
	case "assistant":
		return launcherProvider(s.assistantDefaultLauncher(ctx)), nil
	case "agent.new":
		return "launcher.claude", nil
	case "kb", "inbox.triage":
		legacy := "legacy.kb"
		if id == "inbox.triage" {
			legacy = "legacy.triage"
		}
		if s.legacyModelConfig(ctx, legacy).BaseURL != "" {
			return legacy, nil
		}
		if name := fallbackAPIProviderFrom(stored, s.hiddenLaunchers(ctx)); name != "" {
			return launcherProvider(name), nil
		}
		return "", nil
	case "agent.delegate", "translate":
		if overlay != nil {
			if triage, ok := overlay["inbox.triage"]; ok {
				if triage.Provider != "" {
					return s.migratableProvider(ctx, triage.Provider), nil
				}
				return s.resolveLegacyModelProvider(ctx, "inbox.triage", nil, records, stored)
			}
		}
		if records != nil {
			if r, ok := records["inbox.triage"]; ok {
				if r.Binding.Provider != "" {
					return s.migratableProvider(ctx, r.Binding.Provider), nil
				}
				return s.resolveLegacyModelProvider(ctx, "inbox.triage", nil, records, stored)
			}
		}
		r, err := s.modelRecord(ctx, "inbox.triage")
		if err != nil {
			return "", err
		}
		if records != nil {
			records["inbox.triage"] = r
		}
		if r.Binding.Provider != "" {
			return s.migratableProvider(ctx, r.Binding.Provider), nil
		}
		return s.resolveLegacyModelProvider(ctx, "inbox.triage", nil, records, stored)
	default:
		return "", nil
	}
}

// normalizeProfilePurposes migrates legacy model-only category bindings (Provider == "" && Model != "") to include
// their resolved Provider so they are displayed, diffed, and applied predictably. Empty bindings ("follow the default")
// and effort-only bindings are left untouched.
func (s *Service) normalizeProfilePurposes(ctx context.Context, purposes map[string]ModelBinding, records map[string]modelRecord, stored []storedLauncher) (map[string]ModelBinding, error) {
	if len(purposes) == 0 {
		return purposes, nil
	}
	var out map[string]ModelBinding
	for _, id := range modelCategoryIDs {
		b, ok := purposes[id]
		if !ok || b.Provider != "" || b.Model == "" {
			continue
		}
		overlay := purposes
		if out != nil {
			overlay = out
		}
		provider, err := s.resolveLegacyModelProvider(ctx, id, overlay, records, stored)
		if err != nil {
			return nil, err
		}
		if provider == "" {
			continue
		}
		if out == nil {
			out = maps.Clone(purposes)
		}
		b.Provider = provider
		out[id] = b
	}
	if out == nil {
		return purposes, nil
	}
	return out, nil
}

func (st *modelProfileState) clearActive() {
	st.Active, st.At, st.By = "", time.Time{}, ProfileActor{}
}

func (st *modelProfileState) record(e ModelProfileEvent) {
	st.Events = append(st.Events, e)
	if n := len(st.Events) - maxProfileEvents; n > 0 {
		st.Events = slices.Delete(st.Events, 0, n)
	}
}

var (
	errModelProfileNotFound    = i18n.Err("assistant-model_profiles.err_not_found")
	errModelProfileEmpty       = settings.ErrNoModelProfiles
	errModelProfileConflict    = i18n.Err("assistant-model_profiles.err_conflict")
	errModelProfileNoRollback  = i18n.Err("assistant-model_profiles.err_no_rollback")
	errModelProfileAtomicStore = i18n.Err("assistant-model_profiles.err_atomic_store")
)

// ---- what is stored ----

func (s *Service) readModelProfiles(ctx context.Context) (modelProfiles, bool, error) {
	var ps modelProfiles
	st := s.store()
	if st == nil {
		return ps, false, i18n.Err("assistant-models.err_no_database")
	}
	ok, err := st.Setting(ctx, modelProfilesKey, &ps)
	// The profile the main chat's new conversations start in is never a model profile's (#4633): one stored holding
	// it anyway is read without it, so it neither shows a change it cannot make nor fails checkModelProfile at a
	// switch or an edit, and the next write stores it clean.
	for i := range ps.Profiles {
		p := &ps.Profiles[i]
		for id, b := range p.Purposes {
			if b.ConfigDir != "" {
				b.ConfigDir = ""
				p.Purposes[id] = b
			}
		}
		migrateSeededTiers(p)
	}
	return ps, ok, err
}

// seededTierNames are the two tiers Persona seeded under strength names before tiers were named by the kind of work
// (#14700), with the names they have now.
var seededTierNames = [][2]string{{"strong", "core"}, {"standard", "dev"}}

// seededTierAliases are the older names the seeded tier name answers to (strong for core, standard for dev), in a
// fresh slice. A capture gives them to the tiers it makes, as migrateSeededTiers gives them to a
// migrated tier, so a stored plan task, a start-defaults preset or an older client naming the old one resolves on
// every profile, whichever is in use.
func seededTierAliases(name string) []string {
	for _, names := range seededTierNames {
		if names[1] == name {
			return []string{names[0]}
		}
	}
	return nil
}

// migrateSeededTiers renames the two seeded tiers as p is read: strong to core, standard to dev, with the old name kept
// as an alias and nothing else changed, so a plan task, a start-defaults preset or an older client naming the old one
// resolves to the same launcher and model. The next write stores it. A tier the user made keeps its name, and so does
// a seeded one whose new name is taken.
func migrateSeededTiers(p *ModelProfile) {
	for _, names := range seededTierNames {
		from, to := names[0], names[1]
		t, ok := p.Tiers[from]
		if !ok {
			continue
		}
		if _, taken := p.LookupTier(to); taken {
			continue
		}
		tiers := maps.Clone(p.Tiers)
		delete(tiers, from)
		t.Aliases = append(slices.Clone(t.Aliases), from)
		t.Normalize()
		tiers[to] = t
		p.Tiers = tiers
	}
}

func (s *Service) readModelProfileState(ctx context.Context) (modelProfileState, error) {
	var state modelProfileState
	st := s.store()
	if st == nil {
		return state, i18n.Err("assistant-models.err_no_database")
	}
	_, err := st.Setting(ctx, modelProfileStateKey, &state)
	return state, err
}

// putModelProfileSettings requires an atomic store: a failed write must leave every setting untouched.
func (s *Service) putModelProfileSettings(ctx context.Context, values map[string]any) error {
	for _, value := range values {
		if r, ok := value.(modelRecord); ok {
			if err := checkExternalPurpose(r.Binding); err != nil {
				return err
			}
		}
	}
	st := s.store()
	if st == nil {
		return i18n.Err("assistant-models.err_no_database")
	}
	if tx, ok := st.(interface {
		PutSettings(context.Context, map[string]any) error
	}); ok {
		return tx.PutSettings(ctx, values)
	}
	return errModelProfileAtomicStore
}

// modelProfilesLocked reads the catalog (models.mu held). An unconfigured hub has the zero-value catalog.
func (s *Service) modelProfilesLocked(ctx context.Context) (modelProfiles, error) {
	if plan := ownerProfilePlanFrom(ctx); plan != nil {
		if !plan.loaded {
			ps, _, err := s.readModelProfiles(ctx)
			if err != nil {
				return modelProfiles{}, err
			}
			plan.profiles = cloneModelProfiles(ps)
			plan.loaded = true
		}
		// Every preparation receives its own deep copy. Only an explicit planned
		// catalog write advances the shared batch snapshot.
		return cloneModelProfiles(plan.profiles), nil
	}
	ps, _, err := s.readModelProfiles(ctx)
	return ps, err
}

// captureModels is the configuration as a profile would set it: every category's own choice, the model fields of the
// providers added in Persona those categories run on, and two tiers named by the kind of work (core: the main chat's
// choice, for core design and implementation; dev: the Agents', for development, debugging and research), each
// answering to its older name too (strong, standard), as a migrated one does.
func (s *Service) captureModels(ctx context.Context) (map[string]ModelBinding, map[string]LauncherModels, map[string]ModelTier, error) {
	return s.captureModelsWithOptions(ctx, false)
}

func (s *Service) captureModelsWithOptions(ctx context.Context, pinResolved bool) (map[string]ModelBinding, map[string]LauncherModels, map[string]ModelTier, error) {
	stored, err := s.readStoredLaunchers(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	ctx = withManagedSnapshot(ctx, stored)
	var providers []ModelProvider
	if pinResolved {
		providers = s.modelProviders(ctx)
	}
	purposes := map[string]ModelBinding{}
	used := map[string]bool{}
	tiers := map[string]ModelTier{}
	l := s.requestCtxLang(ctx)
	for _, id := range modelCategoryIDs {
		r, err := s.modelRecord(ctx, id)
		if err != nil {
			return nil, nil, nil, err
		}
		effective, err := s.resolveModelRecord(ctx, id, &r)
		if err != nil {
			return nil, nil, nil, err
		}
		b := r.Binding
		b.ConfigDir = ""
		if b.Provider == "" && b.Model != "" {
			if provider := s.migratableProvider(ctx, effective.Provider); provider != "" {
				b.Provider = provider
			}
		}
		var resolvedModel, resolvedEffort string
		if pinResolved {
			resolvedModel, resolvedEffort = s.resolveConcreteModelAndEffort(ctx, effective, true, stored)
			if b.Provider == "" && effective.Provider != "" {
				b.Provider = effective.Provider
			}
			if b.Model == "" && resolvedModel != "" {
				b.Model = resolvedModel
			}
			kind := ""
			for _, purpose := range modelPurposes {
				if purpose.ID == id {
					kind = purpose.Kind
					break
				}
			}
			var effProv *ModelProvider
			for i := range providers {
				if providers[i].ID == effective.Provider {
					effProv = &providers[i]
					break
				}
			}
			allowedEfforts := effortLevelsForPurpose(kind, effProv, "")
			if b.Effort == "" && resolvedEffort != "" && slices.Contains(allowedEfforts, resolvedEffort) {
				b.Effort = resolvedEffort
			}
			if proto.IsOrchestratorModelID(b.Model) {
				b.Effort = ""
				if p, err := s.modelPurposeDef(ctx, id); err == nil {
					if rb := s.resolveBindingFacts(ctx, l, p.ID, p.Name, p.Kind, p.Parent, p.MachineID, b, effective, "", false, providers, stored); rb != nil && rb.Orchestrator != nil {
						b.Orchestrator = rb.Orchestrator.Value()
					}
				}
			} else {
				b.Orchestrator = proto.OrchestratorConfig{}
			}
		}
		purposes[id] = b
		name, ok := strings.CutPrefix(effective.Provider, "launcher.")
		if !ok {
			continue
		}
		used[name] = true
		tier := map[string]string{"assistant": "core", "agent.new": "dev"}[id]
		if tier != "" {
			model := effective.Model
			effort := effective.Effort
			orch := effective.Orchestrator
			if pinResolved {
				model = resolvedModel
				effort = cmp.Or(effective.Effort, resolvedEffort)
				orch = b.Orchestrator
			} else if !proto.ValidModelID(model) {
				model = "" // configured before #1644 held models to the rule: the launcher's default, as applyModel runs it
			}
			if proto.IsOrchestratorModelID(model) {
				effort = ""
			} else if model != "" {
				orch = proto.OrchestratorConfig{}
			}
			tiers[tier] = ModelTier{Launcher: name, Model: model, Effort: effort, Orchestrator: orch,
				Description: i18n.T(l, "assistant-model_profiles.tier_"+tier), Aliases: seededTierAliases(tier)}
		}
	}
	launchers := map[string]LauncherModels{}
	for _, l := range stored {
		if !used[l.Name] {
			continue
		}
		var m LauncherModels
		for _, f := range launcherModelFields(&m, &l.ManagedLauncher) {
			if l.Kind == "api" && f.name != "model" {
				continue
			}
			if *f.launcher == "" && f.name != "small_model" && strings.HasSuffix(f.name, "_model") {
				continue
			}
			*f.set = profileValue(*f.launcher)
		}
		launchers[l.Name] = m
	}
	return purposes, launchers, tiers, nil
}

// ---- tiers ----

// withTier fills a start's launcher, model and effort from tier: what the start names itself wins, and the tier's
// model and effort go only with the tier's launcher.
func withTier(t ModelTier, launcher, model, effort *string) {
	if *launcher != "" && *launcher != t.Launcher {
		return
	}
	*launcher = t.Launcher
	if *model == "" {
		*model = t.Model
	}
	if *effort == "" {
		*effort = t.Effort
	}
}
