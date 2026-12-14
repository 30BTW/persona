package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

var errUpgradePreflight = i18n.Err("hub-selfupdate.upgrade_checks_blocked")

const updatePreflightLimit = 30 * time.Second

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

func (u *updater) candidateRiskLocked(r *update.Published) proto.HubUpgradeRisk {
	if r != nil && r == u.upgradeFor && u.upgradeStatus != nil {
		return u.upgradeStatus.Risk
	}
	return ""
}

func (u *updater) candidateBlockedLocked(r *update.Published) bool {
	return u.candidateRiskLocked(r) != ""
}

type preflightResult struct {
	checks  []proto.HubUpgradeCheck
	clients []proto.HubUpgradeClient
	impact  map[clientImpact]struct{}
	problem string
	plan    installupgrade.CutoverPlan
}

type clientImpact struct {
	id, platform, version, build string
	protocol, minimumHub         int
}

type clientConfirmation struct {
	impact  map[clientImpact]struct{}
	token   string
	expires time.Time
}

func (u *updater) confirmationTokenLocked() string {
	confirmation := u.clientConfirmation
	if confirmation == nil || u.updateActiveLocked() || u.candidateRiskLocked(u.release) != proto.HubUpgradeRiskClientCompatWarning {
		return ""
	}
	if confirmation.token == "" || !time.Now().Before(confirmation.expires) {
		confirmation.token = randomHex(16)
		confirmation.expires = time.Now().Add(15 * time.Minute)
	}
	return confirmation.token
}

func (u *updater) setPreflightLocked(r *update.Published, result preflightResult) proto.HubUpgradeRisk {
	old := u.upgradeStatus
	if old != nil && old.Attempt != nil {
		return proto.HubUpgradeRiskHardBlock
	}
	var id proto.HubUpgradeCandidateID
	same := samePreflightCandidate(u.upgradeFor, r)
	if len(result.checks) != 0 || len(result.clients) != 0 {
		if old != nil && same {
			id = old.CandidateID
		}
		if id == "" {
			id = proto.HubUpgradeCandidateID(installupgrade.NewCandidateID().String())
		}
	} else if old == nil || old.CandidateID == "" {
		return ""
	} else {
		r = nil
	}
	u.upgradeFor, u.upgradeProblem = r, result.problem
	u.setUpgradeStatusLocked(id, result.checks, nil)
	if u.upgradeStatus.Risk == proto.HubUpgradeRiskClientCompatWarning &&
		(!same || u.clientConfirmation == nil || !maps.Equal(u.clientConfirmation.impact, result.impact)) {
		u.clientConfirmation = &clientConfirmation{impact: result.impact}
	}
	u.upgradeStatus.AffectedClients = slices.Clone(result.clients)
	for _, app := range result.clients {
		if app.PreviouslyIncompatible {
			u.upgradeStatus.PreviouslyIncompatibleCount++
		} else {
			u.upgradeStatus.NewlyIncompatibleCount++
		}
	}
	return u.upgradeStatus.Risk
}

// A checksum refresh may replace the pointer without changing what the operator selected.
func samePreflightCandidate(a, b *update.Published) bool {
	if a == nil || b == nil || a.Source != b.Source || (a.Development == nil) != (b.Development == nil) ||
		a.Development != nil && a.Development.BackupID != b.Development.BackupID {
		return false
	}
	am, bm := a.Manifest, b.Manifest
	equalFiles := func(left, right map[string]update.File) bool { return maps.Equal(left, right) }
	return am.Build == bm.Build && am.Commit == bm.Commit && am.Version == bm.Version &&
		am.MinAppBuild == bm.MinAppBuild && am.MinClientProtocol == bm.MinClientProtocol && am.Protocol == bm.Protocol &&
		bytes.Equal(am.HubPreflight, bm.HubPreflight) && maps.Equal(am.Files, bm.Files) &&
		maps.EqualFunc(am.Programs, bm.Programs, equalFiles) && maps.EqualFunc(am.Nodes, bm.Nodes, equalFiles)
}

func (u *updater) carryPreflightLocked(r *update.Published) {
	if u.upgradeFor == nil {
		return
	}
	if samePreflightCandidate(u.upgradeFor, r) {
		u.upgradeFor = r
	} else {
		u.setPreflightLocked(r, preflightResult{})
	}
}

