package assembly

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/settings/migrate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/extmgr/twinmigrate"
	"github.com/nwverse/persona/server/internal/identity"
)

// MachinePorts carries the few root-only profile and component accessors needed by migration without adding a
// Service field. S is the root profile type; the generic bundle lets the composition root pass its existing methods
// directly without an import cycle. Fields stay unexported.
type MachinePorts[S any] struct {
	machineAndMain  func(context.Context) (string, string)
	savedProfile    func(context.Context) (S, bool)
	updateSettings  func(context.Context, func(*S) error, func(S) error) (S, error)
	setMachine      func(*S, string)
	machineOf       func(S) string
	managerID       func() string
	mainLauncher    func(context.Context) string
	models          func() *models.Component
	conversations   func() *convswitch.Component
	resolveSwitch   func(string) convswitch.Resolver
	tasks           func() *schedule.Component
	extensions      func() any
	physicalDevices func() any
}

// NewMachinePorts constructs the root-only port bundle from existing method values and field accessors.
func NewMachinePorts[S any](machineAndMain func(context.Context) (string, string),
	savedProfile func(context.Context) (S, bool),
	updateSettings func(context.Context, func(*S) error, func(S) error) (S, error),
	setMachine func(*S, string), machineOf func(S) string,
	managerID func() string,
	mainLauncher func(context.Context) string,
	models func() *models.Component,
	conversations func() *convswitch.Component,
	resolveSwitch func(string) convswitch.Resolver,
	tasks func() *schedule.Component,
	extensions func() any,
	physicalDevices func() any) MachinePorts[S] {
	return MachinePorts[S]{
		machineAndMain: machineAndMain, savedProfile: savedProfile, updateSettings: updateSettings,
		setMachine: setMachine, machineOf: machineOf, managerID: managerID, mainLauncher: mainLauncher, models: models, conversations: conversations,
		resolveSwitch: resolveSwitch, tasks: tasks, extensions: extensions, physicalDevices: physicalDevices,
	}
}

// CheckMigrationMachine allows an expected old value or the already-applied target, but refuses to overwrite a newer
// user choice. updateSettingsChecked runs it against the fresh profile under the profile write lock.
func CheckMigrationMachine(current, expected, target string) error {
	if current == expected || current == target {
		return nil
	}
	return migrate.ErrConflict
}

type migrationStore struct{ current func() platform.Store }

func (s migrationStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	st := s.current()
	if st == nil {
		return false, errors.New("assistant store is unavailable")
	}
	return st.Setting(ctx, key, out)
}

func (s migrationStore) UpdateSetting(ctx context.Context, key string,
	edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	st := s.current()
	if st == nil {
		return nil, errors.New("assistant store is unavailable")
	}
	type settingUpdater interface {
		UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
	}
	updater, ok := st.(settingUpdater)
	if !ok {
		return nil, errors.New("assistant store does not support atomic settings updates")
	}
	return updater.UpdateSetting(ctx, key, edit)
}

type migrationAdapter[S any] struct {
	base  platform.Base
	ports MachinePorts[S]
}

type migrationModule struct{ service *migrate.Service }

func (m migrationModule) Name() seam.ModuleName { return seam.NewModuleName("assistant-migration") }

func (m migrationModule) Register(k seam.Kernel) {
	migrate.Routes(kernelRoutes{k}.Handle, m.service)
}

func registerMigration[S any](reg *seam.Registry, store func() platform.Store, base platform.Base, ports MachinePorts[S]) {
	reg.Register(migrationModule{service: newMigrationService(store, base, ports)})
}

func newMigrationService[S any](store func() platform.Store, base platform.Base, ports MachinePorts[S]) *migrate.Service {
	return migrate.New(migrationStore{current: store}, &migrationAdapter[S]{base: base, ports: ports})
}

func (a *migrationAdapter[S]) DefaultMachine(ctx context.Context) (string, string, error) {
	machine, _ := a.ports.machineAndMain(ctx)
	profile, ok := a.ports.savedProfile(ctx)
	if !ok {
		return "", "", errors.New("assistant profile is unavailable")
	}
	raw := a.ports.machineOf(profile)
	if machine == "" {
		machine = raw
	}
	return machine, raw, nil
}

func (a *migrationAdapter[S]) CompareSwapDefaultMachine(ctx context.Context, expected, target string) error {
	if a.ports.updateSettings == nil {
		return errors.New("default machine conditional update is unavailable")
	}
	_, err := a.ports.updateSettings(ctx,
		func(profile *S) error { a.ports.setMachine(profile, target); return nil },
		func(profile S) error { return CheckMigrationMachine(a.ports.machineOf(profile), expected, target) })
	return err
}

