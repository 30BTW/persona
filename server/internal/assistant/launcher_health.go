package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Launcher health (docs/server/launcher-health.md): every launcher on every machine is checked now and then with the same
// one-word request "Test availability" sends (launchers.check); a failed start counts too. A launcher whose latest result is a
// failure is not used for a new agent while another machine has a healthy one; known errors are repaired (the node
// updates its CLI, else an agent with the configured skill), and what stays broken is blocked for the user to see.
// Nothing is pushed.

const launchersHealthKey = "launchers.health"

// The launcher/channel health states: assistantwire.LauncherHealthState's values, as strings (a record's State is one).
const (
	healthOK          = string(assistantwire.LauncherHealthOK)
	healthNotLoggedIn = string(assistantwire.LauncherHealthNotLoggedIn) // neutral state: native sign-in channel has no local login; not a red alert
	healthFailing     = string(assistantwire.LauncherHealthFailing)     // failed, not repaired yet
	healthRepairing   = string(assistantwire.LauncherHealthRepairing)   // a repair agent is on it
	healthBlocked     = string(assistantwire.LauncherHealthBlocked)     // repairs did not help (or there is none): the user's to fix
)

// The classes of a launcher's error (classifyLauncherError): assistantwire.LauncherErrorKind's values, as strings.
const (
	// errKindOnboarding: Claude Code's first-run setup is unfinished (hasCompletedOnboarding is missing or false).
	// Only a person at the machine can finish it, so it never enters auto repair; periodic and on-demand probes
	// clear the record once setup is done.
	errKindOnboarding  = string(assistantwire.LauncherErrorOnboarding)
	errKindModelRoute  = string(assistantwire.LauncherErrorModelRoute)
	errKindAuth        = string(assistantwire.LauncherErrorAuth)
	errKindNotLoggedIn = string(assistantwire.LauncherErrorNotLoggedIn)
	errKindCLIOutdated = string(assistantwire.LauncherErrorCLIOutdated)
	errKindTimeout     = string(assistantwire.LauncherErrorTimeout)
	errKindOther       = string(assistantwire.LauncherErrorOther)
	// errKindUsageLimit: the subscription's usage limit is used up (LauncherHealth.ResetsAt, when known). Unusable until
	// it resets, then checked again; never repaired: nothing on the machine is broken.
	errKindUsageLimit = string(assistantwire.LauncherErrorUsageLimit)
	// errKindUpstream: the gateway reported an exhausted upstream account pool (#13372). Never repaired: nothing on the
	// machine is broken.
	errKindUpstream = string(assistantwire.LauncherErrorUpstream)
	// errKindNotInTerminal: a start's new terminal tab could not run the launcher, or its claude (node/shellmiss.go,
	// #1642): the terminal reads other startup files than the login shell the launchers are listed and checked in, so
	// a check passing says nothing of it, and no repair the manager has reaches it. Blocked at once; a start with it
	// that works clears it (or it goes stale).
	errKindNotInTerminal = string(assistantwire.LauncherErrorNotInTerminal)
)

var (
	// healthTick is how often the loop looks at the machines; a launcher is checked again after the interval.
	healthTick = 5 * time.Minute
	// healthOnlineRecheck: a machine that comes online gets its launchers checked unless checked this recently (the
	// hub's restarts would otherwise check everything each time).
	healthOnlineRecheck = 10 * time.Minute
	// healthNotLoggedInRecheck: native channels in the neutral not_logged_in state are re-probed less frequently
	// (zero-cost local probe on updated nodes), while manual checks and local logins still recover immediately.
	healthNotLoggedInRecheck = 2 * time.Hour
	// healthStale: a failure older than this no longer keeps a launcher from being used (a usage limit with a known
	// reset, its own or one of its families': until the reset instead). An agent's turn counts from its own time.
	healthStale = 6 * time.Hour
	// healthLimitMax: a usage limit said to reset further ahead than this was misread (a weekly limit resets within 7
	// days): the record counts as one without a reset.
	healthLimitMax = 8 * 24 * time.Hour
	// healthMaxRepairs: repair rounds for one run of failures before the launcher is blocked.
	healthMaxRepairs = 2
	// repairSettle and repairDeadline: a repair agent that stopped is rechecked once it has run this long; one that
	// has not stopped by the deadline is rechecked anyway.
	repairSettle   = 2 * time.Minute
	repairDeadline = 45 * time.Minute
	// healthRecheckThrottle: how long a failing launcher keeps the on-demand probe's answer instead of probing again,
	// so a burst of starts does not turn into a burst of probes.
	healthRecheckThrottle = 30 * time.Second
	// healthCheckTimeout bounds one check (the node's own is 150 seconds).
	healthCheckTimeout = 170 * time.Second
	// healthStagger delays each machine's checks a bit more than the one before, so the same probe prompt does not
	// reach a model gateway once per machine at the same moment: every machine runs the same prompt, and a gateway
	// that pins a prompt to one upstream account serves a burst of them behind one another (2026-11-13: seven
	// machines at once queued for 90 seconds and every check timed out). The first machine starts at once, the
	// others 12, 24, … seconds later; one probe takes a few seconds, so the later ones find its prompt cached.
	healthStagger = 12 * time.Second
)

const defaultHealthInterval = 30 * time.Minute

