package intake

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
)

// Options are the integration-owned seams. Store is required for real data; a
// nil store makes the feature render a safe unavailable state and rejects all
// mutations rather than inventing local state. Notifier and LegacyWater are
// optional so status and read-only pages can be wired before those hosts.
type Options struct {
	Store       Store
	Notifier    ReminderNotifier
	LegacyWater LegacyWater
	Clock       healthapi.Clock
	Location    *time.Location
	Locale      string
	// InstallationID optionally pins notification instances at startup. The quick-action adapter also binds the
	// manager-resolved installation on every call; a different generation revokes old occurrences.
	InstallationID string
	DefaultItems   []ItemID
	// SendAllowed is the host-owned enablement/notification gate checked before
	// every reminder round. Nil means allowed (standalone tests). A false result
	// skips the round without consuming or failing the persisted occurrence.
	SendAllowed func(context.Context) bool
	// GatePollInterval overrides the suppressed-state poll interval. Production
	// leaves it at the host-state cache interval; tests shorten it.
	GatePollInterval time.Duration
}

// Intake is one Health intake feature. It implements healthapi.Page,
// healthapi.WritePage and healthapi.StatusProvider.
type Intake struct {
	store        Store
	notifier     ReminderNotifier
	legacy       LegacyWater
	clock        healthapi.Clock
	location     *time.Location
	locale       string
	installation string
	defaultItems []ItemID
	sendAllowed  func(context.Context) bool
	gatePoll     time.Duration

	commandMu sync.Mutex
	sendMu    sync.Mutex
	wake      chan struct{}
	runOnce   sync.Once
}

var (
	_ healthapi.StatusProvider = (*Intake)(nil)
	_ healthapi.WritePage      = (*Intake)(nil)
)

// New constructs an intake slice. It does not start a goroutine, read legacy
// storage or register host capabilities.
func New(options Options) (*Intake, error) {
	clock := options.Clock
	if clock == nil {
		clock = healthapi.SystemClock{}
	}
	location := options.Location
	if location == nil {
		location = time.Local
	}
	defaults := options.DefaultItems
	if defaults == nil {
		defaults = DefaultItemIDs()
	} else if err := validateRequestedItems(defaults); err != nil {
		return nil, err
	}
	locale := normalizeLocale(options.Locale)
	if locale == "" {
		locale = "zh-Hans"
	}
	return &Intake{
		store:        options.Store,
		notifier:     options.Notifier,
		legacy:       options.LegacyWater,
		clock:        clock,
		location:     locationOrUTC(location),
		locale:       locale,
		installation: options.InstallationID,
		defaultItems: cloneIDs(defaults),
		sendAllowed:  options.SendAllowed,
		gatePoll:     options.GatePollInterval,
		wake:         make(chan struct{}, 1),
	}, nil
}

// NewFeature is the registration helper for healthapi.Registry.
func NewFeature(options Options) (healthapi.Feature, error) {
	feature, err := New(options)
	if err != nil {
		return healthapi.Feature{}, err
	}
	return feature.Feature(), nil
}

// HasNotifier reports whether reminder delivery can make progress. Without
// one, the resident schedule loop would wake for overdue occurrences and spin.
func (in *Intake) HasNotifier() bool {
	return in != nil && in.notifier != nil
}

// FreshRunInstance returns an independent instance with the same durable and
// host dependencies but unused one-shot loop state. The root uses it when a
// paused generation is resumed or reassembled; an ended Run cannot be restarted
// through the original instance.
func (in *Intake) FreshRunInstance() *Intake {
	if in == nil {
		return nil
	}
	return &Intake{
		store:        in.store,
		notifier:     in.notifier,
		legacy:       in.legacy,
		clock:        in.clock,
		location:     in.location,
		locale:       in.locale,
		installation: in.installation,
		defaultItems: cloneIDs(in.defaultItems),
		// The suppression gate belongs to the host process and must survive
		// drain/resume or extension reassembly; otherwise a fresh loop instance
		// would send while disabled, on standby or quiet.
		sendAllowed: in.sendAllowed,
		gatePoll:    in.gatePoll,
		wake:        make(chan struct{}, 1),
	}
}

// Feature returns the registrable intake area.
func (in *Intake) Feature() healthapi.Feature {
	return healthapi.Feature{Area: healthapi.AreaIntake, Page: in, Status: in}
}