func (a *migrationAdapter[S]) InspectTarget(ctx context.Context, machine string) (
	assistantwire.AssistantMigrationTarget, error) {
	device, ok := a.base.Device(ctx, machine)
	if !ok {
		return assistantwire.AssistantMigrationTarget{LauncherState: "unknown", MappingState: "unknown"}, nil
	}
	target := assistantwire.AssistantMigrationTarget{
		MachineID: assistantwire.AssistantMigrationMachineID(machine), Online: device.Online || device.Reachable,
		LauncherName: a.ports.mainLauncher(ctx), MappingState: "unknown",
	}
	if target.Online && a.ports.models != nil {
		target.LauncherName, target.LauncherState, target.MappingState, target.ReasonCode =
			a.ports.models().MigrationLauncher(ctx, machine, a.ports.mainLauncher(ctx))
	} else {
		target.LauncherState, target.MappingState, target.ReasonCode = "unknown", "unknown", "target_offline"
	}
	return target, nil
}

func (a *migrationAdapter[S]) InspectSpaces(ctx context.Context, source, _ string) (
	[]assistantwire.AssistantMigrationItem, error) {
	sessions, err := a.base.Sessions(ctx, source)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []assistantwire.AssistantMigrationItem
	for _, session := range sessions {
		if session.WorkspaceID == "" || seen[session.WorkspaceID] {
			continue
		}
		seen[session.WorkspaceID] = true
		out = append(out, assistantwire.AssistantMigrationItem{
			ID:   assistantwire.AssistantMigrationItemID("space:" + session.WorkspaceID),
			Kind: assistantwire.AssistantMigrationSpace, Title: session.WorkspaceID,
			Status: assistantwire.AssistantMigrationUnsupported, ReasonCode: "separate_review",
		})
	}
	return out, nil
}

type migrationProfile struct {
	Main string `json:"main"`
	Pins []struct {
		ConversationID string `json:"conversation_id"`
		MachineID      string `json:"machine_id"`
	} `json:"pinned_conversations"`
}

func (a *migrationAdapter[S]) InspectConversations(ctx context.Context, source, target, launcher string,
	includeOther bool, selected []string, selectionSpecified bool) ([]assistantwire.AssistantMigrationItem, error) {
	profileValue, ok := a.ports.savedProfile(ctx)
	if !ok {
		return nil, errors.New("assistant profile is unavailable")
	}
	raw, err := json.Marshal(profileValue)
	if err != nil {
		return nil, err
	}
	var profile migrationProfile
	if err := json.Unmarshal(raw, &profile); err != nil {
		return nil, err
	}
	machine, mainID := a.ports.machineAndMain(ctx)
	if mainID == "" {
		mainID = profile.Main
	}
	required := map[string]bool{mainID: mainID != ""}
	for _, pin := range profile.Pins {
		if pin.MachineID == "" || pin.MachineID == source || pin.MachineID == machine {
			required[pin.ConversationID] = true
		}
	}
	sessions, err := a.base.Sessions(ctx, source)
	if err != nil {
		return nil, err
	}
	titles := map[string]string{}
	candidates := make([]string, 0, len(sessions))
	seen := map[string]bool{}
	for _, session := range sessions {
		if !session.Assistant || session.Archived || session.SessionID == "" || seen[session.SessionID] {
			continue
		}
		seen[session.SessionID] = true
		titles[session.SessionID] = session.Title
		if required[session.SessionID] || includeOther {
			candidates = append(candidates, session.SessionID)
		}
	}
	requiredIDs := make([]string, 0, len(required))
	for id := range required {
		if id != "" {
			requiredIDs = append(requiredIDs, id)
		}
	}
	sort.Strings(requiredIDs)
	for _, id := range requiredIDs {
		if !seen[id] {
			candidates = append(candidates, id)
		}
	}
	selectedSet := map[string]bool{}
	if selectionSpecified {
		for _, id := range selected {
			selectedSet[id] = true
		}
		for _, id := range requiredIDs {
			selectedSet[id] = true
		}
		candidateSet := make(map[string]bool, len(candidates))
		for _, id := range candidates {
			candidateSet[id] = true
		}
		for _, id := range append(append([]string(nil), selected...), requiredIDs...) {
			if !candidateSet[id] {
				candidateSet[id] = true
				candidates = append(candidates, id)
			}
		}
	}
	launcher = strings.TrimSpace(launcher)
	if launcher == "" {
		launcher = "claude"
	}
	resolve := a.ports.resolveSwitch(source)
	byID := map[string]assistantwire.AssistantMigrationItem{}
	for start := 0; start < len(candidates); start += 50 {
		end := min(start+50, len(candidates))
		report, err := a.ports.conversations().Preview(ctx, convswitch.ConversationsSwitchArgs{
			Machine: source, TargetMachine: target, ConversationIDs: candidates[start:end], Launcher: launcher,
		}, resolve)
		if err != nil {
			return nil, err
		}
		for _, item := range report.Items {
			status := assistantwire.AssistantMigrationReady
			reason := item.Reason
			if item.Outcome == convswitch.Refused {
				status = assistantwire.AssistantMigrationBlocked
				if strings.Contains(strings.ToLower(item.Reason), "busy") {
					status = assistantwire.AssistantMigrationBusy
				}
			}
			byID[item.ConversationID] = assistantwire.AssistantMigrationItem{
				ID:   assistantwire.AssistantMigrationItemID(item.ConversationID),
				Kind: assistantwire.AssistantMigrationConversation, Title: titles[item.ConversationID],
				Status: status, ReasonCode: reason, Required: required[item.ConversationID],
			}
		}
	}
	out := make([]assistantwire.AssistantMigrationItem, 0, len(candidates))
	for _, id := range candidates {
		item, ok := byID[id]
		if !ok {
			item = assistantwire.AssistantMigrationItem{
				ID: assistantwire.AssistantMigrationItemID(id), Kind: assistantwire.AssistantMigrationConversation,
				Title: titles[id], Status: assistantwire.AssistantMigrationUnknown, ReasonCode: "switch_preview_missing",
				Required: required[id],
			}
		}
		item.Selected = statusSelectable(item.Status) &&
			(!selectionSpecified || selectedSet[id] || required[id])
		out = append(out, item)
	}
	return out, nil
}