// candidatePreflight checks the active database generations independently of the install journal. A release check
// can temporarily stage the verified Hub program. Development preview has no pinned program to test yet.
func (u *updater) candidatePreflight(ctx context.Context, r *update.Published, bin string) preflightResult {
	var result preflightResult
	unavailable := func(err error) preflightResult {
		u.h.logf("update: candidate preflight did not complete: %v", err)
		return preflightResult{problem: "upgrade_check_unavailable", clients: result.clients, checks: []proto.HubUpgradeCheck{{
			Category: proto.HubUpgradeCategoryConfig, Severity: proto.HubUpgradeSeverityBlocking,
			Code: proto.HubUpgradeCodeCheckRequired, NextStep: proto.HubUpgradeNextStepReviewUpdate,
		}}}
	}
	topology := func(reason string) preflightResult {
		return preflightResult{checks: []proto.HubUpgradeCheck{topologyFinding(reason)}, problem: reason, plan: result.plan}
	}
	m := r.Manifest
	var activeHub *db.DB
	if u.h != nil {
		// A running Hub already has its active pool. Use its actual database for the generation check.
		activeHub, _ = u.h.store.(*db.DB)
	}
	if activeHub == nil && len(m.HubPreflight) == 0 && m.MinAppBuild <= 0 && m.MinClientProtocol <= 0 {
		return result
	}
	policy, err := installupgrade.ParseHubPolicy(m.HubPreflight)
	if err != nil {
		return unavailable(err)
	}
	candidateCommand := policy.Declared()
	policy = policy.WithClientFloors(m.MinAppBuild, m.MinClientProtocol)
	if candidateCommand && bin == "" {
		dir, err := os.MkdirTemp("", "persona-hub-preflight-")
		if err != nil {
			return unavailable(err)
		}
		defer os.RemoveAll(dir)
		bin, err = u.stageHubPreflight(ctx, r, dir)
		if err != nil {
			return unavailable(fmt.Errorf("stage candidate Hub program: %w", err))
		}
	}
	// Read the live state after staging so a slow download neither consumes
	// the preflight deadline nor ages the compatibility snapshot.
	ctx, cancel := context.WithTimeout(ctx, updatePreflightLimit)
	defer cancel()
	snapshot := policy.NewSnapshot(m.Build, m.Protocol)
	hubFrom, managerFrom := policy.MigrationGenerations()
	if activeHub == nil && (hubFrom != 0 || managerFrom != 0) {
		if u.h.cfg == nil {
			return topology("upgrade_database")
		}
		activeHub, err = db.Attach(ctx, u.h.cfg.DatabaseURL, db.HubSet)
		if err != nil {
			return topology("upgrade_database")
		}
		defer activeHub.Close()
	}
	if activeHub != nil {
		databases, err := inspectHubDatabases(ctx, u.h.cfg, activeHub, policy)
		if err != nil {
			u.h.logf("update: cannot select active databases: %v", err)
			return topology("upgrade_database")
		}
		result.plan = databases.plan
		if reason := u.breakingTopology(ctx, result.plan, databases.split); reason != "" {
			return topology(reason)
		}
		for _, active := range databases.startupTracks() {
			snapshot.RequireDatabaseStartup(active.track, active.generation, active.ledger.CompatibilitySnapshot(active.track))
		}
		// Undeclared releases retain the baseline contract. A candidate declaring preflight must attest
		// to its write windows even on a generation-one installation.
		if !policy.Declared() {
			if checks := snapshot.BaselineDatabaseWriteChecks(); len(checks) != 0 {
				return preflightResult{checks: checks, problem: "upgrade_database", plan: result.plan}
			}
			contractChecks, err := migrationContractFindings(hubMigrationContractCheck)
			if err != nil {
				return unavailable(err)
			}
			if len(contractChecks) != 0 {
				return preflightResult{checks: contractChecks, problem: "upgrade_database", plan: result.plan}
			}
		}
	}
	if policy.Empty() && !candidateCommand {
		return result
	}
	if policy.ReadsClients() {
		result.impact = make(map[clientImpact]struct{})
		result.clients, err = u.collectUpgradeClients(ctx, &snapshot, policy, m.Protocol, result.impact)
		if err != nil {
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
	if candidateCommand {
		result.checks, err = installupgrade.RunHubPreflight(ctx, bin, policy, snapshot)
	} else {
		// A release may raise a client floor without opting in to the command.
		result.checks = policy.Evaluate(snapshot)
	}
	if err != nil {
		return unavailable(err)
	}
	return result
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
	downloadCtx, cancel := context.WithTimeout(ctx, updateDownloadLimit)
	defer cancel()
	if r.Source != "" {
		bin, err = update.Download(downloadCtx, u.client, r.Source, file, dir)
	} else {
		var source updateSource
		source, err = u.installSource(r.Manifest)
		if err == nil {
			bin, err = update.DownloadRelease(downloadCtx, u.client, source.url, r.Manifest, file, dir)
		}
	}
	if err != nil {
		return "", err
	}
	if err := downloadCtx.Err(); err != nil {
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

func (h *Hub) upgradeDeviceNames(ctx context.Context, now time.Time) (map[string]string, error) {
	if h.store == nil {
		return nil, nil
	}
	tokens, err := h.store.DeviceTokens(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(tokens))
	for _, token := range tokens {
		if token.RevokedAt == nil && (token.ExpiresAt == nil || token.ExpiresAt.After(now)) {
			names[token.ID] = token.Name
		}
	}
	return names, nil
}

func (u *updater) collectUpgradeClients(ctx context.Context, snapshot *installupgrade.HubSnapshot, policy installupgrade.HubPolicy, protocol int, impact map[clientImpact]struct{}) ([]proto.HubUpgradeClient, error) {
	now := time.Now()
	apps, ok := u.h.clientAppSnapshot(ctx, now)
	if !ok {
		return nil, errors.New("cannot read client version inventory")
	}
	names, err := u.h.upgradeDeviceNames(ctx, now)
	if err != nil {
		return nil, err
	}
	current := installupgrade.HubPolicy{}.WithClientFloors(proto.MinAppBuild, proto.MinClientProtocol)
	var affected []proto.HubUpgradeClient
	byID := make(map[string]int)
	u.visitUpgradeClients(ctx, apps, func(id string, app assistantwire.ClientApp, active, requesting bool) {
		name, registered := names[id]
		if u.h.isDeviceRevoked(id) || names != nil && !registered && id != "" && !strings.HasPrefix(id, "pair_") {
			return
		}
		build, _ := strconv.Atoi(app.Build)
		previous := current.CheckClient(proto.Protocol, build, app.ClientProtocol, app.MinHubProtocol) != installupgrade.ClientCompatible()
		if !previous {
			snapshot.AddClient(build, app.ClientProtocol, app.MinHubProtocol, active, requesting)
		}
		if policy.CheckClient(protocol, build, app.ClientProtocol, app.MinHubProtocol) == installupgrade.ClientCompatible() {
			return
		}
		if !previous {
			impact[clientImpact{id, app.Platform, app.Version, app.Build, app.ClientProtocol, app.MinHubProtocol}] = struct{}{}
		}
		row := proto.HubUpgradeClient{Name: name, Platform: app.Platform, Version: app.Version, Build: app.Build, Online: active, PreviouslyIncompatible: previous}
		if !active {
			row.LastSeen = app.SeenAt.UTC().Format(time.RFC3339)
			row.Collapsed = now.Sub(app.SeenAt) >= clientAppsLongOffline
		}
		if id != "" {
			if index, exists := byID[id]; exists {
				if affected[index].PreviouslyIncompatible && !previous {
					affected[index] = row
				}
				return
			}
			byID[id] = len(affected)
		}
		affected = append(affected, row)
	})
	slices.SortFunc(affected, func(left, right proto.HubUpgradeClient) int {
		if left.Online != right.Online {
			if left.Online {
				return -1
			}
			return 1
		}
		if left.LastSeen != right.LastSeen {
			return strings.Compare(right.LastSeen, left.LastSeen)
		}
		return strings.Compare(left.Name, right.Name)
	})
	return affected, nil
}

func (u *updater) visitUpgradeClients(ctx context.Context, apps map[string]assistantwire.ClientApp, add func(string, assistantwire.ClientApp, bool, bool)) {
	requests := []upgradeRequester{upgradeRequestedBy(ctx)}
	u.mu.Lock()
	if u.nowBy != (upgradeRequester{}) && u.nowBy != requests[0] {
		requests = append(requests, u.nowBy)
	}
	u.mu.Unlock()
	h := u.h
	h.mu.Lock()
	clients := make([]*client, 0, len(h.clients))
	for c := range h.clients {
		if c.role == roleFull || c.role == roleAnswer {
			clients = append(clients, c)
		}
	}
	h.mu.Unlock()
	initiatorSeen := make([]bool, len(requests))
	for _, c := range clients {
		c.mu.Lock()
		meta := c.meta
		c.mu.Unlock()
		platform := clientAppPlatform(meta.Platform)
		if !clientAppPlatforms[platform] && (meta.Platform != "" || c.role != roleFull) {
			continue // the Hub serves its Web client with the selected build
		}
		app, _ := clientAppOf(meta)
		app.ClientProtocol, app.MinHubProtocol = max(0, meta.ClientProtocol), max(0, meta.MinHubProtocol)
		requesting := false
		for i, request := range requests {
			if request.id != "" && c.device == request.id &&
				(request.app.Platform == "" || (clientAppPlatform(request.app.Platform) == platform && requestVersionMatches(request.app.Version, app))) {
				initiatorSeen[i], requesting = true, true
			}
		}
		add(c.device, app, true, requesting)
		delete(apps, c.device)
	}
	for i, request := range requests {
		app, ok := apps[request.id]
		requestPlatform := clientAppPlatform(request.app.Platform)
		if initiatorSeen[i] || (!clientAppPlatforms[requestPlatform] && (request.app.Platform != "" || !clientAppPlatforms[app.Platform])) {
			continue
		}
		// Keep the observed protocol only for the same app build; a request can precede its new hello.
		if !ok || request.app.Platform != "" && (app.Platform != requestPlatform || !requestVersionMatches(request.app.Version, app)) {
			app, _ = clientAppOf(clientMeta{Platform: request.app.Platform, Version: request.app.Version})
		}
		add(request.id, app, true, true)
		delete(apps, request.id)
	}
	for id, app := range apps {
		if clientAppPlatforms[app.Platform] {
			add(id, app, false, false)
		}
	}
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
