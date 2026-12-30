package models

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// Switch all models (docs/assistant/model-config.md "Switch all models") changes the defaults only: the conversation
// and Agent defaults (and background processing when include_background asks), optionally the explicit overrides under
// them, the scheduled tasks' own model fields and the active profile's Agent presets. Background processing (kb and its
// explicit overrides) stays unchanged by default because high-frequency background calls can trigger rate limits or risk
// controls on sign-in subscription launchers. It plans with the same evaluator, compatibility check and compare-and-set
// write as the override reset (models_override_plan.go) and returns the same signed undo receipt, so
// POST /api/v1/model-config/overrides/restore undoes it. Conversations that run on a model of their own follow the
// defaults only when follow_defaults asks; that part is not undone.

var errSwitchAllRequest = i18n.Err("assistant-models.err_switch_all_request")

func (c *Component) serveSwitchAll(w http.ResponseWriter, r *http.Request) {
	if !c.overrideWriteAllowed(w, r) {
		return
	}
	var body struct {
		assistantwire.ModelSwitchAllRequest
		DryRun *bool `json:"dry_run"` // distinguish false from an omitted or null write decision
	}
	if err := jsonv2.UnmarshalRead(http.MaxBytesReader(w, r.Body, assistantwire.ModelSwitchAllBodyMax), &body, jsonv2.RejectUnknownMembers(true)); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	in := body.ModelSwitchAllRequest
	in.Provider, in.Model, in.Effort = strings.TrimSpace(in.Provider), strings.TrimSpace(in.Model), strings.TrimSpace(in.Effort)
	if body.DryRun == nil || in.ExpectedRevision == "" || in.TiersMode != "" && !in.TiersMode.Valid() {
		apierr.Write(w, http.StatusBadRequest, errSwitchAllRequest)
		return
	}
	if in.TiersOnly && !in.IncludeTiers && len(in.Sources) < 2 {
		apierr.Write(w, http.StatusBadRequest, errSwitchAllRequest)
		return
	}
	if len(in.BalancedTiers) != 0 {
		if len(in.Sources) < 2 {
			apierr.Write(w, http.StatusBadRequest, errSwitchAllRequest)
			return
		}
		for i, name := range in.BalancedTiers {
			name = strings.TrimSpace(name)
			if name == "" {
				apierr.Write(w, http.StatusBadRequest, errSwitchAllRequest)
				return
			}
			in.BalancedTiers[i] = name
		}
		slices.Sort(in.BalancedTiers)
		in.BalancedTiers = slices.Compact(in.BalancedTiers)
	}
	if len(in.Sources) > 0 {
		if len(in.Sources) < 2 || len(in.Sources) > 3 {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-models.err_switch_all_balanced_count"))
			return
		}
		seen := make(map[string]bool, len(in.Sources))
		for i := range in.Sources {
			in.Sources[i].Provider = strings.TrimSpace(in.Sources[i].Provider)
			in.Sources[i].Model = strings.TrimSpace(in.Sources[i].Model)
			in.Sources[i].Effort = strings.TrimSpace(in.Sources[i].Effort)
			if in.Sources[i].Provider == "" || in.Sources[i].Effort != "" && !ValidPickEffort(in.Sources[i].Effort) {
				apierr.Write(w, http.StatusBadRequest, errSwitchAllRequest)
				return
			}
			if seen[in.Sources[i].Provider] {
				apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-models.err_switch_all_balanced_duplicate"))
				return
			}
			seen[in.Sources[i].Provider] = true
		}
		if in.Provider != "" && in.Provider != in.Sources[0].Provider {
			apierr.Write(w, http.StatusBadRequest, errSwitchAllRequest)
			return
		}
		in.Provider, in.Model, in.Effort = in.Sources[0].Provider, in.Sources[0].Model, in.Sources[0].Effort
	} else if in.Provider == "" || in.Effort != "" && !ValidPickEffort(in.Effort) {
		apierr.Write(w, http.StatusBadRequest, errSwitchAllRequest)
		return
	}
	in.DryRun = *body.DryRun
	ctx := r.Context()
	if !assistantPickerFullRequest(r) {
		ctx = context.WithValue(ctx, switchRuntimeReadDenied{}, true)
	}
	out, follow, err := c.switchAll(ctx, in)
	if err != nil {
		c.writeOverrideError(w, r, err)
		return
	}
	if out.Applied {
		c.overrideChanged(r.Context())
	}
	// Conversation picks have their own book and locks (model_pick.go); they are cleared after the settings write,
	// outside the model lock, and each one that cannot follow is reported instead of failing the switch.
	if !in.DryRun && len(follow) != 0 {
		c.followDefaults(r.Context(), &out, follow)
	}
	apierr.WriteJSON(w, out)
}

