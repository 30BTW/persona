package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

var errUpgradePreflight = i18n.Err("hub-selfupdate.upgrade_checks_blocked")

// hubMigrationContractCheck inspects embedded SQL migrations for destructive contract DDL (overridable in tests).
var hubMigrationContractCheck = db.CheckEmbeddedMigrations

func migrationContractFindings(check func(db.Sets) ([]db.MigrationContractViolation, error)) ([]proto.HubUpgradeCheck, error) {
	if check == nil {
		check = db.CheckEmbeddedMigrations
	}
	violations, err := check(db.AllSets)
	if err != nil {
		return nil, err
	}
	if len(violations) == 0 {
		return nil, nil
	}
	var checks []proto.HubUpgradeCheck
	seen := map[proto.HubUpgradeAffected]bool{}
	for _, v := range violations {
		affected := proto.HubUpgradeAffectedHubDatabase
		if v.Part == "manager" {
			affected = proto.HubUpgradeAffectedManagerDatabase
		}
		if seen[affected] {
			continue
		}
		seen[affected] = true
		checks = append(checks, proto.HubUpgradeCheck{
			Category: proto.HubUpgradeCategoryDb,
			Severity: proto.HubUpgradeSeverityBlocking,
			Code:     proto.HubUpgradeCodeDatabaseIncompatible,
			Affected: []proto.HubUpgradeAffected{affected},
			NextStep: proto.HubUpgradeNextStepReviewUpdate,
		})
	}
	return checks, nil
}

func preflightBlocked(checks []proto.HubUpgradeCheck) bool {
	return slices.ContainsFunc(checks, func(c proto.HubUpgradeCheck) bool { return c.Severity == proto.HubUpgradeSeverityBlocking })
}

func (u *updater) candidateBlockedLocked(r *update.Published) bool {
	return r != nil && r == u.upgradeFor && u.upgradeStatus != nil && preflightBlocked(u.upgradeStatus.Checks)
}

func (u *updater) setPreflightLocked(r *update.Published, checks []proto.HubUpgradeCheck, problem string) {
	old := u.upgradeStatus
	if old != nil && old.Attempt != nil {
		return // an on-disk attempt owns the status while it requires recovery
	}
	var id proto.HubUpgradeCandidateID
	if len(checks) != 0 {
		if old != nil && samePreflightCandidate(u.upgradeFor, r) {
			id = old.CandidateID
		}
		if id == "" {
			id = proto.HubUpgradeCandidateID(installupgrade.NewCandidateID().String())
		}
	} else if old == nil || len(old.Checks) == 0 {
		return
	}
	if len(checks) == 0 {
		r = nil
	}
	u.upgradeFor, u.upgradeProblem = r, problem
	u.setUpgradeStatusLocked(id, checks, nil)
}

// A checksum refresh may replace the pointer without changing what the operator selected.
func samePreflightCandidate(a, b *update.Published) bool {
	if a == nil || b == nil || a.Source != b.Source {
		return false
	}
	am, bm := a.Manifest, b.Manifest
	return am.Build == bm.Build && am.Commit == bm.Commit && am.Version == bm.Version &&
		am.MinAppBuild == bm.MinAppBuild && am.MinClientProtocol == bm.MinClientProtocol && am.Protocol == bm.Protocol &&
		bytes.Equal(am.HubPreflight, bm.HubPreflight) && maps.Equal(am.Files, bm.Files) &&
		maps.EqualFunc(am.Programs, bm.Programs, func(a, b map[string]update.File) bool { return maps.Equal(a, b) })
}

func (u *updater) carryPreflightLocked(r *update.Published) {
	if u.upgradeFor == nil {
		return
	}
	if samePreflightCandidate(u.upgradeFor, r) {
		u.upgradeFor = r
	} else {
		u.setPreflightLocked(r, nil, "")
	}
}

// candidatePreflight checks the active database generations independently of the install journal. A release check
// can temporarily stage the verified Hub program. Development preview has no pinned program to test yet.
func (u *updater) candidatePreflight(ctx context.Context, r *update.Published, bin string) ([]proto.HubUpgradeCheck, string) {
	checks, problem, _ := u.preflightCandidate(ctx, r, bin)
	return checks, problem
}

