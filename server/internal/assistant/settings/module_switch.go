package settings

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// ModuleSwitch is the saved choice of which modules to run.
type ModuleSwitch db.ModuleSwitch

// ModuleOptIns combines the opt-ins known by every build with those declared by its modules.
func ModuleOptIns(extra []string) []string {
	out := slices.Clone(modapi.OptInModules())
	for _, id := range extra {
		if id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// Off evaluates the saved choices against the manifests in this build.
func (sw ModuleSwitch) Off(mods []modapi.Module) []string {
	var extra []string
	for _, m := range mods {
		if info := m.Info(); info.DefaultOff() {
			extra = append(extra, info.ID)
		}
	}
	return sw.OffFor(ModuleOptIns(extra))
}

// OffFor expands choices that imply other modules are off and includes opt-ins the owner did not enable.
func (sw ModuleSwitch) OffFor(optIn []string) []string {
	off := modapi.WithImpliedOff(sw.Disabled)
	for _, id := range optIn {
		if !slices.Contains(sw.Enabled, id) && !slices.Contains(off, id) {
			off = append(off, id)
		}
	}
	return off
}

func (sw ModuleSwitch) canonical() ModuleSwitch {
	return ModuleSwitch(CanonicalModuleSwitch(db.ModuleSwitch(sw)))
}

func (sw ModuleSwitch) equal(other ModuleSwitch) bool {
	return slices.Equal(sw.Disabled, other.Disabled) && slices.Equal(sw.Enabled, other.Enabled)
}

// ReadModuleSwitch reads saved choices for display and approvals. A missing row or JSON null means the defaults.
func ReadModuleSwitch(ctx context.Context, st platform.Store) (ModuleSwitch, error) {
	var sw ModuleSwitch
	if st != nil {
		if _, err := st.Setting(ctx, db.ModulesSettingKey, &sw); err != nil {
			return ModuleSwitch{}, err
		}
	}
	return sw.canonical(), nil
}

type moduleCatalog interface {
	Loaded(string) bool
	Skipped(string) string
	OptIn() []string
}

// ValidateModuleSwitchID accepts modules in this build and IDs known to other providers or clients.
func ValidateModuleSwitchID(catalog moduleCatalog, id string, optIn []string) error {
	if catalog.Loaded(id) || catalog.Skipped(id) != "" || slices.Contains(modapi.ClientModules(), id) || slices.Contains(optIn, id) {
		return nil
	}
	var extensions []string
	for _, m := range modapi.ExtensionModules() {
		if string(m.ID) == id {
			return nil
		}
		extensions = append(extensions, string(m.ID))
	}
	return errors.New("unknown module " + strconv.Quote(id) + "; client-only modules: " + strings.Join(modapi.ClientModules(), ", ") +
		"; modules from extensions: " + strings.Join(extensions, ", "))
}

// ModuleReplacement carries the exact before and after values shown on the approval card.
type ModuleReplacement struct {
	before ModuleSwitch
	after  ModuleSwitch
}

// PrepareModuleReplacement validates the requested full value and captures the state to approve.
func PrepareModuleReplacement(ctx context.Context, st platform.Store, catalog moduleCatalog, raw json.RawMessage) (ModuleReplacement, error) {
	var next ModuleSwitch
	if err := json.Unmarshal(raw, &next); err != nil {
		return ModuleReplacement{}, errors.New("modules must be null or an object with disabled and enabled string lists: " + err.Error())
	}
	optIn := ModuleOptIns(catalog.OptIn())
	seen := map[string]bool{}
	for _, id := range next.Disabled {
		if err := ValidateModuleSwitchID(catalog, id, optIn); err != nil {
			return ModuleReplacement{}, err
		}
		if seen[id] {
			return ModuleReplacement{}, errors.New("duplicate module " + strconv.Quote(id))
		}
		seen[id] = true
	}
	for _, id := range next.Enabled {
		if !slices.Contains(optIn, id) {
			return ModuleReplacement{}, errors.New("module " + strconv.Quote(id) + " is not opt-in; opt-in modules: " + strings.Join(optIn, ", "))
		}
		if seen[id] {
			return ModuleReplacement{}, errors.New("module " + strconv.Quote(id) + " is both disabled and enabled, or enabled twice")
		}
		seen[id] = true
	}
	before, err := ReadModuleSwitch(ctx, st)
	if err != nil {
		return ModuleReplacement{}, err
	}
	return ModuleReplacement{before: before, after: next.canonical()}, nil
}

// Unchanged reports whether the requested replacement already matches the saved choices.
func (p ModuleReplacement) Unchanged() bool { return p.before.equal(p.after) }

// CardText renders the full saved and proposed values.
func (p ModuleReplacement) CardText(l i18n.Lang) string {
	before, _ := json.Marshal(p.before)
	after, _ := json.Marshal(p.after)
	return i18n.T(l, "assistant-settings_tool.change_modules", i18n.Args{"before": string(before), "after": string(after)})
}

// SavedSwitch returns the approved choices for comparison with the runtime.
func (p ModuleReplacement) SavedSwitch() ModuleSwitch {
	return ModuleSwitch{Disabled: slices.Clone(p.after.Disabled), Enabled: slices.Clone(p.after.Enabled)}
}

// SavedText reports the saved choices and any pending restart.
func (p ModuleReplacement) SavedText(l i18n.Lang, pendingRestart bool) string {
	after, _ := json.Marshal(p.after)
	args := i18n.Args{"after": string(after)}
	if pendingRestart {
		return i18n.T(l, "assistant-settings_tool.modules_saved_restart", args)
	}
	return i18n.T(l, "assistant-settings_tool.modules_saved", args)
}

// ErrModuleSwitchUnavailable means the manager has no row-locking settings store.
var ErrModuleSwitchUnavailable = errors.New("cannot save module settings without an atomic settings store")

type moduleSwitchUpdater interface {
	UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
}

// ModuleChanges serializes the commit and subsequent runtime publication for one manager.
type ModuleChanges struct {
	mu      sync.Mutex
	publish func(context.Context, ModuleSwitch) error
}

// NewModuleChanges accepts an idempotent publisher. Cold managers pass nil and read the choices at startup.
func NewModuleChanges(publish func(context.Context, ModuleSwitch) error) *ModuleChanges {
	return &ModuleChanges{publish: publish}
}

// Patch applies one validated module choice to the latest row.
func (c *ModuleChanges) Patch(ctx context.Context, st platform.Store, in assistantwire.ModuleSwitchUpdate, optIn bool) (ModuleSwitch, error) {
	return c.update(ctx, st, func(sw ModuleSwitch) (ModuleSwitch, error) {
		match := func(id string) bool { return id == in.Module }
		sw.Enabled = slices.DeleteFunc(slices.Clone(sw.Enabled), match)
		sw.Disabled = slices.DeleteFunc(slices.Clone(sw.Disabled), match)
		if in.State == assistantwire.ModuleSwitchStateDisabled {
			sw.Disabled = append(sw.Disabled, in.Module)
		} else if optIn {
			sw.Enabled = append(sw.Enabled, in.Module)
		}
		return sw, nil
	})
}

// Replace saves a full approved switch if the row still matches the approval's before value.
func (c *ModuleChanges) Replace(ctx context.Context, st platform.Store, proposal ModuleReplacement) error {
	_, err := c.update(ctx, st, func(sw ModuleSwitch) (ModuleSwitch, error) {
		if !sw.equal(proposal.before) {
			return ModuleSwitch{}, approval.ErrStale
		}
		return proposal.after, nil
	})
	return err
}

func (c *ModuleChanges) update(ctx context.Context, st platform.Store, edit func(ModuleSwitch) (ModuleSwitch, error)) (ModuleSwitch, error) {
	updater, ok := st.(moduleSwitchUpdater)
	if !ok {
		return ModuleSwitch{}, ErrModuleSwitchUnavailable
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	var saved ModuleSwitch
	_, err := updater.UpdateSetting(ctx, db.ModulesSettingKey, func(raw json.RawMessage) (json.RawMessage, error) {
		var current ModuleSwitch
		if raw != nil {
			if err := json.Unmarshal(raw, &current); err != nil {
				return nil, err
			}
		}
		current = current.canonical()
		next, err := edit(current)
		if err != nil {
			return nil, err
		}
		saved = next.canonical()
		if current.equal(saved) {
			return nil, nil
		}
		return json.Marshal(saved)
	})
	if err != nil {
		return ModuleSwitch{}, err
	}
	// UpdateSetting has released the row lock. Even an unchanged row can need publication after a failed attempt.
	if c.publish != nil {
		return saved, c.publish(ctx, saved)
	}
	return saved, nil
}