func (c *Component) switchAll(ctx context.Context, in assistantwire.ModelSwitchAllRequest) (assistantwire.ModelSwitchAllResult, []assistantwire.ModelConversationPick, error) {
	c.models.Mu.Lock()
	defer c.models.Mu.Unlock()
	out := assistantwire.ModelSwitchAllResult{
		DryRun: in.DryRun, Changes: []assistantwire.ModelSwitchChange{}, Skipped: []assistantwire.ModelSwitchSkipped{},
		Conversations: []assistantwire.ModelConversationPick{},
	}
	plan, err := c.newOverridePlan(ctx)
	if err != nil {
		return out, nil, err
	}
	catalog, err := c.projectInheritance(plan.live, plan.inputs, false)
	if err != nil {
		return out, nil, err
	}
	if catalog.OverridesRevision != in.ExpectedRevision {
		return out, nil, ErrModelConflict
	}
	var targets []switchTarget
	if len(in.Sources) > 0 {
		launchers := 0
		targets = make([]switchTarget, 0, len(in.Sources))
		for _, src := range in.Sources {
			p := overrideProvider(src.Provider, plan.inputs.providers)
			if p.ID == "" || p.Kind == "plugin" {
				return out, nil, &overrideIncompatible{"", assistantwire.ModelResetReasonConnectionUnconfigured, i18n.Err("assistant-models.err_switch_all_provider")}
			}
			if p.Kind == "launcher" {
				launchers++
			}
			targets = append(targets, switchTarget{req: src, provider: p})
		}
		if launchers < 2 {
			return out, nil, &overrideIncompatible{"", assistantwire.ModelResetReasonConnectionIncompatible, i18n.Err("assistant-models.err_switch_all_balanced_launchers")}
		}
	} else {
		provider := overrideProvider(in.Provider, plan.inputs.providers)
		target := switchTarget{req: assistantwire.ModelSwitchSourceTarget{Provider: in.Provider, Model: in.Model, Effort: in.Effort}, provider: provider}
		if provider.ID == "" && strings.HasPrefix(in.Provider, "launcher.") && !ExternalProvider(in.Provider) && ctx.Value(switchRuntimeReadDenied{}) != true {
			liveCtx := c.host.WithRequestDeviceMemo(ctx)
			machine := c.host.Settings(liveCtx).machineID
			listed, _ := c.runtimeModelSources(liveCtx, machine)
			if source, ok := switchRuntimeSources(machine, listed, plan.inputs.providers)[in.Provider]; ok {
				if in.FollowDefaults {
					return out, nil, &overrideIncompatible{"", assistantwire.ModelResetReasonConnectionIncompatible, i18n.Err("assistant-models.err_switch_runtime_follow")}
				}
				if !in.DryRun && in.RuntimePreview == "" {
					return out, nil, ErrModelConflict
				}
				p, err := c.readSwitchRuntimeCatalog(liveCtx, machine, source, "assistant")
				if err != nil {
					if !in.DryRun && in.RuntimePreview != "" {
						return out, nil, ErrModelConflict
					}
					return out, nil, &overrideIncompatible{"", assistantwire.ModelResetReasonCapabilityUnknown, err}
				}
				if !switchRuntimeBindingOffered(p, target.req.Model, target.req.Effort) {
					if !in.DryRun && in.RuntimePreview != "" {
						return out, nil, ErrModelConflict
					}
					return out, nil, &overrideIncompatible{"", assistantwire.ModelResetReasonConnectionIncompatible, i18n.Err("assistant-models.err_switch_runtime_model")}
				}
				target.provider, target.runtime, target.runtimeCtx = p, &source, liveCtx
			} else {
				target.provider = ModelProvider{} // stale/global inventory is not evidence of a runtime on this machine
			}
		}
		if target.provider.ID == "" || target.provider.Kind == "plugin" {
			if !in.DryRun && in.RuntimePreview != "" {
				return out, nil, ErrModelConflict
			}
			return out, nil, &overrideIncompatible{"", assistantwire.ModelResetReasonConnectionUnconfigured, i18n.Err("assistant-models.err_switch_all_provider")}
		}
		targets = []switchTarget{target}
	}
	sw := &switchAllPlan{plan: plan, catalog: catalog, in: in, provider: targets[0].provider, targets: targets, lang: c.RequestCtxLang(ctx), out: &out}
	out.Target = sw.summary(assistantwire.ModelBinding{Provider: targets[0].req.Provider, Model: targets[0].req.Model, Effort: targets[0].req.Effort})
	if sw.balanced() {
		out.Sources = make([]assistantwire.ModelSwitchBinding, len(targets))
		for i, t := range targets {
			out.Sources[i] = sw.summary(assistantwire.ModelBinding{Provider: t.req.Provider, Model: t.req.Model, Effort: t.req.Effort})
		}
	}
	if !in.TiersOnly {
		if err := sw.planPurposes(); err != nil {
			return out, nil, err
		}
	}
	if in.IncludeTiers || sw.balanced() {
		if err := sw.planTiers(); err != nil {
			return out, nil, err
		}
	}
	var pinned map[string]bool
	if !in.TiersOnly {
		pinned, err = sw.planPins(ctx)
		if err != nil {
			return out, nil, err
		}
	}
	out.Revision = catalog.OverridesRevision
	if len(plan.changes) != 0 {
		projected, err := c.projectInheritance(plan.next, plan.inputs, false)
		if err != nil {
			return out, nil, err
		}
		out.Revision = projected.OverridesRevision
	}
	var follow []assistantwire.ModelConversationPick
	if targets[0].runtime == nil && !in.TiersOnly && in.FollowDefaults {
		follow = sw.planFollow(pinned)
	}
	if targets[0].runtime != nil {
		token, err := c.runtimeSwitchPreview(sw)
		if err != nil {
			return out, nil, err
		}
		if in.DryRun {
			out.RuntimePreview = token
		} else if !hmac.Equal([]byte(token), []byte(in.RuntimePreview)) {
			return out, nil, ErrModelConflict
		}
	} else if in.RuntimePreview != "" {
		return out, nil, ErrModelConflict // never replay a runtime preview against a different source kind
	}
	if in.DryRun {
		return out, follow, nil
	}
	if rt := targets[0].runtime; rt != nil && (len(plan.changes) != 0 || len(follow) != 0) {
		// A plan can take time. Do not turn an earlier successful preview or planner read into a write to a now absent runtime.
		freshCtx, _ := devicelist.LiveContext(c.host.WithoutRequestDeviceMemo(ctx))
		freshCtx = WithLauncherRefresh(c.host.WithRequestDeviceMemo(freshCtx))
		machine := targets[0].provider.Machines[0]
		listed, _ := c.runtimeModelSources(freshCtx, machine)
		fresh, ok := switchRuntimeSources(machine, listed, plan.inputs.providers)[in.Provider]
		if !ok || fresh.Source != rt.Source || fresh.provider(machine).Agent != targets[0].provider.Agent ||
			rt.ModelRun && !fresh.ModelRun || rt.AgentStart && !fresh.AgentStart || c.host.Settings(freshCtx).machineID != machine {
			return out, nil, ErrModelConflict
		}
	}
	if len(plan.changes) == 0 && sw.tiers == nil {
		return out, follow, nil
	}
	undo := plan.undoForRows(sw.rowIDs, time.Now())
	undo.Tiers = sw.tiers
	receipt, err := c.sealOverrideUndo(undo)
	if err != nil {
		return out, nil, err
	}
	if len(receipt)+len(`{"undo_receipt":""}`) > assistantwire.ModelOverrideRestoreBodyMax {
		return out, nil, i18n.Err("assistant-models.err_override_undo_unavailable")
	}
	if err := plan.write(); err != nil {
		return out, nil, err
	}
	out.Applied, out.UndoReceipt = true, receipt
	return out, follow, nil
}

