package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// The assistant can edit live roles or saved model-profile tiers through persona_settings.
// The catalog revision and before-image protect the exact change the owner approved.

// ErrNoModelProfiles is returned by settings that require a saved model profile.
var ErrNoModelProfiles = i18n.Err("assistant-model_profiles.err_no_profiles")

// LiveTierProfileID distinguishes the live catalog from a saved profile in the settings approval flow.
const LiveTierProfileID = "@roles"

var modelTierName = lazyre.New(`^[a-z0-9_-]{1,24}$`)

// ValidTierName reports whether name can identify a model tier.
func ValidTierName(name string) bool { return modelTierName.MatchString(name) }

// tierEdit is model_profiles.tiers' set value. A field left out keeps the tier's own. The flat fields are the first
// candidate's: a different launcher drops its old model and effort (they were the old launcher's), as a provider change
// does in Model Settings, and keeps the other candidates. Candidates, when given, replace the whole ordered list (the
// flat fields then edit its first); aliases, when given, replace the older names the tier answers to. Tier may name a
// tier by an alias.
type tierEdit struct {
	Tier            string                         `json:"tier"`
	Launcher        *string                        `json:"launcher"`
	Model           *string                        `json:"model"`
	Effort          *string                        `json:"effort"`
	Speed           *string                        `json:"speed"`
	PermissionMode  *string                        `json:"permission_mode"`
	CandidatePolicy *string                        `json:"candidate_policy"`
	Host            *string                        `json:"host"`
	Description     *string                        `json:"description"`
	DisplayName     *string                        `json:"display_name"`
	Prompt          *string                        `json:"prompt"`
	Candidates      *[]assistantwire.TierCandidate `json:"candidates"`
	Aliases         *[]string                      `json:"aliases"`
	Profiles        []string                       `json:"profiles"`
	Remove          bool                           `json:"remove"`
}

// tierChange is what a set does to one profile: the tier (its own name, an alias resolved) before and after (nil: none).
type tierChange struct {
	ID, Name, Tier string
	Before, After  *assistantwire.ModelTier
}

// editTiers applies e to profiles (fresh from the store; changed in place) and says what changed in which profile. Only the
// tiers are checked: something else in a profile that no longer holds (a deleted provider) does not stop a tier edit.
func editTiers(ctx context.Context, h tierHost, profiles []assistantwire.ModelProfile, e tierEdit, now time.Time) ([]tierChange, error) {
	if len(profiles) == 0 {
		return nil, ErrNoModelProfiles
	}
	targets := e.Profiles
	if len(targets) == 0 {
		for _, p := range profiles {
			targets = append(targets, p.ID)
		}
	}
	var changes []tierChange
	for _, id := range targets {
		i := slices.IndexFunc(profiles, func(p assistantwire.ModelProfile) bool { return p.ID == id })
		if i < 0 {
			return nil, fmt.Errorf("no model profile %q (profiles: %s)", id, profileIDs(profiles))
		}
		p := profiles[i]
		p.Tiers = maps.Clone(p.Tiers)
		name := e.Tier
		if own, ok := p.LookupTier(e.Tier); ok {
			name = own // an alias edits the tier that answers to it
		}
		was, had := p.Tiers[name]
		if p.ID == LiveTierProfileID && name == "supervise" && e.Remove {
			return nil, i18n.Err("assistant-model_profiles.err_role_builtin")
		}
		if e.Remove {
			if !had {
				continue
			}
			delete(p.Tiers, name)
		} else {
			t := was
			if e.Candidates != nil {
				t.Candidates = slices.Clone(*e.Candidates)
				for i := range t.Candidates {
					c := &t.Candidates[i]
					c.Launcher, c.Model, c.Effort = strings.TrimSpace(c.Launcher), strings.TrimSpace(c.Model), strings.TrimSpace(c.Effort)
					c.Speed, c.PermissionMode = strings.TrimSpace(c.Speed), strings.TrimSpace(c.PermissionMode)
				}
				if len(t.Candidates) == 0 {
					return nil, fmt.Errorf("tier %s needs at least one candidate", e.Tier)
				}
				t.Normalize()
			}
			first := t.First()
			if e.Launcher != nil && strings.TrimSpace(*e.Launcher) != first.Launcher {
				first = assistantwire.TierCandidate{Launcher: strings.TrimSpace(*e.Launcher)}
			}
			for _, f := range []struct {
				set  *string
				into *string
			}{{e.Model, &first.Model}, {e.Effort, &first.Effort}, {e.Speed, &first.Speed}, {e.PermissionMode, &first.PermissionMode},
				{e.CandidatePolicy, &t.CandidatePolicy}, {e.Description, &t.Description}, {e.DisplayName, &t.DisplayName}, {e.Prompt, &t.Prompt}} {
				if f.set != nil {
					*f.into = strings.TrimSpace(*f.set)
				}
			}
			t.SetFirst(first)
			if e.Host != nil {
				t.Host = e.Host
			}
			if e.Aliases != nil {
				t.Aliases = slices.Clone(*e.Aliases)
			}
			t.Normalize()
			if !had && t.Launcher == "" {
				return nil, fmt.Errorf("%s (%s) has no tier %s yet: give its launcher to add it there, or name other profiles", p.Name, p.ID, e.Tier)
			}
			if had && t.Equal(was) {
				continue
			}
			if p.Tiers == nil {
				p.Tiers = map[string]assistantwire.ModelTier{}
			}
			p.Tiers[name] = t
		}
		var before *assistantwire.ModelTier
		if had {
			before = &was
		}
		if err := h.CheckEditedTiers(ctx, p.Tiers, name, before); err != nil {
			return nil, fmt.Errorf("%s (%s): %w", p.Name, p.ID, err)
		}
		if len(p.Tiers) == 0 {
			p.Tiers = nil
		}
		c := tierChange{ID: p.ID, Name: p.Name, Tier: name}
		if had {
			c.Before = &was
		}
		if t, ok := p.Tiers[name]; ok {
			c.After = &t
		}
		p.UpdatedAt = now
		profiles[i] = p
		changes = append(changes, c)
	}
	if e.Remove && len(changes) == 0 {
		return nil, fmt.Errorf("no profile named has a tier %s", e.Tier)
	}
	return changes, nil
}