func (u *updater) preflightCandidate(ctx context.Context, r *update.Published, bin string) (findings []proto.HubUpgradeCheck, problem string, plan installupgrade.CutoverPlan) {
	unavailable := func(err error) ([]proto.HubUpgradeCheck, string, installupgrade.CutoverPlan) {
		findings, reason := u.preflightUnavailable(err)
		return findings, reason, installupgrade.CutoverPlan{}
	}
	m := r.Manifest
	appFloor := m.MinAppBuild
	if appFloor <= proto.MinAppBuild {
		appFloor = 0
	}
	var activeHub *db.DB
	if u.h != nil && (bin != "" || r.Development == nil) {
		// A running Hub already has its active pool. Use its actual database for the generation check.
		activeHub, _ = u.h.store.(*db.DB)
	}
	if activeHub == nil && len(m.HubPreflight) == 0 && appFloor == 0 && m.MinClientProtocol <= 0 {
		return nil, "", plan
	}
	policy, err := installupgrade.ParseHubPolicy(m.HubPreflight)
	if err != nil {
		return unavailable(err)
	}
	candidateCommand := !policy.Empty()
	policy = policy.WithClientFloors(appFloor, m.MinClientProtocol)
	ctx, cancel := context.WithTimeout(ctx, updateRequestLimit)
	defer cancel()
	snapshot := policy.NewSnapshot(m.Build, m.Protocol)
	hubFrom, managerFrom := policy.MigrationGenerations()
	if activeHub == nil && (hubFrom != 0 || managerFrom != 0) {
		if u.h.cfg == nil {
			return []proto.HubUpgradeCheck{topologyFinding("upgrade_database")}, "upgrade_database", plan
		}
		activeHub, err = db.Attach(ctx, u.h.cfg.DatabaseURL, db.HubSet)
		if err != nil {
			return []proto.HubUpgradeCheck{topologyFinding("upgrade_database")}, "upgrade_database", plan
		}
		defer activeHub.Close()
	}
	if activeHub != nil {
		databases, err := inspectHubDatabases(ctx, u.h.cfg, activeHub, policy)
		if err != nil {
			u.h.logf("update: cannot select active databases: %v", err)
			return []proto.HubUpgradeCheck{topologyFinding("upgrade_database")}, "upgrade_database", plan
		}
		plan = databases.plan
		if reason := u.breakingTopology(ctx, plan, databases.split); reason != "" {
			return []proto.HubUpgradeCheck{topologyFinding(reason)}, reason, plan
		}
		for _, active := range databases.startupTracks() {
			snapshot.RequireDatabaseStartup(active.track, active.generation, active.ledger.CompatibilitySnapshot(active.track))
		}
		// Undeclared releases retain the baseline contract. A candidate declaring preflight must attest
		// to its write windows even on a generation-one installation.
		if !policy.Declared() {
			if checks := snapshot.BaselineDatabaseWriteChecks(); len(checks) != 0 {
				return checks, "upgrade_database", plan
			}
			contractChecks, err := migrationContractFindings(hubMigrationContractCheck)
			if err != nil {
				return unavailable(err)
			}
			if len(contractChecks) != 0 {
				return contractChecks, "upgrade_database", plan
			}
		} else {
			candidateCommand = true
		}
	}
	if policy.Empty() && !candidateCommand {
		return nil, "", plan
	}
	if policy.ReadsClients() {
		if err := u.collectUpgradeClients(ctx, &snapshot); err != nil {
			return unavailable(err)
		}
	}
	if policy.ReadsHubConfig() {
		raw, err := os.ReadFile(filepath.Join(u.h.cfg.dir, "hub.json"))
		if err != nil || !json.Valid(raw) {
			return unavailable(errors.New("cannot read Hub configuration for the declared check"))
		}
		policy.ReadHubConfig(&snapshot, raw)
	}
	if policy.ReadsExtensions() {
		if err := u.collectUpgradeExtensions(ctx, policy, &snapshot); err != nil {
			return unavailable(err)
		}
	}
	var checks []proto.HubUpgradeCheck
	if candidateCommand && (bin != "" || r.Development == nil) {
		if bin == "" {
			dir, err := os.MkdirTemp("", "persona-hub-preflight-")
			if err != nil {
				return unavailable(err)
			}
			defer os.RemoveAll(dir)
			bin, err = u.stageHubPreflight(ctx, r, dir)
			if err != nil {
				return unavailable(err)
			}
		}
		checks, err = installupgrade.RunHubPreflight(ctx, bin, policy, snapshot)
	} else {
		// A release may raise a client floor without opting in to the command. Development
		// preview can only evaluate known requirements until the pinned programs are built.
		checks = policy.Evaluate(snapshot)
	}
	if err != nil {
		return unavailable(err)
	}
	return checks, "", plan
}

func (u *updater) preflightUnavailable(err error) ([]proto.HubUpgradeCheck, string) {
	u.h.logf("update: candidate preflight did not complete: %v", err)
	return []proto.HubUpgradeCheck{{Category: proto.HubUpgradeCategoryConfig, Severity: proto.HubUpgradeSeverityBlocking,
		Code: proto.HubUpgradeCodeCheckRequired, NextStep: proto.HubUpgradeNextStepReviewUpdate}}, "upgrade_check_unavailable"
}