type switchRuntimeReadDenied struct{}

// The token holds no model or device data. It proves that the same manager planned this
// exact write and follow-up set, even when live runtime eligibility changes without changing
// the stored settings revision. The write still performs its normal revision and live checks.
func (c *Component) runtimeSwitchPreview(s *switchAllPlan) (string, error) {
	key, err := c.overrideUndoKey()
	if err != nil {
		return "", err
	}
	intent := s.in
	intent.DryRun, intent.RuntimePreview = false, ""
	result := *s.out
	result.DryRun, result.RuntimePreview = false, ""
	changes := make(map[string]json.RawMessage, len(s.plan.changes))
	for id, change := range s.plan.changes {
		changes[id] = change.row.raw
	}
	identity := s.targets[0]
	raw, err := json.Marshal(struct {
		Manager                assistantwire.ManagerID
		Machine, Source, Agent string
		Default                string
		Intent                 assistantwire.ModelSwitchAllRequest
		Result                 assistantwire.ModelSwitchAllResult
		Changes                map[string]json.RawMessage
	}{c.overrideManager(), identity.provider.Machines[0], identity.provider.Source, identity.provider.Agent, identity.provider.Model, intent, result, changes})
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("runtime-switch-preview-v1\x00"))
	mac.Write(raw)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

type switchTarget struct {
	req        assistantwire.ModelSwitchSourceTarget
	provider   ModelProvider
	runtime    *runtimeModelSource
	runtimeCtx context.Context
}

func switchRuntimeBindingOffered(p ModelProvider, model, effort string) bool {
	if model == "" && effort == "" {
		return true // no model or effort is pinned: the runtime uses its own default
	}
	model = cmp.Or(model, p.Model)
	return slices.ContainsFunc(p.Models, func(m proto.ProviderModel) bool {
		return m.ID == model && (effort == "" || slices.Contains(m.Efforts, effort))
	})
}