// Other subscription failures recover while general scans and repair are off.
// AGY uses independent per-model cooldowns (15 minutes through two hours), not this interval.
const healthQuotaRecheck = 5 * time.Minute

// defaultRepairPermission: the repair agent runs ssh and edits CLI settings; under the default mode it would stop on
// an approval card for each step (2026-11-05 user decision).
const defaultRepairPermission = "bypassPermissions"

// LauncherHealth is one channel (and compatible launcher view) on one machine as last checked.
type LauncherHealth struct {
	QuotaScope  string                         `json:"quota_scope,omitempty"`
	Machine     string                         `json:"machine"`
	Launcher    string                         `json:"launcher"`
	Channel     string                         `json:"channel,omitempty"`
	ChannelKind proto.ChannelKind              `json:"channel_kind,omitempty"`
	Endpoints   []assistantwire.EndpointHealth `json:"endpoints,omitempty"`
	Agent       string                         `json:"agent,omitempty"` // claude, codex… (as the check ran it)
	State       string                         `json:"state"`
	Kind        string                         `json:"kind,omitempty"` // the error's class; "" when it works
	Error       string                         `json:"error,omitempty"`
	Model       string                         `json:"model,omitempty"` // which model answered
	Millis      int                            `json:"millis,omitempty"`
	CheckedAt   time.Time                      `json:"checked_at"`
	Source      string                         `json:"source"`          // check | start (an agent's start failed) | session (an agent's turn met a usage limit)
	Fails       int                            `json:"fails,omitempty"` // failures in a row
	// MissingFails: of those, the latest ones in a row that found no claude command ("command not found: claude"); any
	// other outcome resets it. Readiness tells one such miss, which a Claude Code self-update can cause, from a removal.
	MissingFails int `json:"missing_fails,omitempty"`
	// Repairs are this run of failures' repair rounds; BlockedReason says why it was given up on.
	Repairs       int            `json:"repairs,omitempty"`
	Repair        *LauncherFixed `json:"repair,omitempty"`
	BlockedReason string         `json:"blocked_reason,omitempty"`
	// ResetsAt: Kind is errKindUsageLimit and this is when the limit resets (read off the check's words when they name a
	// time zone, or an agent's own record of the limit): the launcher counts as unusable until then, and no longer after.
	// With LimitModels it is the latest of their resets, unknown while any of theirs is.
	ResetsAt *time.Time `json:"resets_at,omitempty"`
	// LimitModels: Kind is errKindUsageLimit and these model families' own limits are used up (opus, sonnet, haiku),
	// or exact Antigravity model IDs prefixed with "model:";
	// none: the limit names no family, and any model's answer shows it is over (recordHealth's merge rules).
	LimitModels []string `json:"limit_models,omitempty"`
	// ModelCooldowns keeps each AGY model's retry independent of other models and estimated resets.
	ModelCooldowns map[string]modelQuotaCooldown `json:"model_cooldowns,omitempty"`
	// LimitResets: when each of LimitModels resets, for those whose reset is known. Without it a known ResetsAt is every
	// family's reset (limitResets: records from before it).
	LimitResets map[string]time.Time `json:"limit_resets,omitempty"`
	// rev is the record's version in this hub (healthBook.rev): a probe's result is current only against the version
	// it read.
	rev uint64
	// Unanswered recovery probes spend a retry without changing the launcher's health evidence.
	transientMisses map[string]transientHealthMiss // by launcher, including individual channel endpoints
}

// LauncherFixed is the latest repair of a launcher.
type LauncherFixed struct {
	Action    string    `json:"action"` // upgrade_cli | agent
	At        time.Time `json:"at"`
	OK        bool      `json:"ok"`
	Output    string    `json:"output,omitempty"`
	Machine   string    `json:"machine,omitempty"` // the repair agent's
	SessionID string    `json:"session_id,omitempty"`
	TodoID    string    `json:"todo_id,omitempty"`
}

// machineRepair is a repair agent at work on one machine's launchers.
type machineRepair struct {
	Machine      string    `json:"machine"` // the broken one
	Launchers    []string  `json:"launchers"`
	AgentMachine string    `json:"agent_machine"`
	SessionID    string    `json:"session_id"`
	TodoID       string    `json:"todo_id,omitempty"`
	StartedAt    time.Time `json:"started_at"`
}

// healthStore is what launchersHealthKey holds.
type healthStore struct {
	Records         []LauncherHealth                          `json:"records"`
	Repairs         []machineRepair                           `json:"repairs,omitempty"`
	QuotaLimits     []accountQuotaLimit                       `json:"quota_limits,omitempty"`
	TransientMisses map[string]map[string]transientHealthMiss `json:"transient_misses,omitempty"` // by record key
	// Counted are the app's failed starts already counted (launcher_health_starts.go), kept across a restart while the
	// node may still list them.
	Counted []countedStart `json:"counted_starts,omitempty"`
}