// sameTierChanges: whether two sets of changes are the same, profile by profile.
func sameTierChanges(a, b []tierChange) bool {
	same := func(x, y *assistantwire.ModelTier) bool { return (x == nil) == (y == nil) && (x == nil || x.Equal(*y)) }
	return slices.EqualFunc(a, b, func(x, y tierChange) bool {
		return x.ID == y.ID && x.Tier == y.Tier && same(x.Before, y.Before) && same(x.After, y.After)
	})
}

func profileIDs(ps []assistantwire.ModelProfile) string {
	ids := make([]string, 0, len(ps))
	for _, p := range ps {
		ids = append(ids, p.ID)
	}
	return strings.Join(ids, ", ")
}

// CheckTierLauncher reports whether a launcher can start an Agent on any computer. The cached computer
// inventory is refreshed before rejecting an unknown launcher.
func CheckTierLauncher(ctx context.Context, h tierHost, name string) error {
	if proto.IsExternalLauncher(name) {
		return i18n.Err("external-adapter.purpose_unsupported")
	}
	if name == "" || name == "claude" {
		return nil // tier validation rejects a missing launcher
	}
	known := []string{"claude"}
	for launcher, usable := range h.ManagedTierLaunchers(ctx) {
		if launcher == name {
			if !usable {
				return i18n.Err("assistant-models.err_api_as_launcher")
			}
			return nil
		}
		if usable {
			known = append(known, launcher)
		}
	}
	for _, refresh := range []bool{false, true} {
		for _, launcher := range h.ComputerTierLaunchers(ctx, refresh) {
			if launcher == name {
				return nil
			}
			known = append(known, launcher)
		}
	}
	slices.Sort(known)
	return fmt.Errorf("no computer has a launcher %q (launchers: %s)", name, strings.Join(slices.Compact(known), ", "))
}

// TierProposal is an edit prepared for approval at a specific catalog revision.
type TierProposal struct {
	summary  string
	revision int64
	changes  []tierChange
	after    map[string]assistantwire.ModelProfile
	cardText func(i18n.Lang) string
	apply    func(context.Context) (string, error)
}

// Summary explains an edit that has nothing to change.
func (p *TierProposal) Summary() string { return p.summary }

// Revision is the catalog revision the owner reviews.
func (p *TierProposal) Revision() int64 { return p.revision }

// EvaluateGuard checks the proposal's per-profile tier changes against the metered API and bypassPermissions guards.
func (p *TierProposal) EvaluateGuard(isAPILauncher func(string) bool, apiWarning func(launcher, model string) string) PayloadGuardVerdict {
	return evaluateTierEditGuard(p.changes, isAPILauncher, apiWarning)
}