// HealthStatus returns only today's totals and goals. It never includes entry
// IDs, notes, timestamps, source paths or device identifiers.
func (in *Intake) HealthStatus(ctx context.Context, req healthapi.StatusRequest) (healthapi.Status, error) {
	if in.store == nil {
		return healthapi.Status{}, ErrUnavailable
	}
	now := req.Now
	if now.IsZero() {
		now = in.clock.Now()
	}
	dashboard, err := in.dashboard(ctx, now, in.location, 1)
	if err != nil {
		return healthapi.Status{}, err
	}
	lang := normalizeLocale(req.Locale)
	if lang == "" {
		lang = in.locale
	}
	return healthapi.Status{
		Ready:  true,
		Value:  tr(lang, "status.water", "today", dashboard.Water.Today.String(), "goal", dashboard.Water.Goal),
		Detail: tr(lang, "status.protein", "today", dashboard.Protein.Today.String(), "goal", dashboard.Protein.Goal),
	}, nil
}

// Settings returns the validated settings, falling back to defaults for an
// absent or corrupt record without writing the repair on a read.
func (in *Intake) Settings(ctx context.Context) (Settings, error) {
	return in.loadSettings(ctx)
}

func (in *Intake) loadSettings(ctx context.Context) (Settings, error) {
	if in.store == nil {
		return Settings{}, ErrUnavailable
	}
	settings, err := in.store.LoadSettings(ctx)
	if err != nil {
		return Settings{}, err
	}
	if settings.Validate() != nil {
		return DefaultSettings(), nil
	}
	return settings, nil
}

// SaveSettings validates and persists a complete settings record. Disabling
// reminders also removes any durable pending occurrence before returning.
func (in *Intake) SaveSettings(ctx context.Context, settings Settings) error {
	if settings.Validate() != nil {
		return ErrInvalidSettings
	}
	if in.store == nil {
		return ErrUnavailable
	}
	in.commandMu.Lock()
	defer in.commandMu.Unlock()
	return in.saveSettings(ctx, settings)
}

// UpdateSettings merges and validates an incremental change under the same
// command lock as a complete save. An unchanged patch does not save or wake
// the scheduler.
func (in *Intake) UpdateSettings(ctx context.Context, patch func(*Settings) error) (bool, error) {
	in.commandMu.Lock()
	defer in.commandMu.Unlock()
	current, err := in.loadSettings(ctx)
	if err != nil {
		return false, err
	}
	next := current
	if err := patch(&next); err != nil {
		return false, err
	}
	if err := next.Validate(); err != nil || next == current {
		return false, err
	}
	err = in.saveSettings(ctx, next)
	return err == nil, err
}

func (in *Intake) saveSettings(ctx context.Context, settings Settings) error {
	in.sendMu.Lock()
	defer in.sendMu.Unlock()
	if err := in.store.SaveSettings(ctx, settings); err != nil {
		return err
	}
	in.wakeScheduler()
	return nil
}

// Log records one entry. An empty Operation is generated once; callers that
// retry an uncertain result must reuse the same Operation (and therefore ID).
func (in *Intake) Log(ctx context.Context, command AddEntry) (Entry, bool, error) {
	if in.store == nil {
		return Entry{}, false, ErrUnavailable
	}
	if command.Operation == "" && command.ID == "" {
		command.Operation = newOperationID()
	}
	if command.Operation != "" {
		if !validOperationID(command.Operation) {
			return Entry{}, false, ErrInvalidEntry
		}
		if command.ID == "" {
			command.ID = operationEntryID(command.Operation)
		}
	}
	if !validEntryID(command.ID) || !command.Kind.Valid() || !command.Amount.ValidFor(command.Kind) {
		return Entry{}, false, ErrInvalidEntry
	}
	if len(command.Note) > 4096 || !validFreeText(command.Note, true) {
		return Entry{}, false, ErrInvalidEntry
	}
	now := in.clock.Now()
	if command.At.IsZero() {
		command.At = now.In(in.location)
	}
	if command.Zone == "" {
		command.Zone = in.location.String()
	}

	in.commandMu.Lock()
	defer in.commandMu.Unlock()
	in.sendMu.Lock()
	defer in.sendMu.Unlock()

	saved, changed, err := in.store.AddEntry(ctx, command)
	if err != nil {
		return Entry{}, false, err
	}
	if saved.Kind == KindWater && saved.DeletedAt == nil {
		if err := in.noteWaterEntry(ctx, saved, changed); err != nil {
			return saved, changed, err
		}
	}
	in.wakeScheduler()
	return saved, changed, nil
}

// Undo marks an entry once. A missing ID returns (nil, false, nil); a repeated
// undo returns the same tombstone and false without advancing its sequence.
func (in *Intake) Undo(ctx context.Context, id EntryID) (*Entry, bool, error) {
	if !validEntryID(id) {
		return nil, false, ErrInvalidEntry
	}
	if in.store == nil {
		return nil, false, ErrUnavailable
	}
	in.commandMu.Lock()
	defer in.commandMu.Unlock()
	in.sendMu.Lock()
	defer in.sendMu.Unlock()
	saved, changed, err := in.store.UndoEntry(ctx, id)
	if err != nil {
		return nil, false, err
	}
	in.wakeScheduler()
	return saved, changed, nil
}