type healthBook struct {
	mu          sync.Mutex
	loaded      bool
	quotaLimits map[accountQuotaKey]accountQuotaLimit
	manualQuota map[string]*manualQuotaRead
	recs        map[string]*LauncherHealth // by healthKey
	rev         uint64                     // the latest LauncherHealth.rev given
	repairs     map[string]*machineRepair  // by broken machine
	online      map[string]bool            // reachable at the last look
	checking    map[string]bool            // machines being checked now
	wake        chan struct{}              // new recovery deadlines to consider before the next round
	// The app's starts answered at once (launcher_health_starts.go): those seen starting, by machine and session, and
	// the failed ones already counted, when (kept with the records: healthStore.Counted).
	starting  map[[2]string]startWatch
	counted   map[[2]string]time.Time
	recheck   map[string]*healthRecheck // on-demand probes in flight, by healthKey
	recheckAt map[string]time.Time      // last on-demand probe, by healthKey
}

// healthRecheck is an on-demand launcher probe one start is running and concurrent starts wait for.
type healthRecheck struct {
	done    chan struct{}
	res     healthResult
	got     bool
	waiters int // starts that joined this probe instead of starting their own
}

func healthKey(machine, launcher string) string { return machine + "/" + launcher }

// channelHealthKey is the canonical primary key for health records: (machine, channel).
func channelHealthKey(machine, channel string) string { return machine + "\x00" + channel }

// healthTarget resolves a launcher name or canonical channel ID to its channel identity and protocol metadata.
type healthTarget struct {
	channel     string
	channelKind proto.ChannelKind
	launcher    string
	runtime     string
	protocol    proto.WireProtocol
	multiProto  bool
}

func isNativeRuntimeName(name string) bool {
	switch name {
	case "claude", "codex", "agy", "pi", "omp", "traex":
		return true
	}
	return false
}

// inferStoredHealthChannel fills missing Channel and ChannelKind on legacy persisted health records without doing I/O.
func inferStoredHealthChannel(r *LauncherHealth) {
	if r.Channel != "" {
		if r.ChannelKind == "" {
			if _, ok := proto.NativeChannelRuntime(r.Channel); ok {
				r.ChannelKind = proto.ChannelNative
			} else if _, ok := proto.ShellChannelLauncher(r.Channel); ok {
				r.ChannelKind = proto.ChannelExternalShell
			} else {
				r.ChannelKind = proto.ChannelManaged
			}
		}
		if r.Launcher == "" {
			if rt, ok := proto.NativeChannelRuntime(r.Channel); ok {
				r.Launcher = rt
			} else if name, ok := proto.ShellChannelLauncher(r.Channel); ok {
				r.Launcher = name
			} else {
				r.Launcher = r.Channel
			}
		}
		return
	}
	if r.Launcher == "" {
		return
	}
	if isNativeRuntimeName(r.Launcher) {
		r.Channel = proto.NativeChannel(r.Launcher)
		r.ChannelKind = proto.ChannelNative
		return
	}
	r.Channel = proto.ShellChannel(r.Launcher)
	r.ChannelKind = proto.ChannelExternalShell
}

// resolveHealthTarget maps a launcher name or canonical channel ID to its (channel, channelKind, runtime, protocol).
// Safe to call before acquiring s.health.mu.
func (s *Service) resolveHealthTarget(ctx context.Context, machine, name string) healthTarget {
	name = strings.TrimSpace(name)
	if name == "" {
		return healthTarget{}
	}
	if rt, ok := proto.NativeChannelRuntime(name); ok {
		return healthTarget{channel: name, channelKind: proto.ChannelNative, launcher: rt, runtime: rt}
	}
	if sh, ok := proto.ShellChannelLauncher(name); ok {
		return healthTarget{channel: name, channelKind: proto.ChannelExternalShell, launcher: sh}
	}
	stored := s.storedLaunchers(ctx)
	caps := s.runtimeCaps(ctx)
	var apiMatch *storedLauncher
	for i := range stored {
		l := stored[i]
		if l.Name != name {
			continue
		}
		if l.Kind == "api" {
			cp := l
			apiMatch = &cp
			continue
		}
		ch := cmp.Or(l.Channel, l.Name)
		return healthTarget{
			channel:     ch,
			channelKind: proto.ChannelManaged,
			launcher:    l.Name,
			runtime:     l.AgentType(),
			protocol:    managedProtocol(l.ManagedLauncher, caps),
			multiProto:  l.Channel != "",
		}
	}
	if apiMatch != nil {
		ch := cmp.Or(apiMatch.Channel, apiMatch.Name)
		return healthTarget{
			channel:     ch,
			channelKind: proto.ChannelManaged,
			launcher:    apiMatch.Name,
			runtime:     apiMatch.AgentType(),
			protocol:    managedProtocol(apiMatch.ManagedLauncher, caps),
			multiProto:  apiMatch.Channel != "",
		}
	}
	if catalog, ok := s.channelCatalog(ctx); ok {
		for _, c := range catalog {
			if c.Name == name {
				return healthTarget{channel: c.Name, channelKind: proto.ChannelManaged, multiProto: true}
			}
		}
	}
	if isNativeRuntimeName(name) {
		return healthTarget{channel: proto.NativeChannel(name), channelKind: proto.ChannelNative, launcher: name, runtime: name}
	}
	if rt := namedAgent(name, ""); rt != "" && rt == name {
		return healthTarget{channel: proto.NativeChannel(rt), channelKind: proto.ChannelNative, launcher: name, runtime: rt}
	}
	return healthTarget{channel: proto.ShellChannel(name), channelKind: proto.ChannelExternalShell, launcher: name}
}