// BeforeSnapshot encodes the revision and prior tier state for every affected profile.
func (p *TierProposal) BeforeSnapshot() json.RawMessage {
	type entry struct {
		Profile string                   `json:"profile"`
		Tier    string                   `json:"tier"`
		Value   *assistantwire.ModelTier `json:"value"`
	}
	items := make([]entry, 0, len(p.changes))
	for _, c := range p.changes {
		items = append(items, entry{Profile: c.ID, Tier: c.Tier, Value: c.Before})
	}
	raw, _ := json.Marshal(struct {
		Revision int64   `json:"revision"`
		Changes  []entry `json:"changes"`
	}{Revision: p.revision, Changes: items})
	return raw
}

// AfterSnapshot encodes the post-edit tier state for every affected profile.
func (p *TierProposal) AfterSnapshot() json.RawMessage {
	type entry struct {
		Profile string                   `json:"profile"`
		Tier    string                   `json:"tier"`
		Value   *assistantwire.ModelTier `json:"value"`
	}
	items := make([]entry, 0, len(p.changes))
	for _, c := range p.changes {
		items = append(items, entry{Profile: c.ID, Tier: c.Tier, Value: c.After})
	}
	raw, _ := json.Marshal(struct {
		Revision int64   `json:"revision"`
		Changes  []entry `json:"changes"`
	}{Revision: p.revision, Changes: items})
	return raw
}

// RestoreArgs builds exact persona_settings arguments to revert every changed profile back to its before tier state.
func (p *TierProposal) RestoreArgs() json.RawMessage {
	buildVal := func(c tierChange) json.RawMessage {
		var profiles []string
		if c.ID != LiveTierProfileID {
			profiles = []string{c.ID}
		}
		if c.Before == nil {
			raw, _ := json.Marshal(struct {
				Tier     string   `json:"tier"`
				Profiles []string `json:"profiles,omitempty"`
				Remove   bool     `json:"remove"`
			}{Tier: c.Tier, Profiles: profiles, Remove: true})
			return raw
		}
		host := ""
		if c.Before.Host != nil {
			host = *c.Before.Host
		}
		aliases := c.Before.Aliases
		if aliases == nil {
			aliases = []string{}
		}
		raw, _ := json.Marshal(struct {
			Tier            string                        `json:"tier"`
			Profiles        []string                      `json:"profiles,omitempty"`
			Candidates      []assistantwire.TierCandidate `json:"candidates"`
			CandidatePolicy string                        `json:"candidate_policy"`
			Host            string                        `json:"host"`
			Description     string                        `json:"description"`
			DisplayName     string                        `json:"display_name,omitempty"`
			Prompt          string                        `json:"prompt,omitempty"`
			Aliases         []string                      `json:"aliases"`
		}{
			Tier:            c.Tier,
			Profiles:        profiles,
			Candidates:      c.Before.List(),
			CandidatePolicy: c.Before.CandidatePolicy,
			Host:            host,
			Description:     c.Before.Description,
			DisplayName:     c.Before.DisplayName,
			Prompt:          c.Before.Prompt,
			Aliases:         aliases,
		})
		return raw
	}
	if len(p.changes) == 1 {
		raw, _ := json.Marshal(struct {
			Action string          `json:"action"`
			Key    string          `json:"key"`
			Value  json.RawMessage `json:"value"`
		}{Action: "set", Key: "model_profiles.tiers", Value: buildVal(p.changes[0])})
		return raw
	}
	type batchItem struct {
		Action string          `json:"action"`
		Key    string          `json:"key"`
		Value  json.RawMessage `json:"value"`
	}
	items := make([]batchItem, 0, len(p.changes))
	for _, c := range p.changes {
		items = append(items, batchItem{Action: "set", Key: "model_profiles.tiers", Value: buildVal(c)})
	}
	raw, _ := json.Marshal(struct {
		Action  string      `json:"action"`
		Changes []batchItem `json:"changes"`
	}{Action: BatchAction, Changes: items})
	return raw
}

// ProfilesAfter is the after-image for the profiles the proposal changes.
func (p *TierProposal) ProfilesAfter() map[string]assistantwire.ModelProfile { return p.after }

// EditsLiveRoles reports whether this proposal writes the live role catalog directly.
func (p *TierProposal) EditsLiveRoles() bool { _, ok := p.after[LiveTierProfileID]; return ok }

// CardText renders the proposed changes in the owner's language.
func (p *TierProposal) CardText(l i18n.Lang) string { return p.cardText(l) }

// Apply saves the approved change if the catalog still matches its preview.
func (p *TierProposal) Apply(ctx context.Context) (string, error) { return p.apply(ctx) }