func (u *updater) stageHubPreflight(ctx context.Context, r *update.Published, dir string) (string, error) {
	platform := runtime.GOOS + "-" + runtime.GOARCH
	file := r.Manifest.Files[platform]
	if self, err := u.self(); err == nil && isProgram(self, "persona-hub") {
		file = r.Manifest.Programs["persona-hub"][platform]
	}
	if file.Name == "" {
		return "", errors.New("release has no candidate Hub program for this installation")
	}
	var bin string
	var err error
	if r.Source != "" {
		bin, err = update.Download(ctx, u.client, r.Source, file, dir)
	} else {
		var source updateSource
		source, err = u.installSource(r.Manifest)
		if err == nil {
			bin, err = update.DownloadRelease(ctx, u.client, source.url, r.Manifest, file, dir)
		}
	}
	if err != nil {
		return "", err
	}
	return bin, update.CheckBinary(ctx, bin, r.Manifest)
}

func (u *updater) collectUpgradeExtensions(ctx context.Context, policy installupgrade.HubPolicy, snapshot *installupgrade.HubSnapshot) error {
	cfg := u.h.cfg
	hubDB, managerDB, shared, err := backup.DiscoverDevelopment(backup.Options{Home: cfg.dir, DatabaseURL: cfg.DatabaseURL})
	if err != nil {
		return err
	}
	if shared {
		managerDB = hubDB
		hasData, err := db.HasManagerData(ctx, hubDB.URL)
		if err != nil || !hasData {
			return err
		}
	}
	d, err := db.Attach(ctx, managerDB.URL, db.ManagerSet)
	if err != nil {
		return err
	}
	defer d.Close()
	rows, err := d.Extensions(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := policy.ReadExtension(snapshot, row.ID, row.Enabled, row.Manifest, row.Config); err != nil {
			return err
		}
	}
	return nil
}

func (u *updater) collectUpgradeClients(ctx context.Context, s *installupgrade.HubSnapshot) error {
	h := u.h
	requests := []upgradeRequester{upgradeRequestedBy(ctx)}
	u.mu.Lock()
	if u.nowBy != (upgradeRequester{}) && u.nowBy != requests[0] {
		requests = append(requests, u.nowBy)
	}
	u.mu.Unlock()
	h.mu.Lock()
	clients := make([]*client, 0, len(h.clients))
	for c := range h.clients {
		if c.role == roleFull {
			clients = append(clients, c)
		}
	}
	h.mu.Unlock()
	seen := make(map[string]bool, len(clients))
	add := func(app assistantwire.ClientApp, active, requesting bool) {
		build, _ := strconv.Atoi(app.Build)
		s.AddClient(build, app.ClientProtocol, app.MinHubProtocol, active, requesting)
	}
	initiatorSeen := make([]bool, len(requests))
	for _, c := range clients {
		c.mu.Lock()
		meta := c.meta
		c.mu.Unlock()
		platform := strings.TrimSuffix(strings.ToLower(meta.Platform), "-app")
		if meta.Platform != "" && !clientAppPlatforms[platform] {
			continue // the Hub serves its Web client with the selected build
		}
		app, _ := clientAppOf(meta)
		app.ClientProtocol, app.MinHubProtocol = max(0, meta.ClientProtocol), max(0, meta.MinHubProtocol)
		requesting := false
		for i, request := range requests {
			if request.id != "" && c.device == request.id &&
				(request.app.Platform == "" || (request.app.Platform == meta.Platform && request.app.Version == meta.Version)) {
				initiatorSeen[i], requesting = true, true
			}
		}
		seen[c.device] = true
		add(app, true, requesting)
	}
	a := &h.apps
	a.mu.Lock()
	defer a.mu.Unlock()
	if !h.loadClientAppsLocked(ctx) {
		return errors.New("cannot read client version inventory")
	}
	for i, request := range requests {
		app, ok := a.byCred[request.id]
		requestPlatform := strings.TrimSuffix(strings.ToLower(request.app.Platform), "-app")
		if initiatorSeen[i] || (!clientAppPlatforms[requestPlatform] && (request.app.Platform != "" || app.Platform == "")) {
			continue
		}
		// Keep the observed protocol only for the same app build; a request can precede its new hello.
		if !ok || request.app.Platform != "" && (app.Platform != requestPlatform || !requestVersionMatches(request.app.Version, app)) {
			app, _ = clientAppOf(clientMeta{Platform: request.app.Platform, Version: request.app.Version})
		}
		add(app, true, true)
		seen[request.id] = true
	}
	for id, app := range a.byCred {
		if !seen[id] && !h.isDeviceRevoked(id) {
			add(app, false, false)
		}
	}
	return nil
}

type upgradeRequester struct {
	id  string
	app requestClient
}

func upgradeRequestedBy(ctx context.Context) upgradeRequester {
	return upgradeRequester{principalOf(ctx).ID, requestClientOf(ctx)}
}

func requestVersionMatches(version string, app assistantwire.ClientApp) bool {
	return version == app.Version || app.Build != "" && version == app.Version+"+"+app.Build
}