// healthRecordLocked finds the canonical record for (machine, name), falling back to legacy keys (b.mu held).
func (b *healthBook) recordFor(machine, name string, target healthTarget) (*LauncherHealth, string) {
	if target.channel != "" {
		if k := channelHealthKey(machine, target.channel); b.recs[k] != nil {
			return b.recs[k], k
		}
	}
	if name != "" {
		if k := channelHealthKey(machine, name); b.recs[k] != nil {
			return b.recs[k], k
		}
		if k := healthKey(machine, name); b.recs[k] != nil {
			return b.recs[k], k
		}
		if k := channelHealthKey(machine, proto.ShellChannel(name)); b.recs[k] != nil {
			return b.recs[k], k
		}
	}
	if target.launcher != "" && target.launcher != name {
		if k := healthKey(machine, target.launcher); b.recs[k] != nil {
			return b.recs[k], k
		}
		if k := channelHealthKey(machine, proto.ShellChannel(target.launcher)); b.recs[k] != nil {
			return b.recs[k], k
		}
	}
	return nil, ""
}

// normalizeNativeAuthRecord idempotently converts a historical native:* auth failure record into healthNotLoggedIn.
func normalizeNativeAuthRecord(r *LauncherHealth) bool {
	if r == nil || r.ChannelKind != proto.ChannelNative {
		return false
	}
	if r.State == healthOK || r.State == healthNotLoggedIn {
		return false
	}
	if r.Kind != errKindAuth && !isNativeNotLoggedIn(r.Error, r.Kind, "", false) {
		return false
	}
	r.State = healthNotLoggedIn
	r.Kind = errKindNotLoggedIn
	r.Fails = 0
	r.MissingFails = 0
	r.Repairs = 0
	r.BlockedReason = ""
	r.Repair = nil
	return true
}

func healthRecordSortKey(r LauncherHealth) string {
	return channelHealthKey(r.Machine, cmp.Or(r.Channel, r.Launcher)) + "\x00" + r.Launcher
}

func findEndpointIndex(eps []assistantwire.EndpointHealth, p proto.WireProtocol) int {
	return slices.IndexFunc(eps, func(ep assistantwire.EndpointHealth) bool { return ep.Protocol == p })
}

func projectEndpointHealth(r LauncherHealth, target healthTarget) (LauncherHealth, bool) {
	if !target.multiProto || target.protocol == "" || len(r.Endpoints) == 0 {
		return r, true
	}
	i := findEndpointIndex(r.Endpoints, target.protocol)
	if i < 0 {
		return LauncherHealth{}, false
	}
	return r.withEndpoint(r.Endpoints[i], target.launcher), true
}

func (r LauncherHealth) withEndpoint(ep assistantwire.EndpointHealth, fallbackLauncher string) LauncherHealth {
	r.Launcher = cmp.Or(ep.Launcher, fallbackLauncher, r.Launcher)
	if ep.Runtime != "" {
		r.Agent = ep.Runtime
	}
	r.State = string(ep.State)
	r.Kind = string(ep.Kind)
	r.Error = string(ep.Error)
	r.Model = ep.Model
	r.Millis = ep.Millis
	if !ep.CheckedAt.IsZero() {
		r.CheckedAt = ep.CheckedAt
	}
	if r.State == healthOK {
		r.Fails, r.Repairs, r.BlockedReason = 0, 0, ""
	}
	return r
}

// healthConfig is manager.json agents.launcher_health with its defaults.
type healthConfig struct {
	on       bool
	interval time.Duration
	repair   assistantwire.LauncherRepairConfig
}

func (s *Service) healthConfig(ctx context.Context) healthConfig {
	c := s.hello(ctx).Agents.LauncherHealth
	out := healthConfig{on: c.Enabled != nil && *c.Enabled, interval: defaultHealthInterval, repair: c.Repair}
	if out.repair.Permission == "" {
		out.repair.Permission = defaultRepairPermission
	}
	if c.IntervalMinutes > 0 {
		out.interval = time.Duration(c.IntervalMinutes) * time.Minute
	}
	return out
}

// ---- what is stored ----