type switchAllPlan struct {
	plan                  *overridePlan
	catalog               inheritanceCatalog
	in                    assistantwire.ModelSwitchAllRequest
	provider              ModelProvider
	targets               []switchTarget
	lang                  i18n.Lang
	out                   *assistantwire.ModelSwitchAllResult
	rowIDs                []assistantwire.ModelPurposeID // the purpose rows the receipt restores, in plan order
	tiers                 *overrideUndoTiers
	runtimeRunCatalog     ModelProvider
	runtimeRunCatalogRead bool
}

func (s *switchAllPlan) balanced() bool { return len(s.targets) >= 2 }

func (s *switchAllPlan) summary(b assistantwire.ModelBinding) assistantwire.ModelSwitchBinding {
	p := overrideProvider(b.Provider, s.plan.inputs.providers)
	for _, target := range s.targets {
		if target.provider.ID == b.Provider {
			p = target.provider
			break
		}
	}
	return assistantwire.ModelSwitchBinding{
		Provider: b.Provider, ProviderName: p.Name, Model: b.Model, Effort: b.Effort,
	}
}

func (s *switchAllPlan) skip(kind assistantwire.ModelSwitchTargetKind, id, name string, code assistantwire.ModelSwitchSkipCode, reason string) {
	if reason == "" {
		reason = Mc(s.lang, "switch_skip_"+string(code))
	}
	s.out.Skipped = append(s.out.Skipped, assistantwire.ModelSwitchSkipped{Kind: kind, ID: assistantwire.ModelSwitchTargetID(id), Name: name, Code: code, Reason: reason})
}