// ListEntries returns active entries in [from, until) for a legacy-compatible
// list command. The range and timezone are chosen by the caller; no item
// visibility filter is applied, matching the old direct HTTP list behavior.
func (in *Intake) ListEntries(ctx context.Context, from, until time.Time) ([]Entry, error) {
	if in.store == nil {
		return nil, ErrUnavailable
	}
	if from.IsZero() || until.IsZero() || !until.After(from) {
		return nil, ErrInvalidEntry
	}
	return in.store.EntriesBetween(ctx, from, until)
}

// ChangePage is one sequence-ordered entry change page, including tombstones.
// Next is the sequence to pass as after for the following page.
type ChangePage struct {
	Changes []Entry
	Next    int64
	HasMore bool
}

// EntryChangeStore is the narrow ordered-scan capability used by the legacy
// compatibility feed. Stores that cannot scan by sequence fail as unavailable
// rather than pretending that a time-range query is a change cursor.
type EntryChangeStore interface {
	EntryChanges(ctx context.Context, after int64, limit int) ([]Entry, error)
}

// Changes returns entries and tombstones strictly after seq. A zero after
// starts at the beginning of the entry collection.
func (in *Intake) Changes(ctx context.Context, after int64, limit int) (ChangePage, error) {
	if in.store == nil {
		return ChangePage{}, ErrUnavailable
	}
	if after < 0 {
		return ChangePage{}, ErrInvalidEntry
	}
	if limit == 0 {
		limit = 100
	}
	if limit < 1 || limit > 1000 {
		return ChangePage{}, ErrInvalidEntry
	}
	store, ok := in.store.(EntryChangeStore)
	if !ok {
		return ChangePage{}, ErrUnavailable
	}
	rows, err := store.EntryChanges(ctx, after, limit+1)
	if err != nil {
		return ChangePage{}, err
	}
	page := ChangePage{Changes: []Entry{}, Next: after}
	if len(rows) > limit {
		page.HasMore = true
		rows = rows[:limit]
	}
	if len(rows) > 0 {
		page.Changes = rows
		page.Next = rows[len(rows)-1].Seq
	}
	return page, nil
}

// Dashboard returns a bounded local-calendar view for the owner location.
func (in *Intake) Dashboard(ctx context.Context, days int) (Dashboard, error) {
	return in.DashboardAt(ctx, in.clock.Now(), in.location, days)
}

// DashboardAt is the deterministic time-zone-aware form used by tests and the
// page request's client time zone.
func (in *Intake) DashboardAt(ctx context.Context, now time.Time, loc *time.Location, days int) (Dashboard, error) {
	if days < 1 || days > 366 {
		return Dashboard{}, ErrInvalidEntry
	}
	return in.dashboard(ctx, now, loc, days)
}

func (in *Intake) dashboard(ctx context.Context, now time.Time, loc *time.Location, days int) (Dashboard, error) {
	return in.dashboardEndingOn(ctx, localDate(now, loc), loc, days)
}

func (in *Intake) dashboardEndingOn(ctx context.Context, end time.Time, loc *time.Location, days int) (Dashboard, error) {
	if in.store == nil {
		return Dashboard{}, ErrUnavailable
	}
	settings, err := in.loadSettings(ctx)
	if err != nil {
		return Dashboard{}, err
	}
	from, until := rangeEndingOn(end, loc, days)
	var entries []Entry
	if until.After(from) {
		entries, err = in.store.EntriesBetween(ctx, from, until)
		if err != nil {
			return Dashboard{}, err
		}
	}
	return summarizeEndingOn(entries, settings, end, loc, days), nil
}

func (in *Intake) locationFor(req *ext.UIRequest) *time.Location {
	if req != nil && req.TZ != "" {
		if loc, err := time.LoadLocation(req.TZ); err == nil {
			return loc
		}
	}
	return in.location
}

func (in *Intake) wakeScheduler() {
	select {
	case in.wake <- struct{}{}:
	default:
	}
}

func cloneIDs(ids []ItemID) []ItemID {
	if ids == nil {
		return nil
	}
	out := make([]ItemID, len(ids))
	copy(out, ids)
	return out
}

func normalizeLocale(value string) string {
	switch strings.TrimSpace(value) {
	case "en":
		return "en"
	case "ja":
		return "ja"
	case "zh-Hans", "zh", "zh-CN":
		return "zh-Hans"
	default:
		return ""
	}
}