func statusSelectable(status assistantwire.AssistantMigrationItemStatus) bool {
	return status == assistantwire.AssistantMigrationReady || status == assistantwire.AssistantMigrationBusy
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func (a *migrationAdapter[S]) StartConversations(ctx context.Context, source, target, launcher string, ids []string) (
	[]string, []assistantwire.AssistantMigrationItem, error) {
	launcher = strings.TrimSpace(launcher)
	if launcher == "" {
		launcher = "claude"
	}
	report, err := a.ports.conversations().Start(ctx, convswitch.ConversationsSwitchArgs{
		Machine: source, TargetMachine: target, ConversationIDs: ids, Launcher: launcher,
	}, a.ports.resolveSwitch(source))
	var batches []string
	if report.BatchID != "" {
		batches = []string{report.BatchID}
	}
	items := migrationConversationItems(report)
	if err != nil {
		if report.BatchID != "" || errors.Is(err, context.DeadlineExceeded) {
			err = migrate.Uncertain(err)
		} else {
			err = migrate.Temporary(err)
		}
	}
	return batches, items, err
}

func migrationConversationItems(report convswitch.ConversationSwitchReport) []assistantwire.AssistantMigrationItem {
	items := make([]assistantwire.AssistantMigrationItem, 0, len(report.Items))
	for _, item := range report.Items {
		status := assistantwire.AssistantMigrationRunning
		switch item.Outcome {
		case convswitch.Switched:
			status = assistantwire.AssistantMigrationSucceeded
		case convswitch.Refused:
			status = assistantwire.AssistantMigrationFailed
		case convswitch.Queued, convswitch.Switching, convswitch.Ready:
			status = assistantwire.AssistantMigrationRunning
		}
		if item.Phase == "in_doubt" {
			status = assistantwire.AssistantMigrationInDoubt
		}
		items = append(items, assistantwire.AssistantMigrationItem{
			ID: assistantwire.AssistantMigrationItemID(item.ConversationID), Status: status,
			ReasonCode: item.Code, Error: item.Reason, OperationID: assistantwire.AssistantMigrationOperationID(item.OperationID),
			BatchID:   assistantwire.AssistantMigrationBatchID(report.BatchID),
			Retryable: item.Code == "busy" || item.Code == assistantwire.CodeConversationBusy,
		})
	}
	return items
}

func (a *migrationAdapter[S]) RestoreConversations(ctx context.Context, source string, batchIDs []string) (
	[]string, []assistantwire.AssistantMigrationItem, error) {
	reverseIDs := make([]string, 0, len(batchIDs))
	var results []assistantwire.AssistantMigrationItem
	for _, id := range batchIDs {
		report, err := a.ports.conversations().Restore(ctx, id, a.ports.resolveSwitch(source))
		if report.BatchID != "" {
			reverseIDs = append(reverseIDs, report.BatchID)
		}
		results = append(results, migrationConversationItems(report)...)
		if err != nil {
			return reverseIDs, results, err
		}
	}
	return reverseIDs, results, nil
}

func (a *migrationAdapter[S]) ConversationStatus(ctx context.Context, batchID string) (
	assistantwire.AssistantMigrationItemStatus, string, []assistantwire.AssistantMigrationItem, error) {
	report, err := a.ports.conversations().Status(ctx, batchID)
	if err != nil {
		return assistantwire.AssistantMigrationUnknown, "", nil, err
	}
	items := migrationConversationItems(report)
	if !report.Settled {
		return assistantwire.AssistantMigrationRunning, "pending", items, nil
	}
	for _, item := range report.Items {
		if item.Outcome == convswitch.Refused || item.Phase == "rejected" {
			return assistantwire.AssistantMigrationFailed, "retryable", items, nil
		}
	}
	return assistantwire.AssistantMigrationSucceeded, "", items, nil
}

func (a *migrationAdapter[S]) InspectTasks(ctx context.Context, source string, ids []string) (
	[]assistantwire.AssistantMigrationItem, error) {
	return a.ports.tasks().MigrationInspect(ctx, source, ids)
}

func (a *migrationAdapter[S]) CaptureTask(ctx context.Context, id string) (json.RawMessage, error) {
	return a.ports.tasks().MigrationCapture(ctx, id)
}

func (a *migrationAdapter[S]) RebindTask(ctx context.Context, id, target string, before json.RawMessage) (
	json.RawMessage, error) {
	after, err := a.ports.tasks().MigrationRebind(ctx, id, target, before)
	return after, mapMigrationConflict(err)
}

func (a *migrationAdapter[S]) RestoreTask(ctx context.Context, id string, before, after json.RawMessage) error {
	return mapMigrationConflict(a.ports.tasks().MigrationRestore(ctx, id, before, after))
}

type migrationTwin interface {
	MigrationInspect(context.Context, string) (assistantwire.AssistantMigrationItem, error)
	MigrationCapture(context.Context) (json.RawMessage, error)
	MigrationRebind(context.Context, string, json.RawMessage) (json.RawMessage, error)
	MigrationRestore(context.Context, json.RawMessage, json.RawMessage) error
}

type migrationTwinProvider interface {
	InboxTwinMigration() *twinmigrate.Service
}

func (a *migrationAdapter[S]) twin() migrationTwin {
	if a.ports.extensions == nil {
		return nil
	}
	if provider, ok := a.ports.extensions().(migrationTwinProvider); ok {
		return provider.InboxTwinMigration()
	}
	twin, _ := a.ports.extensions().(migrationTwin)
	return twin
}

func (a *migrationAdapter[S]) InspectInboxTwin(ctx context.Context, source string) (
	assistantwire.AssistantMigrationItem, error) {
	if twin := a.twin(); twin != nil {
		return twin.MigrationInspect(ctx, source)
	}
	return assistantwire.AssistantMigrationItem{
		ID: "inbox_twin", Kind: assistantwire.AssistantMigrationInboxTwin,
		Status: assistantwire.AssistantMigrationUnsupported, ReasonCode: "inbox_twin_unavailable",
	}, nil
}

func (a *migrationAdapter[S]) CaptureInboxTwin(ctx context.Context) (json.RawMessage, error) {
	if twin := a.twin(); twin != nil {
		return twin.MigrationCapture(ctx)
	}
	return nil, errors.New("Inbox AI twin settings are unavailable")
}

func (a *migrationAdapter[S]) RebindInboxTwin(ctx context.Context, target string, before json.RawMessage) (
	json.RawMessage, error) {
	if twin := a.twin(); twin != nil {
		after, err := twin.MigrationRebind(ctx, target, before)
		return after, mapMigrationConflict(err)
	}
	return nil, errors.New("Inbox AI twin settings are unavailable")
}

func (a *migrationAdapter[S]) RestoreInboxTwin(ctx context.Context, before, after json.RawMessage) error {
	if twin := a.twin(); twin != nil {
		return mapMigrationConflict(twin.MigrationRestore(ctx, before, after))
	}
	return errors.New("Inbox AI twin settings are unavailable")
}

func mapMigrationConflict(err error) error {
	if err == nil {
		return nil
	}
	text := strings.ToLower(err.Error())
	if strings.Contains(text, "conflict") || strings.Contains(text, "revision") || strings.Contains(text, "changed") {
		return fmt.Errorf("%w: %v", migrate.ErrConflict, err)
	}
	return err
}

func (a *migrationAdapter[S]) assistantRoot(ctx context.Context, machine string) (string, error) {
	device, ok := a.base.Device(ctx, machine)
	if !ok || device.Home == "" {
		return "", fmt.Errorf("home directory for %s is unknown", machine)
	}
	return identity.StateDirOn(device.Home, device.DataDir, identity.AssistantDirName(a.ports.managerID())), nil
}

type fsListReply struct {
	Entries []struct {
		Name    string `json:"name"`
		Path    string `json:"path"`
		Kind    string `json:"kind"`
		Dir     bool   `json:"dir"`
		Size    int64  `json:"size"`
		Symlink bool   `json:"symlink"`
	} `json:"entries"`
	Truncated bool `json:"truncated"`
}

func (a *migrationAdapter[S]) ListAssistantFiles(ctx context.Context, machine, directory string) (
	[]assistantwire.AssistantMigrationItem, bool, error) {
	root, err := a.assistantRoot(ctx, machine)
	if err != nil {
		return nil, false, err
	}
	var reply fsListReply
	err = a.base.Call(ctx, machine, "fs.list", map[string]any{
		"cwd": root, "path": filepath.FromSlash(directory),
	}, &reply)
	if err != nil {
		return nil, false, err
	}
	items := make([]assistantwire.AssistantMigrationItem, 0, len(reply.Entries))
	for _, entry := range reply.Entries {
		if entry.Name == "" || entry.Name == "." || entry.Name == ".." || strings.ContainsAny(entry.Name, "/\\\x00") {
			return nil, false, errors.New("node returned an unsafe assistant-file name")
		}
		if entry.Symlink || entry.Kind == "link" {
			return nil, false, errors.New("symlinks are excluded fail-closed")
		}
		directoryEntry := entry.Dir || entry.Kind == "dir" || entry.Kind == "directory"
		rel := entry.Name
		if directory != "" {
			rel = path.Join(directory, entry.Name)
		}
		items = append(items, assistantwire.AssistantMigrationItem{
			ID: assistantwire.AssistantMigrationItemID(rel), Path: rel, Directory: directoryEntry, Bytes: entry.Size,
		})
	}
	return items, reply.Truncated, nil
}

func (a *migrationAdapter[S]) StatAssistantFile(ctx context.Context, machine, name string) (bool, bool, error) {
	root, err := a.assistantRoot(ctx, machine)
	if err != nil {
		return false, false, err
	}
	absolute := filepath.Join(root, filepath.FromSlash(name))
	var reply struct {
		Stats []struct {
			Path             string `json:"path"`
			Kind             string `json:"kind"`
			MissingConfirmed bool   `json:"missing_confirmed"`
		} `json:"stats"`
	}
	if err := a.base.Call(ctx, machine, "fs.stat", map[string]any{
		"cwd": root, "paths": []string{absolute}, "detail": false,
	}, &reply); err != nil {
		return false, false, err
	}
	if len(reply.Stats) != 1 {
		return false, false, errors.New("target stat returned no unambiguous result")
	}
	stat := reply.Stats[0]
	if stat.Kind == "missing" {
		if !stat.MissingConfirmed {
			return false, false, errors.New("target existence is unknown")
		}
		return false, false, nil
	}
	if stat.Kind == "" || stat.Kind == "denied" || stat.Kind == "unknown" {
		return false, false, errors.New("target existence is unknown")
	}
	return true, stat.Kind == "dir" || stat.Kind == "directory", nil
}

type migrationTransfer interface {
	AgentTransfer(context.Context, devices.AgentTransfer) (devices.AgentTransferResult, error)
}

func (a *migrationAdapter[S]) CopyAssistantFile(ctx context.Context, source, target, name string) error {
	transfer, ok := a.ports.physicalDevices().(migrationTransfer)
	if !ok || transfer == nil {
		return errors.New("direct computer-to-computer transfer is unavailable")
	}
	sourceRoot, err := a.assistantRoot(ctx, source)
	if err != nil {
		return err
	}
	targetRoot, err := a.assistantRoot(ctx, target)
	if err != nil {
		return err
	}
	_, err = transfer.AgentTransfer(ctx, devices.AgentTransfer{
		From: source, To: target,
		Path: filepath.Join(sourceRoot, filepath.FromSlash(name)),
		Dest: filepath.Join(targetRoot, filepath.FromSlash(name)), Overwrite: false,
		CallerMachine: source, Assistant: true, Direction: "send", AssistantMigration: true,
	})
	if err == nil {
		return nil
	}
	var transferErr *devices.AgentTransferError
	if errors.As(err, &transferErr) && strings.Contains(strings.ToLower(transferErr.Code), "exist") {
		return migrate.ErrTargetExists
	}
	return err
}