// planPurposes plans the defaults first (keeping background processing unchanged unless include_background is set),
// then (when asked) the explicit overrides under them parent first, then the scheduled tasks' own model fields. A row
// whose change would leave an inheriting use unable to run is skipped, so the rest of the switch still applies.
func (s *switchAllPlan) planPurposes() error {
	byID := make(map[string]ModelPurpose, len(s.catalog.Purposes))
	for _, row := range s.catalog.Purposes {
		byID[row.ID] = row
	}
	for _, root := range assistantwire.ModelInheritanceRoots {
		row, ok := byID[string(root)]
		if !ok {
			continue
		}
		if root == assistantwire.ModelInheritanceRootKb && !s.in.IncludeBackground {
			s.skip(assistantwire.ModelSwitchTargetKindDefault, row.ID, row.Name, assistantwire.ModelSwitchSkipCodeBackgroundKept, "")
			continue
		}
		if err := s.switchRow(row, assistantwire.ModelSwitchTargetKindDefault); err != nil {
			return err
		}
	}
	var overrides, routines []ModelPurpose
	for _, row := range s.catalog.Purposes {
		if row.Inheritance == nil || row.Inheritance.Kind != assistantwire.ModelInheritanceKindChild || len(row.Inheritance.OverriddenFields) == 0 {
			continue
		}
		if IsTaskPurpose(row.ID) {
			routines = append(routines, row)
		} else if slices.ContainsFunc(row.Inheritance.OverriddenFields, func(f assistantwire.ModelOverrideField) bool {
			return f == assistantwire.ModelOverrideFieldProvider || f == assistantwire.ModelOverrideFieldModel
		}) {
			overrides = append(overrides, row)
		}
	}
	slices.SortStableFunc(overrides, func(a, b ModelPurpose) int { return cmp.Compare(inheritanceDepth(a), inheritanceDepth(b)) })
	if s.in.IncludeOverrides {
		for _, row := range overrides {
			if row.Inheritance != nil && row.Inheritance.RootID == assistantwire.ModelInheritanceRootKb && !s.in.IncludeBackground {
				s.skip(assistantwire.ModelSwitchTargetKindOverride, row.ID, row.Name, assistantwire.ModelSwitchSkipCodeBackgroundKept, "")
				continue
			}
			if err := s.switchRow(row, assistantwire.ModelSwitchTargetKindOverride); err != nil {
				return err
			}
		}
	}
	if s.in.ClearRoutineOverrides {
		for _, row := range routines {
			if err := s.resetRoutine(row); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *switchAllPlan) targetEffortFor(row ModelPurpose, target switchTarget) string {
	if target.req.Effort != "" {
		return target.req.Effort
	}
	if target.runtime != nil {
		// A one-shot can differ from the Assistant catalog: do not transfer inferred effort to it.
		if row.Kind == "api" || row.ID == "agent.new" {
			return ""
		}
		for _, m := range target.provider.Models {
			if m.ID == cmp.Or(target.req.Model, target.provider.Model) {
				return losslessEffort(row.ID, row.Effective.Effort, m.Efforts)
			}
		}
		return ""
	}
	if row.Kind != "launcher" && !(row.Kind == "api" && providerOffersAPIEffort(target.provider)) {
		return ""
	}
	levels, none := s.plan.next.c.switchEffortLevels(s.plan.next.ctx, target.provider, target.req.Model)
	if none {
		return ""
	}
	return losslessEffort(row.ID, row.Effective.Effort, levels)
}

func (s *switchAllPlan) switchRow(row ModelPurpose, kind assistantwire.ModelSwitchTargetKind) error {
	p, c := s.plan, s.plan.next.c
	id := row.ID
	// The catalog row has no editing details; the purpose detail has its fields and the providers it takes.
	full, err := c.ModelPurpose(p.live.ctx, id, p.inputs.providers)
	if err != nil {
		return err
	}
	full.Inheritance = row.Inheritance
	row = full
	if len(row.Fields) == 0 {
		s.skip(kind, id, row.Name, assistantwire.ModelSwitchSkipCodeReadOnly, "")
		return nil
	}
	var firstCode assistantwire.ModelSwitchSkipCode
	var firstReason string
	for _, cand := range s.targets {
		code, reason, matchedOrPlanned, err := s.trySwitchRow(row, kind, cand)
		if err != nil {
			return err
		}
		if matchedOrPlanned {
			if code != "" {
				s.skip(kind, id, row.Name, code, reason)
			}
			return nil
		}
		if firstCode == "" {
			firstCode, firstReason = code, reason
		}
	}
	s.skip(kind, id, row.Name, firstCode, firstReason)
	return nil
}

// Memory extensions use a memory segment in their public purpose ID. Check the
// runtime too, since a launcher can supply its default model implicitly.
func memoryPurpose(id string) bool {
	if !isExtensionPurpose(id) {
		return false
	}
	return slices.Contains(strings.FieldsFunc(strings.ToLower(id), func(r rune) bool {
		return r == '.' || r == '-' || r == '_'
	}), "memory")
}

func codexTarget(provider ModelProvider, model string) bool {
	name := strings.TrimPrefix(provider.ID, "launcher.")
	model = cmp.Or(model, provider.Model)
	model = strings.ToLower(cmp.Or(provider.ModelAliases[model], model))
	return isCodexReplacement(name, provider.Agent) || strings.HasPrefix(model, "gpt") || strings.Contains(model, "codex") || strings.Contains(model, "/gpt")
}

// trySwitchRow tries cand for row. matchedOrPlanned is true when row already matches cand (code is already_matches) or
// cand was planned as a change (code is ""); false when cand cannot run row so a balanced switch can try the next one.
func (s *switchAllPlan) trySwitchRow(row ModelPurpose, kind assistantwire.ModelSwitchTargetKind, cand switchTarget) (assistantwire.ModelSwitchSkipCode, string, bool, error) {
	p, c, ctx := s.plan, s.plan.next.c, s.plan.next.ctx
	id := row.ID
	if s.balanced() && (id == PurposeMain || memoryPurpose(id) && codexTarget(cand.provider, cand.req.Model)) {
		return assistantwire.ModelSwitchSkipCodeIncompatible, "", true, nil
	}
	providers := p.inputs.providers
	bindingProvider := cand.provider
	var runtimeAgent bool
	if cand.runtime != nil {
		machine := cand.provider.Machines[0]
		launcher := cand.runtime.ConfiguredLauncher
		runtimeAgent = row.ID == "agent.new" && row.MachineID == ""
		if runtimeAgent {
			var reason string
			launcher, bindingProvider, reason = c.checkSwitchRuntimeAgent(cand, machine)
			if reason != "" {
				return assistantwire.ModelSwitchSkipCodeIncompatible, Mc(s.lang, reason), false, nil
			}
		} else if reason := switchRuntimeRowReason(row, machine, *cand.runtime); reason != "" {
			return assistantwire.ModelSwitchSkipCodeIncompatible, Mc(s.lang, reason), false, nil
		}
		if row.Kind == "api" && cand.req.Effort != "" {
			// The Assistant thinking controls describe its conversation protocol, not model.run.
			return assistantwire.ModelSwitchSkipCodeIncompatible, Mc(s.lang, "switch_skip_runtime_model_run_effort"), false, nil
		}
		if row.Kind == "api" && cand.req.Model != "" {
			if !s.runtimeRunCatalogRead {
				s.runtimeRunCatalog, _ = c.readSwitchRuntimeCatalog(cand.runtimeCtx, machine, *cand.runtime, "")
				s.runtimeRunCatalogRead = true
			}
			if !switchRuntimeBindingOffered(s.runtimeRunCatalog, cand.req.Model, "") {
				return assistantwire.ModelSwitchSkipCodeIncompatible, Mc(s.lang, "err_switch_runtime_model"), false, nil
			}
		}
		if !c.ModelLauncherCompatible(row, launcher, c.StoredLaunchers(ctx)) {
			return assistantwire.ModelSwitchSkipCodeIncompatible, "", false, nil
		}
		row.ProviderIDs = append(slices.Clone(row.ProviderIDs), cand.provider.ID)
		providers = append([]ModelProvider{cand.provider}, providers...)
	} else if !slices.Contains(row.ProviderIDs, cand.provider.ID) {
		code := assistantwire.ModelSwitchSkipCodeIncompatible
		if row.Kind == "launcher" && cand.provider.Kind != "launcher" {
			code = assistantwire.ModelSwitchSkipCodeLauncherRequired
		}
		return code, "", false, nil
	}
	target := assistantwire.ModelBinding{Provider: cand.provider.ID, Model: cand.req.Model, Effort: s.targetEffortFor(row, cand)}
	if row.Kind == "launcher" {
		if err := CheckModelID(target.Model); err != nil {
			return assistantwire.ModelSwitchSkipCodeInvalidModel, i18n.Localize(err, s.lang), false, nil
		}
	}
	if switchMatches(row.Effective, target, bindingProvider.Model) {
		return assistantwire.ModelSwitchSkipCodeAlreadyMatches, "", true, nil
	}
	saved, err := p.readRow(id)
	if err != nil {
		return "", "", false, err
	}
	saved.raw = withBindingObject(saved.raw)
	next, before, err := saved.replace(id, switchFields(target))
	if err != nil {
		return "", "", false, err
	}
	// The same checks a single edit makes (models_routes.go): the final screening binding and the connection.
	effective, err := c.ResolveModelEdit(ctx, row, next.record.Binding)
	if refusal := (*triageWriteError)(nil); errors.As(err, &refusal) {
		return assistantwire.ModelSwitchSkipCodeTriageInUse, i18n.Localize(refusal.cause, s.lang), false, nil
	} else if err != nil {
		return "", "", false, err
	}
	var validation error
	if runtimeAgent {
		// The exact Agent host's catalog was checked above. Validate the preserved permission mode
		// here rather than rerunning the hub-wide default validator, which can probe other computers.
		if !PermissionModeSupportedForPurpose(row.ID, bindingProvider.Agent, bindingProvider.PermissionModes, effective.PermissionMode) {
			validation = i18n.Err("assistant-models.err_permission_mode_unsupported")
		}
	} else {
		validation = c.ValidateModel(ctx, row, effective, providers)
	}
	if err := validation; err != nil {
		return assistantwire.ModelSwitchSkipCodeIncompatible, i18n.Localize(err, s.lang), false, nil
	}
	proposed, err := p.next.evaluate(row, &next.record, nil)
	if err != nil {
		return "", "", false, err
	}
	checked := row
	checked.Override, checked.Effective = next.record.Binding, proposed.effective
	if ok, code := c.overrideCompatibility(ctx, &checked, proposed.from, bindingProvider); !ok.Or(false) {
		return assistantwire.ModelSwitchSkipCodeIncompatible, Mc(s.lang, "reset_"+string(code)), false, nil
	}
	p.changes[id] = overrideChange{row: next, before: before}
	if code, reason, skipped, err := s.checkInheritors(row, cand); err != nil || skipped {
		return code, reason, false, err
	}
	s.rowIDs = append(s.rowIDs, assistantwire.ModelPurposeID(id))
	s.out.Changes = append(s.out.Changes, assistantwire.ModelSwitchChange{
		Kind: kind, ID: assistantwire.ModelSwitchTargetID(id), Name: row.Name, Before: s.summary(row.Effective), After: s.summary(proposed.effective),
	})
	return "", "", true, nil
}

func switchRuntimeRowReason(row ModelPurpose, machine string, source runtimeModelSource) string {
	if visitorsPurpose(row.ID) || row.ID == kb.PurposeMeetingRoom && !guestIsolatedLauncher(source.Launcher) {
		return "switch_skip_runtime_isolation"
	}
	if row.MachineID == "" || row.MachineID != machine {
		return "reset_launcher_out_of_scope"
	}
	if row.Kind == "api" && !source.ModelRun {
		return "switch_skip_runtime_model_run"
	}
	if row.ID == "agent.new" && !source.AgentStart {
		return "switch_skip_runtime_agent"
	}
	return ""
}

func (c *Component) checkSwitchRuntimeAgent(cand switchTarget, machine string) (assistantwire.ConfiguredLauncher, ModelProvider, string) {
	var absent assistantwire.ConfiguredLauncher
	if !cand.runtime.AgentStart {
		return absent, ModelProvider{}, "switch_skip_runtime_agent"
	}
	// This reads metadata to detect collisions in the global Agent default; the model catalog
	// below is still queried only on the selected source's exact machine and start host.
	agent := c.agentNewRuntimeProvider(cand.runtimeCtx, cand.provider.ID)
	if agent == nil || c.runtimeAgentModelMachine(cand.runtimeCtx, *agent) != machine ||
		compat.Source(agent.Source) != compat.Source(cand.provider.Source) || agent.Agent != cand.provider.Agent {
		return absent, ModelProvider{}, "switch_skip_runtime_agent"
	}
	d, ok := c.host.Device(cand.runtimeCtx, machine)
	if !ok || !d.Online || d.ExternalInventory {
		return absent, ModelProvider{}, "switch_skip_runtime_agent"
	}
	ctx, cancel := context.WithTimeout(cand.runtimeCtx, LauncherSyncTimeout+2*PickerSlack())
	defer cancel()
	launchers, _, complete, err := c.runtimePickerLaunchers(ctx, d, AgentStartHost(d, ""), true)
	if err != nil || !complete {
		return absent, ModelProvider{}, "switch_skip_runtime_agent"
	}
	shown, _ := c.WithHealth(ctx, machine, launchers, "")
	for _, l := range shown {
		source := runtimeModelSource{ConfiguredLauncher: l.ConfiguredLauncher, AgentStart: true}
		p := source.provider(machine)
		if p.ID != cand.provider.ID || compat.Source(p.Source) != compat.Source(cand.provider.Source) || p.Agent != cand.provider.Agent {
			continue
		}
		if cand.req.Model != "" || cand.req.Effort != "" {
			p, err = c.readSwitchRuntimeCatalog(cand.runtimeCtx, machine, source, "agent.new")
			if err != nil || !switchRuntimeBindingOffered(p, cand.req.Model, cand.req.Effort) {
				return absent, ModelProvider{}, "switch_skip_runtime_agent_model"
			}
		}
		return source.ConfiguredLauncher, p, ""
	}
	return absent, ModelProvider{}, "switch_skip_runtime_agent"
}

// checkInheritors takes row's planned change back when a use that inherits it could no longer run, or when the
// screening model it leads to would break the plugins that need it, and returns the skip code and reason.
func (s *switchAllPlan) checkInheritors(row ModelPurpose, cand switchTarget) (assistantwire.ModelSwitchSkipCode, string, bool, error) {
	p := s.plan
	if cand.runtime != nil {
		for _, child := range s.catalog.Purposes {
			if child.ID == row.ID || !overrideEligible(child) {
				continue
			}
			if _, changed := p.changes[child.ID]; changed {
				continue
			}
			// An unset visitor Agent setting keeps the visitor's own launch policy, not the global Agent default.
			if child.ID == PurposeLarkxGuestAgent {
				stored, err := p.readRow(child.ID)
				if err != nil {
					return "", "", false, err
				}
				if stored.record.Binding == (assistantwire.ModelBinding{}) && len(stored.record.FallbackList()) == 0 {
					continue
				}
			}
			next, err := p.next.evaluate(child, nil, nil)
			if err != nil {
				return "", "", false, err
			}
			if next.effective == child.Effective {
				continue
			}
			provider := overrideProvider(next.effective.Provider, p.inputs.providers)
			child.Effective = next.effective
			if next.effective.Provider == cand.provider.ID {
				models := cand.provider
				if child.Kind == "api" && next.effective.Model != "" {
					models = s.runtimeRunCatalog
				}
				if switchRuntimeRowReason(child, cand.provider.Machines[0], *cand.runtime) != "" ||
					!switchRuntimeBindingOffered(models, next.effective.Model, next.effective.Effort) {
					delete(p.changes, row.ID)
					return assistantwire.ModelSwitchSkipCodeIncompatible, Mc(s.lang, "switch_skip_inheritor", i18n.Args{"use": child.Name}), true, nil
				}
				provider = cand.provider
			}
			if ok, _ := p.next.c.overrideCompatibility(p.next.ctx, &child, next.from, provider); !ok.Or(false) {
				delete(p.changes, row.ID)
				return assistantwire.ModelSwitchSkipCodeIncompatible, Mc(s.lang, "switch_skip_inheritor", i18n.Args{"use": child.Name}), true, nil
			}
		}
	}
	// An unchanged child record can still receive a new model through its parent.
	if s.balanced() {
		for _, child := range s.catalog.Purposes {
			if child.ID != PurposeMain && !memoryPurpose(child.ID) {
				continue
			}
			next, err := p.next.evaluate(child, nil, nil)
			if err != nil {
				return "", "", false, err
			}
			b := next.effective
			if b != child.Effective && (child.ID == PurposeMain || codexTarget(overrideProvider(b.Provider, p.inputs.providers), b.Model)) {
				delete(p.changes, row.ID)
				return assistantwire.ModelSwitchSkipCodeIncompatible, Mc(s.lang, "switch_skip_inheritor", i18n.Args{"use": child.Name}), true, nil
			}
		}
	}
	var err error
	if cand.runtime == nil {
		err = p.checkRetained(s.catalog)
	}
	if err == nil {
		err = p.next.checkFinalTriage(p.live, false)
	}
	var incompatible *overrideIncompatible
	var refusal *triageWriteError
	switch {
	case err == nil:
		return "", "", false, nil
	case errors.As(err, &incompatible):
		delete(p.changes, row.ID)
		name := string(incompatible.id)
		if inheritor, ok := p.purpose(name); ok {
			name = inheritor.Name
		}
		return assistantwire.ModelSwitchSkipCodeIncompatible, Mc(s.lang, "switch_skip_inheritor", i18n.Args{"use": name}), true, nil
	case errors.As(err, &refusal):
		delete(p.changes, row.ID)
		return assistantwire.ModelSwitchSkipCodeTriageInUse, i18n.Localize(refusal.cause, s.lang), true, nil
	}
	return "", "", false, err
}

// resetRoutine clears a scheduled task's own model fields so it follows the defaults, like the override reset does.
func (s *switchAllPlan) resetRoutine(row ModelPurpose) error {
	p, c, ctx := s.plan, s.plan.next.c, s.plan.next.ctx
	saved, err := p.readRow(row.ID)
	if err != nil {
		return err
	}
	next, before, err := saved.replace(row.ID, overrideFields{})
	if err != nil {
		return err
	}
	proposed, err := p.next.evaluate(row, &next.record, nil)
	if err != nil {
		return err
	}
	checked := row
	checked.Override, checked.Effective = next.record.Binding, proposed.effective
	if cand := s.targets[0]; cand.runtime != nil && proposed.effective.Provider == cand.provider.ID {
		if reason := switchRuntimeRowReason(checked, cand.provider.Machines[0], *cand.runtime); reason != "" {
			s.skip(assistantwire.ModelSwitchTargetKindRoutine, row.ID, row.Name, assistantwire.ModelSwitchSkipCodeIncompatible, Mc(s.lang, reason))
			return nil
		}
		if !switchRuntimeBindingOffered(cand.provider, proposed.effective.Model, proposed.effective.Effort) {
			s.skip(assistantwire.ModelSwitchTargetKindRoutine, row.ID, row.Name, assistantwire.ModelSwitchSkipCodeIncompatible, Mc(s.lang, "err_switch_runtime_model"))
			return nil
		}
	}
	reset := c.describeOverrideReset(ctx, checked, proposed.from, saved.record.Role, p.inputs.providers)
	if !reset.Compatible.Or(false) {
		s.skip(assistantwire.ModelSwitchTargetKindRoutine, row.ID, row.Name, assistantwire.ModelSwitchSkipCodeIncompatible, reset.Reason)
		return nil
	}
	p.changes[row.ID] = overrideChange{row: next, before: before}
	s.rowIDs = append(s.rowIDs, assistantwire.ModelPurposeID(row.ID))
	s.out.Changes = append(s.out.Changes, assistantwire.ModelSwitchChange{
		Kind: assistantwire.ModelSwitchTargetKindRoutine, ID: assistantwire.ModelSwitchTargetID(row.ID), Name: row.Name, Before: s.summary(row.Effective), After: s.summary(proposed.effective),
	})
	return nil
}

// switchFields is the reset contract's fields for target: provider, model and effort as given ("" removes the field,
// so the provider's own default applies), and no orchestrator settings, which belong to the provider switched away
// from.
func switchFields(target assistantwire.ModelBinding) overrideFields {
	fields := overrideFields{Binding: map[assistantwire.ModelOverrideField]json.RawMessage{}}
	set := func(field assistantwire.ModelOverrideField, v string) {
		if v != "" {
			raw, _ := json.Marshal(v)
			fields.Binding[field] = raw
		}
	}
	set(assistantwire.ModelOverrideFieldProvider, target.Provider)
	set(assistantwire.ModelOverrideFieldModel, target.Model)
	set(assistantwire.ModelOverrideFieldEffort, target.Effort)
	return fields
}

// withBindingObject gives a missing or binding-less record an empty binding object, so the reset contract's replace
// can write into it. A record that is absent becomes a new row (its database revision 0 means "must not exist").
func withBindingObject(raw json.RawMessage) json.RawMessage {
	var doc map[string]json.RawMessage
	if len(raw) != 0 && json.Unmarshal(raw, &doc) != nil {
		return raw
	}
	if doc == nil {
		doc = map[string]json.RawMessage{}
	}
	if b, ok := doc["binding"]; ok && len(b) != 0 && string(b) != "null" {
		return raw
	}
	doc["binding"] = json.RawMessage("{}")
	out, err := json.Marshal(doc)
	if err != nil {
		return raw
	}
	return out
}

// switchMatches says whether a row already runs target. A target with no model means the source's own default
// (sourceDefault), not any model: a row pinned to another model of the source still changes. When the source's default
// cannot be told, only a row that also names no model matches.
func switchMatches(effective, target assistantwire.ModelBinding, sourceDefault string) bool {
	if effective.Provider != target.Provider || effective.Effort != target.Effort {
		return false
	}
	if effective.Model == target.Model {
		return true
	}
	want := cmp.Or(target.Model, sourceDefault)
	return want != "" && effective.Model == want
}