// PrepareTierEdit validates the edit and prepares its approval card.
func PrepareTierEdit(ctx context.Context, h tierHost, v json.RawMessage) (*TierProposal, error) {
	var e tierEdit
	dec := json.NewDecoder(bytes.NewReader(v))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		return nil, fmt.Errorf("value must be an object: %s (%v)", ModelTiersValue, err)
	}
	e.Tier = strings.TrimPrefix(strings.TrimSpace(e.Tier), "@")
	if !ValidTierName(e.Tier) {
		return nil, i18n.Err("assistant-model_profiles.err_tier_name", i18n.Args{"tier": e.Tier})
	}
	given := e.Launcher != nil || e.Model != nil || e.Effort != nil || e.Speed != nil || e.PermissionMode != nil || e.CandidatePolicy != nil ||
		e.Host != nil || e.Description != nil || e.DisplayName != nil || e.Prompt != nil || e.Candidates != nil || e.Aliases != nil
	switch {
	case e.Remove && given:
		return nil, errors.New("remove takes only tier and profiles")
	case !e.Remove && !given:
		return nil, errors.New("give what to set (launcher, model, effort, speed, permission_mode, candidate_policy, host, display_name, description, prompt, candidates, aliases), or remove: true")
	}
	var launchers []string
	if e.Candidates != nil {
		for _, c := range *e.Candidates {
			launchers = append(launchers, strings.TrimSpace(c.Launcher))
		}
	}
	if e.Launcher != nil {
		launchers = append(launchers, strings.TrimSpace(*e.Launcher))
	}
	role := e.Tier
	if len(e.Profiles) != 0 {
		role = ""
	}
	revision, profiles, err := h.ReadTierProfiles(ctx, role)
	if err != nil {
		return nil, err
	}
	changes, err := editTiers(ctx, h, profiles, e, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	for _, l := range slices.Compact(slices.Sorted(slices.Values(launchers))) {
		// Before the card, and outside models.mu: a computer may be asked for its launchers.
		if err := CheckTierLauncher(ctx, h, l); err != nil {
			return nil, err
		}
	}
	for _, c := range changes {
		if c.After == nil {
			continue
		}
		for _, cand := range c.After.List() {
			if cand.PermissionMode != "" && !slices.Contains(h.TierPermissionModes(ctx, cand.Launcher), cand.PermissionMode) {
				return nil, fmt.Errorf("%s (%s): %w", c.Name, c.ID, i18n.Err("assistant-models.err_permission_mode_unsupported"))
			}
		}
	}
	if len(changes) == 0 {
		return &TierProposal{summary: "Nothing to change: tier " + e.Tier + " already has those settings."}, nil
	}
	if h.Store() == nil {
		return nil, errors.New("no database on this hub")
	}
	profileAfter := map[string]assistantwire.ModelProfile{}
	for _, change := range changes {
		if i := slices.IndexFunc(profiles, func(p assistantwire.ModelProfile) bool { return p.ID == change.ID }); i >= 0 {
			profileAfter[change.ID] = profiles[i]
		}
	}
	return &TierProposal{revision: revision, changes: changes, after: profileAfter, cardText: func(l i18n.Lang) string {
		lines := make([]string, 0, len(changes))
		for _, c := range changes {
			lines = append(lines, i18n.T(l, "assistant-settings_tool.change_model_tier", i18n.Args{"profile": c.Name, "tier": c.Tier,
				"before": TierCardText(l, c.Before), "after": TierCardText(l, c.After)}))
		}
		return strings.Join(lines, "\n")
	},
		apply: func(ctx context.Context) (string, error) { return saveTierEdit(ctx, h, revision, e, changes) },
	}, nil
}

// TierCardText is a tier as the approval card shows it in l: every candidate, in order.
func TierCardText(l i18n.Lang, t *assistantwire.ModelTier) string {
	if t == nil {
		return i18n.T(l, "assistant-settings_tool.none")
	}
	text := t.AllRuns()
	if t.DisplayName != "" {
		text = t.DisplayName + " · " + text
	}
	if t.Description != "" {
		text += " — " + t.Description
	}
	if t.CandidatePolicy == assistantwire.CandidatePolicyOrdered {
		text += " — " + i18n.T(l, "assistant-model_profiles.candidate_policy_ordered")
	}
	text = ClipCardValue(l, text)
	if t.Prompt != "" {
		text += "\n" + t.Prompt
	}
	return text
}

// ClipCardValue renders a setting value on one line of an approval card.
func ClipCardValue(l i18n.Lang, text string) string {
	if strings.TrimSpace(text) == "" {
		text = i18n.T(l, "assistant-settings_tool.none")
	}
	return textfmt.Clip(textfmt.OneLine(text), 120)
}