// healthLoadLocked reads the records once (b.mu held).
func (s *Service) healthLoadLocked(ctx context.Context) {
	b := &s.health
	if b.loaded {
		return
	}
	b.quotaLimits = map[accountQuotaKey]accountQuotaLimit{}
	b.recs, b.repairs = map[string]*LauncherHealth{}, map[string]*machineRepair{}
	if b.online == nil {
		b.online, b.checking = map[string]bool{}, map[string]bool{}
	}
	if b.recheck == nil {
		b.recheck, b.recheckAt = map[string]*healthRecheck{}, map[string]time.Time{}
	}
	var stored healthStore
	if st := s.store(); st != nil {
		// Bounded: b.mu is held, and every start waits for it (#5467).
		rctx, cancel := context.WithTimeout(ctx, historyTimeout)
		_, err := st.Setting(rctx, launchersHealthKey, &stored)
		cancel()
		if err != nil {
			s.logf("launcher health: read: %v", err)
			return // read again next time
		}
	}
	migrated := false
	for i := range stored.Records {
		r := stored.Records[i]
		hadChannel := r.Channel != "" && r.ChannelKind != ""
		inferStoredHealthChannel(&r)
		if normalizeNativeAuthRecord(&r) {
			migrated = true
		}
		key := channelHealthKey(r.Machine, cmp.Or(r.Channel, r.Launcher))
		r.transientMisses = stored.TransientMisses[key]
		if existing := b.recs[key]; existing != nil {
			if existing.CheckedAt.After(r.CheckedAt) {
				migrated = true
				continue
			}
			migrated = true
		}
		if !hadChannel && r.Channel != "" {
			migrated = true
		}
		cp := r
		b.recs[key] = &cp
	}
	b.quotaLimits = make(map[accountQuotaKey]accountQuotaLimit, len(stored.QuotaLimits))
	now := time.Now()
	for _, limit := range stored.QuotaLimits {
		if limit.Reset.After(now) {
			b.quotaLimits[limit.accountQuotaKey] = limit
		}
	}
	for i := range stored.Repairs {
		r := stored.Repairs[i]
		b.repairs[r.Machine] = &r
	}
	for _, c := range stored.Counted {
		if b.counted == nil {
			b.counted = map[[2]string]time.Time{}
		}
		if key := [2]string{c.Machine, c.Session}; b.counted[key].IsZero() {
			b.counted[key] = c.At
		}
	}
	b.loaded = true
	if migrated {
		s.healthSaveLocked(ctx)
	}
}

// healthSaveLocked writes the records (b.mu held); no database keeps them in memory only.
func (s *Service) healthSaveLocked(ctx context.Context) {
	st := s.store()
	b := &s.health
	if st == nil || !b.loaded {
		return // not over what could not be read
	}
	out := healthStore{Records: make([]LauncherHealth, 0, len(b.recs))}
	for _, r := range b.recs {
		out.Records = append(out.Records, *r)
		if len(r.transientMisses) > 0 {
			if out.TransientMisses == nil {
				out.TransientMisses = make(map[string]map[string]transientHealthMiss)
			}
			out.TransientMisses[channelHealthKey(r.Machine, cmp.Or(r.Channel, r.Launcher))] = r.transientMisses
		}
	}
	sort.Slice(out.Records, func(i, j int) bool {
		return healthRecordSortKey(out.Records[i]) < healthRecordSortKey(out.Records[j])
	})
	for _, limit := range b.quotaLimits {
		if limit.Reset.After(time.Now()) {
			out.QuotaLimits = append(out.QuotaLimits, limit)
		}
	}
	sort.Slice(out.QuotaLimits, func(i, j int) bool {
		a, b := out.QuotaLimits[i], out.QuotaLimits[j]
		return healthKey(a.Machine, a.Scope) < healthKey(b.Machine, b.Scope)
	})
	for _, r := range b.repairs {
		out.Repairs = append(out.Repairs, *r)
	}
	sort.Slice(out.Repairs, func(i, j int) bool { return out.Repairs[i].Machine < out.Repairs[j].Machine })
	for key, at := range b.counted {
		if time.Since(at) <= startFollowFor {
			out.Counted = append(out.Counted, countedStart{Machine: key[0], Session: key[1], At: at})
		}
	}
	sort.Slice(out.Counted, func(i, j int) bool {
		return out.Counted[i].Machine+"/"+out.Counted[i].Session < out.Counted[j].Machine+"/"+out.Counted[j].Session
	})
	// Bounded: b.mu is held, and every start waits for it; the records stay in memory either way (#5467).
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), historyTimeout)
	defer cancel()
	if err := st.PutSetting(wctx, launchersHealthKey, out); err != nil {
		s.logf("launcher health: save: %v", err)
	}
}

// healthRecords are the records, by machine and channel; state and machine filter them when set.
func (s *Service) healthRecords(ctx context.Context, state, machine string) []LauncherHealth {
	return s.healthRecordsFor(ctx, state, machine, "")
}

// healthRecordsFor returns the health records filtered by optional state, machine, and channel.
// ?state=failing strictly excludes healthNotLoggedIn.
func (s *Service) healthRecordsFor(ctx context.Context, state, machine, channel string) []LauncherHealth {
	state, machine, channel = strings.TrimSpace(state), strings.TrimSpace(machine), strings.TrimSpace(channel)
	s.pruneDisallowedHealthRecords(ctx, machine)
	b := &s.health
	b.mu.Lock()
	s.healthLoadLocked(ctx)
	out := []LauncherHealth{}
	for _, r := range b.recs {
		rec := *r
		inferStoredHealthChannel(&rec)
		if state != "" {
			if state == healthFailing && rec.State == healthNotLoggedIn {
				continue
			}
			if rec.State != state {
				continue
			}
		}
		if machine != "" && rec.Machine != machine {
			continue
		}
		if channel != "" && rec.Channel != channel && rec.Launcher != channel {
			continue
		}
		out = append(out, cleanHealth(rec))
	}
	b.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		return healthRecordSortKey(out[i]) < healthRecordSortKey(out[j])
	})
	return out
}

// launcherHealth is launcher's (or channel's) record on machine.
func (s *Service) launcherHealth(ctx context.Context, machine, launcher string) (LauncherHealth, bool) {
	target := s.resolveHealthTarget(ctx, machine, launcher)
	b := &s.health
	b.mu.Lock()
	defer b.mu.Unlock()
	s.healthLoadLocked(ctx)
	if r, _ := b.recordFor(machine, launcher, target); r != nil {
		rec := cleanHealth(*r)
		return projectEndpointHealth(rec, target)
	}
	return LauncherHealth{}, false
}