// saveTierEdit commits only the exact change the owner reviewed.
func saveTierEdit(ctx context.Context, h tierHost, revision int64, e tierEdit, card []tierChange) (string, error) {
	var done, without []string
	live := card[0].ID == LiveTierProfileID
	_, err := h.SaveTierProfiles(ctx, live, func(current int64, profiles []assistantwire.ModelProfile, now time.Time) ([]string, error) {
		stale := fmt.Errorf("the model profiles changed after the card was shown, so nothing was saved: set it again for a new card (%w)", approvalops.ErrStale)
		if current != revision {
			return nil, stale
		}
		changes, err := editTiers(ctx, h, profiles, e, now)
		if err != nil {
			return nil, err
		}
		if !sameTierChanges(changes, card) {
			return nil, stale
		}
		paths := make([]string, 0, len(changes))
		for _, c := range changes {
			paths = append(paths, c.ID+".tiers."+c.Tier)
			if live {
				done = append(done, c.Name)
			} else {
				done = append(done, c.ID)
			}
		}
		for _, p := range profiles {
			if _, ok := p.LookupTier(e.Tier); !ok {
				without = append(without, p.ID)
			}
		}
		return paths, nil
	})
	if err != nil {
		return "", err
	}
	verb := "Saved tier "
	if e.Remove {
		verb = "Removed tier "
	}
	text := verb + e.Tier + " in " + strings.Join(done, ", ") + "."
	if len(without) > 0 && !e.Remove {
		text += " Profiles without it (a start on it fails while one of them is in use): " + strings.Join(without, ", ") + "."
	}

	return text, nil
}

// ListModelTiers shows live roles and saved profiles, with the catalog in use marked.
func ListModelTiers(ctx context.Context, h tierHost) (string, error) {
	active, profiles, err := h.ListTierProfiles(ctx)
	if err != nil {
		return "", err
	}
	if len(profiles) == 0 {
		return "", ErrNoModelProfiles
	}
	var b strings.Builder
	for _, p := range profiles {
		b.WriteString("- " + p.Name + " (" + p.ID + ")")
		if p.ID == active || p.ID == LiveTierProfileID {
			b.WriteString(", in use")
		}
		b.WriteByte(':')
		if len(p.Tiers) == 0 {
			b.WriteString(" no tiers")
		}
		for _, name := range slices.Sorted(maps.Keys(p.Tiers)) {
			t := p.Tiers[name]
			b.WriteString("\n  - @" + name)
			if t.DisplayName != "" {
				b.WriteString(" · " + t.DisplayName)
			}
			b.WriteString(" = " + t.AllRuns())
			if t.Description != "" {
				b.WriteString(" — " + t.Description)
			}
			if t.Prompt != "" {
				b.WriteString("\n    " + textfmt.OneLine(t.Prompt))
			}
			if t.CandidatePolicy == assistantwire.CandidatePolicyOrdered {
				b.WriteString(" [ordered candidates]")
			}
			if len(t.Aliases) > 0 {
				b.WriteString(" (also answers to " + strings.Join(t.Aliases, ", ") + ")")
			}
		}
		b.WriteByte('\n')
	}

	b.WriteString("Effort levels: " + strings.Join(proto.EffortLevels, ", ") + ".")
	return b.String(), nil
}

// ModelTiersValue is the shape of model_profiles.tiers' set value, as the setting's list entry says it.
const ModelTiersValue = `{"tier": a name (lowercase letters, digits, _ -), "launcher": a launcher name, "model": a model id ("" the launcher's default), ` +
	`"effort": a level ("" the launcher's), "speed": standard | fast | ultrafast ("" the launcher's), ` +
	`"host": agy or an enabled engine such as herdr ("" clears the tier host), ` +
	`"permission_mode": default | acceptEdits | plan | auto | bypassPermissions ("" the launcher's), "display_name": optional label (at most 80 characters), "description": when to use or avoid it (one line, at most 500 characters), "prompt": optional role instruction (at most 2000 characters), ` +
	`"candidate_policy": pace | ordered ("" or "pace" is the default linear pacing; "ordered" prefers the declared order while every window is above its reserve), ` +
	`"candidates": [{"launcher", "model", "effort", "speed", "permission_mode"}, …] the ordered launchers the tier may run on, at most 6 (the hub takes the first usable one; the flat fields are the first), ` +
	`"aliases": [older names the tier answers to], "profiles": [profile ids] (default: live roles when no profile is active, otherwise every saved profile), "remove": true to delete it}; ` +
	`a field left out keeps the tier's own (a different launcher drops the first candidate's old model, effort, speed and permission_mode), a new tier needs its launcher`