// cleanHealth is a copy of r whose text is safe to show: records written before the cleanup (an older hub, a raw
// start's error) can still carry terminal escapes and shell startup noise in Postgres, and every list hands them out.
func cleanHealth(r LauncherHealth) LauncherHealth {
	if r.Error != "" {
		r.Error = textfmt.LauncherErrorSummary(r.Error, 400)
	}
	if r.BlockedReason != "" {
		r.BlockedReason = textfmt.Clip(textfmt.OneLine(textfmt.StripTerminalEscapes(r.BlockedReason)), 600)
	}
	if len(r.Endpoints) > 0 {
		eps := slices.Clone(r.Endpoints)
		for i := range eps {
			if eps[i].Error != "" {
				eps[i].Error = assistantwire.LauncherErrorText(textfmt.LauncherErrorSummary(string(eps[i].Error), 400))
			}
		}
		r.Endpoints = eps
	}
	return r
}

// cleanCheck cleans a check's answer as it is handed on: a node from before the cleanup still sends the terminal's
// escapes and shell startup noise in it, and one from before #18444 an error line as a passing answer.
func cleanCheck(c *proto.LauncherCheck) {
	if c.Error != "" {
		c.Error = textfmt.LauncherErrorSummary(c.Error, 400)
	}
	c.Answer = textfmt.StripTerminalEscapes(c.Answer)
	// A node from before #18444 passes a check whose whole answer is the CLI's error line (a used-up quota).
	c.FailOnCLIError()
}

// failing reports whether the record represents an active fault (failing, repairing, or blocked within its validity
// window). Used for alerts, FailingLaunchers, healthLines, and UI warning badges; healthNotLoggedIn is always false.
func (r LauncherHealth) failing() bool {
	if r.State == "" || r.State == healthOK || r.State == healthNotLoggedIn {
		return false
	}
	if r.agyQuota() {
		return true
	} // estimated reset times never prove recovery
	if reset, ok := r.limitReset(); ok {
		return time.Now().Before(reset)
	}
	return time.Since(r.CheckedAt) < healthStale || r.familyResetAhead()
}

// unusableForDispatch reports whether this (machine, channel) cannot currently execute work: either it is actively
// failing, or it is a native channel in the neutral not_logged_in state.
func (r LauncherHealth) unusableForDispatch() bool {
	if r.State == healthNotLoggedIn {
		return true
	}
	return r.failing()
}

// unusable reports whether this launcher/channel cannot be dispatched to right now (alias of unusableForDispatch).
func (r LauncherHealth) unusable() bool {
	return r.unusableForDispatch()
}

// familyResetAhead: r's usage limit has a family whose own reset is known and still ahead (and not past
// healthLimitMax from the record's evidence). Another family whose reset is unknown makes the limit's reset unknown
// (familiesReset), and that family's evidence goes stale, but it takes nothing from this one: nothing a failure adds
// shortens a limit (foldLimit, #9646).
func (r LauncherHealth) familyResetAhead() bool {
	if r.Kind != errKindUsageLimit {
		return false
	}
	now := time.Now()
	for _, t := range r.LimitResets {
		if now.Before(t) && t.Sub(r.CheckedAt) <= healthLimitMax {
			return true
		}
	}
	return false
}

// limitReset is when the usage limit r records resets: r failed on the subscription's usage limit, and its reset is
// known and not past healthLimitMax from when it was recorded.
func (r LauncherHealth) limitReset() (time.Time, bool) {
	if r.Kind != errKindUsageLimit || r.ResetsAt == nil || r.State == healthOK || r.ResetsAt.Sub(r.CheckedAt) > healthLimitMax {
		return time.Time{}, false
	}
	return *r.ResetsAt, true
}

// limitModels are the model families r's usage limit holds for; a record from before limit_models has them in its
// error's words.
func (r LauncherHealth) limitModels() []string {
	if len(r.LimitModels) > 0 {
		return r.LimitModels
	}
	return limitFamilies(r.Error)
}

// limitResets are the known resets of r's limitModels, a copy. A record without limit_resets has its known resets_at
// for each family: main's format (no limit_models either, the families in its error's words). A record that has
// families and no limit_resets has no resets_at but from that format, since every family's reset is known whenever
// resets_at is (familiesReset).
func (r LauncherHealth) limitResets() map[string]time.Time {
	out := maps.Clone(r.LimitResets)
	if out == nil {
		out = map[string]time.Time{}
	}
	if len(out) == 0 && r.ResetsAt != nil {
		for _, f := range r.limitModels() {
			out[f] = *r.ResetsAt
		}
	}
	return out
}

// familiesReset is when a limit on families resets: the latest of their resets, nil while any is unknown.
func familiesReset(families []string, resets map[string]time.Time) *time.Time {
	var latest *time.Time
	for _, f := range families {
		t, ok := resets[f]
		if !ok {
			return nil
		}
		if latest == nil || t.After(*latest) {
			latest = &t
		}
	}
	return latest
}

// resetNote is how agents_list's lines and a detour's reason say when r's usage limit resets ("" without one):
// machine-readable, and how far off.
func (r LauncherHealth) resetNote() string {
	reset, ok := r.limitReset()
	if !ok {
		return ""
	}
	return fmt.Sprintf("resets_at=%s, %s", reset.UTC().Format(time.RFC3339), until(reset))
}

// launcherUnusable is launcher's record on machine when it does not work.
func (s *Service) launcherUnusable(ctx context.Context, machine, launcher string) (LauncherHealth, bool) {
	r, ok := s.launcherHealth(ctx, machine, launcher)
	// A limit may predate this hub connection, so no turn-ended event will record it. Read only the cached
	// matching sessions; a newer successful check must not be undone by an old stopped turn.
	limited, _ := s.nodeSessionsWhere(machine, func(sess *proto.Session) bool {
		return sess.QuotaScope() == "" && sess.Launcher == launcher && sess.TurnErrorKind == proto.TurnErrorUsageLimit &&
			sess.TurnError != "" && (sess.Agent == "agy" || launcher == "agy" || sess.TurnErrorResetsAt != nil && sess.TurnErrorResetsAt.After(time.Now())) &&
			(!ok || r.State != healthOK || sess.UpdatedAt.After(r.CheckedAt))
	})
	for _, sess := range limited {
		s.recordLauncherSessionLimit(ctx, machine, sess)
	}
	if len(limited) > 0 {
		r, ok = s.launcherHealth(ctx, machine, launcher)
	}
	return r, ok && r.unusable() && !r.agyQuota()
}

// ---- classifying ----

var launcherErrorKinds = []struct {
	kind string
	re   *lazyre.Regexp
}{
	// First: its markers are specific to the node's onboarding messages (node/claudeonboarding.go). Both the Chinese
	// and the English message carry hasCompletedOnboarding, so no Chinese literal is needed here (i18n baseline).
	{errKindOnboarding, lazyre.New(`hasCompletedOnboarding|first-run setup`)},
	// Then the limit: its words name no other cause, and its line may carry a prefix ("Error: …"). Claude Code's own
	// line ("You've hit your session limit · resets 4:20pm (…)", an older "Claude AI usage limit reached|…") and
	// Codex's (its message, its error kinds in a rollout and the app-server). A gateway's 429, "rate limit" or "quota"
	// is not a subscription's limit and stays in its class.
	{errKindUsageLimit, lazyre.New(`(?i)\byou(?:'|’)ve hit your [^·\n.]{0,40}\blimit\b|usage limit reached|usage_limit_exceeded|usageLimitExceeded|\bindividual quota reached\b`)},
	// Before model_route: an exhausted upstream pool message may also name the requested model ("no eligible upstream
	// account for model …"), which is a pool outage rather than a bad model name (#13372).
	{errKindUpstream, lazyre.New(`(?i)no other eligible account|no eligible upstream|upstream attempt budget`)},
	{errKindModelRoute, lazyre.New(`(?i)bare claude model name|cannot be routed|no account match|model[^.\n]{0,60}(not found|not supported|not available|does not exist|unknown)|unknown model|invalid model`)},
	{errKindAuth, lazyre.New(`(?i)\b40[13]\b|invalid (or missing )?(api[ _-]?key|x-api-key|token|bearer)|authentication_error|unauthori[sz]ed|not logged in|please run /login|token (has )?expired|permission_error|forbidden|requires \w+ auth|no \w+ auth token|auth login`)},
	// A JSON-RPC "Method not found" is a CLI that predates a method its runtime calls (an Antigravity CLI without
	// session/set_mode, #14533): updating the CLI is the fix.
	{errKindCLIOutdated, lazyre.New(`(?i)unknown option|unrecognized option|unexpected argument|method not found|please (update|upgrade)|(update|upgrade) (claude|codex|your)|version[^.\n]{0,40}(too old|no longer supported|not supported|outdated)|minimum (required )?version|requires (a )?newer`)},
	{errKindTimeout, lazyre.New(`(?i)context deadline exceeded|deadline exceeded|timed? ?out|秒内没有回答`)},
}

// classifyLauncherError names the class of a launcher's error, the first that matches. A CLI's own quota line (agy's
// "⚠ RESOURCE_EXHAUSTED (code 429): …", proto.CLIErrorKind) is its account's limit, as the Antigravity runtime
// classes the same error in a turn: nothing on the machine is broken, so no repair is tried (#18444).
func classifyLauncherError(text string) string {
	if kind, _ := proto.CLIErrorKind(text); kind == proto.CLIErrorQuota {
		return errKindUsageLimit
	} else if kind == proto.CLIErrorSignedOut {
		return errKindAuth
	}
	for _, k := range launcherErrorKinds {
		if k.re.MatchString(text) {
			return k.kind
		}
	}
	return errKindOther
}

var nativeNotLoggedInRe = lazyre.New(`(?i)not logged in|please run /login|missing bearer|401\s+unauthori[sz]ed|\bunauthori[sz]ed\b|unauthenticated|auth_required|no oauth token|no \w+ auth token|requires \w+ auth|auth login|codex_not_logged_in|sign in|please log in|authentication_error|invalid (or missing )?(api[ _-]?key|x-api-key|token|bearer)|token (has )?expired`)

// isNativeNotLoggedIn reports whether a failure on a native sign-in channel means missing local credentials rather
// than a broken managed gateway or CLI defect.
func isNativeNotLoggedIn(cleanErr, kind, code string, explicit bool) bool {
	if explicit || kind == errKindNotLoggedIn {
		return true
	}
	if code == proto.CodeCodexNotLoggedIn || code == proto.CodeClaudeNotLoggedIn || code == proto.TurnErrorNotLoggedIn {
		return true
	}
	if cliKind, _ := proto.CLIErrorKind(cleanErr); cliKind == proto.CLIErrorSignedOut {
		return true
	}
	if kind == errKindAuth && nativeNotLoggedInRe.MatchString(cleanErr) {
		return true
	}
	return false
}

// codedLauncherErrorKinds are the node's coded start failures that name their class themselves. Their words are in the
// node's language, so the class comes from the code, never from a guess at the text.
var codedLauncherErrorKinds = map[string]string{
	proto.CodeCodexNotLoggedIn:  errKindAuth, // Codex opened on its sign-in screen (node/codex_start.go)
	proto.CodeClaudeNotLoggedIn: errKindAuth, // Claude's pre-start auth probe authoritatively reported signed out (node/claude_start_signin.go)
}

// codedLauncherErrorKind is the class err's code names (codedLauncherErrorKinds), "" when it names none: its words
// are then what classifyLauncherError reads.
func codedLauncherErrorKind(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return codedLauncherErrorKinds[re.Code]
	}
	return ""
}

// repairNow: a current failure the repairs know right away; the others wait for a second one in a row. Never a usage limit,
// an exhausted upstream account pool, an unfinished first-run setup, or a native channel that is simply not logged in.
func (r LauncherHealth) repairNow() bool {
	if r.State == healthNotLoggedIn || r.State != healthFailing || !r.failing() {
		return false
	}
	switch r.Kind {
	case errKindUsageLimit, errKindOnboarding, errKindUpstream, errKindNotLoggedIn:
		return false
	case errKindModelRoute, errKindAuth, errKindCLIOutdated:
		return true
	}
	return r.Fails >= 2
}

type executionHealthResponse struct {
	Records []LauncherHealth `json:"records"`
}

// ---- the loop and the routes ----

// healthLoop checks every healthTick or at an earlier recovery deadline.
func (s *Service) healthLoop(ctx context.Context) {
	wake := make(chan struct{}, 1)
	s.health.mu.Lock()
	s.health.wake = wake
	s.health.mu.Unlock()
	for ctx.Err() == nil {
		if s.hello(ctx).Assistant.Standby { // a member hub's machines are its center's to check
			select {
			case <-ctx.Done():
				return
			case <-time.After(healthTick):
			}
			continue
		}
		interval := s.healthRound(ctx, false)
		s.waitHealthRound(ctx, wake, interval)
	}
}

func (s *Service) waitHealthRound(ctx context.Context, wake <-chan struct{}, interval time.Duration) {
	now := time.Now()
	next := now.Add(s.healthRoundDelay(now, interval))
	for time.Now().Before(next) {
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			return
		case <-wake:
			timer.Stop()
			now := time.Now()
			if earlier := now.Add(s.healthRoundDelay(now, interval)); earlier.Before(next) {
				next = earlier
			}
		}
	}
}

func (s *Service) launcherHealthRoutes() {
	s.manualQuotaRoutes()
	s.handle("GET /api/v1/launchers/health", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		apierr.WriteJSON(w, executionHealthResponse{Records: s.healthRecordsFor(r.Context(), q.Get("state"), q.Get("machine"), q.Get("channel"))})
	})
	// A check now: of one launcher on one machine, all of a machine's, or every reachable machine's.
	s.handle("POST /api/v1/launchers/health/check", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
		defer cancel()
		q := r.URL.Query()
		machine, launcher := q.Get("machine"), q.Get("launcher")

		cfg := s.healthConfig(ctx)
		cfg.interval = 0 // everything is due
		var out []LauncherHealth
		for _, d := range s.devices(ctx) {
			if (machine != "" && d.ID != machine) || !d.Reachable {
				continue
			}
			records, _ := s.checkMachine(ctx, d, cfg, false, launcher)
			out = append(out, records...)
		}
		if out == nil {
			out = []LauncherHealth{}
		}
		apierr.WriteJSON(w, executionHealthResponse{Records: out})
	})
	// Channel × Machine health matrix query and on-demand check.
	s.handle("GET /api/v1/execution/health", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		apierr.WriteJSON(w, executionHealthResponse{Records: s.healthRecordsFor(r.Context(), q.Get("state"), q.Get("machine"), q.Get("channel"))})
	})
	s.handle("POST /api/v1/execution/health/check", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
		defer cancel()
		q := r.URL.Query()
		machine, channel := strings.TrimSpace(q.Get("machine")), strings.TrimSpace(q.Get("channel"))
		cfg := s.healthConfig(ctx)
		cfg.interval = 0 // everything is due
		var out []LauncherHealth
		for _, d := range s.devices(ctx) {
			if (machine != "" && d.ID != machine) || !d.Reachable {
				continue
			}
			records := s.checkMachineChannel(ctx, d, cfg, channel)
			out = append(out, records...)
		}
		if out == nil {
			out = []LauncherHealth{}
		}
		apierr.WriteJSON(w, executionHealthResponse{Records: out})
	})
}
