package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type memorySettingStore struct {
	mu      sync.Mutex
	raw     json.RawMessage
	updates int
	reads   int
}

func (s *memorySettingStore) Setting(_ context.Context, key string, out any) (bool, error) {
	if key != SettingKey {
		return false, errors.New("unexpected setting key")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if len(s.raw) == 0 {
		return false, nil
	}
	return true, json.Unmarshal(s.raw, out)
}

func (s *memorySettingStore) UpdateSetting(_ context.Context, key string,
	edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	if key != SettingKey {
		return nil, errors.New("unexpected setting key")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updates++
	next, err := edit(append(json.RawMessage(nil), s.raw...))
	if err != nil {
		return nil, err
	}
	if next != nil {
		s.raw = append(json.RawMessage(nil), next...)
	}
	return append(json.RawMessage(nil), s.raw...), nil
}

type fakeFault struct {
	err    error
	commit bool
}

type fakePorts struct {
	defaultMachine      string
	rawDefault          string
	targetOnline        bool
	launcher            string
	mapping             string
	convCount           int
	convFault           fakeFault
	queueConversation   bool
	settleOnStatus      bool
	failOnStatus        bool
	partialFailure      bool
	unselectableOther   bool
	convStatus          map[string]assistantwire.AssistantMigrationItemStatus
	batchResults        map[string][]assistantwire.AssistantMigrationItem
	restoreEmptyRefused bool
	unknownReverse      bool
	taskFault           fakeFault
	taskMachine         map[string]string
	taskRevision        map[string]int
	twinMachine         string
	twinFault           fakeFault
	defaultFault        fakeFault
	restoreFault        fakeFault
	fileFault           fakeFault
	directories         map[string][]assistantwire.AssistantMigrationItem
	truncatedDirs       map[string]bool
	targetFiles         map[string]bool
	targetDirs          map[string]bool
	noSpaces            bool
	copied              []string
	nativeBatches       []string
	restores            [][]string
	calls               map[string]int
}

func newFakePorts() *fakePorts {
	return &fakePorts{
		defaultMachine: "source", targetOnline: true, launcher: "available", mapping: "exact",
		convCount: 1, taskMachine: map[string]string{"task-1": "source"},
		taskRevision: map[string]int{"task-1": 1}, twinMachine: "source",
		convStatus:   map[string]assistantwire.AssistantMigrationItemStatus{},
		batchResults: map[string][]assistantwire.AssistantMigrationItem{},
		directories:  map[string][]assistantwire.AssistantMigrationItem{},
		targetFiles:  map[string]bool{}, targetDirs: map[string]bool{}, calls: map[string]int{},
	}
}

func (f *fakePorts) DefaultMachine(context.Context) (string, string, error) {
	raw := f.rawDefault
	if raw == "" {
		raw = f.defaultMachine
	}
	return f.defaultMachine, raw, nil
}

func (f *fakePorts) CompareSwapDefaultMachine(_ context.Context, expected, target string) error {
	f.calls["default"]++
	if f.defaultFault.err != nil {
		if f.defaultFault.commit {
			f.defaultMachine = target
		}
		return f.defaultFault.err
	}
	if f.defaultMachine == target {
		return nil
	}
	if f.defaultMachine != expected {
		return ErrConflict
	}
	f.defaultMachine = target
	return nil
}

func (f *fakePorts) InspectTarget(_ context.Context, machine string) (
	assistantwire.AssistantMigrationTarget, error) {
	return assistantwire.AssistantMigrationTarget{
		MachineID: assistantwire.AssistantMigrationMachineID(machine), Online: f.targetOnline,
		LauncherState: f.launcher, MappingState: f.mapping,
	}, nil
}

func (f *fakePorts) InspectSpaces(context.Context, string, string) (
	[]assistantwire.AssistantMigrationItem, error) {
	if f.noSpaces {
		return nil, nil
	}
	return []assistantwire.AssistantMigrationItem{{
		ID: "space-1", Kind: assistantwire.AssistantMigrationSpace,
		Status: assistantwire.AssistantMigrationUnsupported, ReasonCode: "separate_review",
	}}, nil
}

func (f *fakePorts) InspectConversations(_ context.Context, source, _ string, _ string, includeOther bool,
	selected []string, selectionSpecified bool) ([]assistantwire.AssistantMigrationItem, error) {
	items := make([]assistantwire.AssistantMigrationItem, 0, f.convCount+1)
	for i := 0; i < f.convCount; i++ {
		id := fmt.Sprintf("conv-%d", i)
		required := i == 0
		isSelected := required
		if selectionSpecified {
			isSelected = containsString(selected, id)
		}
		items = append(items, assistantwire.AssistantMigrationItem{
			ID: assistantwire.AssistantMigrationItemID(id), Kind: assistantwire.AssistantMigrationConversation,
			Status: assistantwire.AssistantMigrationReady, Selected: isSelected, Required: required,
		})
	}
	if includeOther {
		id := "conv-other"
		isSelected := !selectionSpecified || containsString(selected, id)
		items = append(items, assistantwire.AssistantMigrationItem{
			ID: assistantwire.AssistantMigrationItemID(id), Kind: assistantwire.AssistantMigrationConversation,
			Status: assistantwire.AssistantMigrationReady, Selected: isSelected,
		})
	}
	if includeOther && f.unselectableOther {
		items = append(items, assistantwire.AssistantMigrationItem{
			ID: "conv-blocked", Kind: assistantwire.AssistantMigrationConversation,
			Status: assistantwire.AssistantMigrationBlocked, Selected: false, ReasonCode: "busy",
		})
	}
	return items, nil
}

func (f *fakePorts) StartConversations(_ context.Context, _, _ string, _ string, ids []string) (
	[]string, []assistantwire.AssistantMigrationItem, error) {
	f.calls["conversation-start"]++
	nativeID := fmt.Sprintf("native-%d", f.calls["conversation-start"])
	f.nativeBatches = append(f.nativeBatches, nativeID)
	f.convStatus[nativeID] = assistantwire.AssistantMigrationSucceeded
	if f.queueConversation {
		f.convStatus[nativeID] = assistantwire.AssistantMigrationRunning
	}
	results := make([]assistantwire.AssistantMigrationItem, 0, len(ids))
	for _, id := range ids {
		status := assistantwire.AssistantMigrationSucceeded
		if f.queueConversation {
			status = assistantwire.AssistantMigrationRunning
		}
		if f.partialFailure && id == ids[len(ids)-1] {
			status = assistantwire.AssistantMigrationFailed
		}
		if f.convFault.err != nil && !f.convFault.commit {
			return nil, nil, f.convFault.err
		}
		if f.calls["conversation-start"] == 1 && id == ids[len(ids)-1] &&
			errors.Is(f.convFault.err, errFakePartial) {
			status = assistantwire.AssistantMigrationBusy
		}
		results = append(results, assistantwire.AssistantMigrationItem{
			ID: assistantwire.AssistantMigrationItemID(id), Status: status,
			OperationID: assistantwire.AssistantMigrationOperationID("operation-" + id), BatchID: assistantwire.AssistantMigrationBatchID(nativeID),
		})
	}
	if f.convFault.err != nil {
		if f.convFault.commit {
			f.batchResults[nativeID] = results
			return []string{nativeID}, results, f.convFault.err
		}
		return nil, results, f.convFault.err
	}
	f.batchResults[nativeID] = results
	return []string{nativeID}, results, nil
}

var errFakePartial = errors.New("partial busy")

func (f *fakePorts) RestoreConversations(_ context.Context, _ string, ids []string) (
	[]string, []assistantwire.AssistantMigrationItem, error) {
	f.calls["conversation-restore"]++
	f.restores = append(f.restores, append([]string(nil), ids...))
	if f.restoreFault.err != nil {
		return nil, nil, f.restoreFault.err
	}
	if f.restoreEmptyRefused {
		results := make([]assistantwire.AssistantMigrationItem, 0)
		for _, id := range ids {
			for _, item := range f.batchResults[id] {
				item.Status = assistantwire.AssistantMigrationFailed
				results = append(results, item)
			}
		}
		return nil, results, nil
	}
	reverseID := "reverse-" + fmt.Sprintf("%d", f.calls["conversation-restore"])
	results := make([]assistantwire.AssistantMigrationItem, 0)
	for _, id := range ids {
		for _, item := range f.batchResults[id] {
			if item.Status == assistantwire.AssistantMigrationSucceeded {
				item.Status = assistantwire.AssistantMigrationUndone
			}
			item.BatchID = assistantwire.AssistantMigrationBatchID(reverseID)
			results = append(results, item)
		}
	}
	f.batchResults[reverseID] = results
	return []string{reverseID}, results, nil
}

func (f *fakePorts) ConversationStatus(_ context.Context, id string) (
	assistantwire.AssistantMigrationItemStatus, string, []assistantwire.AssistantMigrationItem, error) {
	f.calls["conversation-status"]++
	if f.unknownReverse && len(id) >= 8 && id[:8] == "reverse-" {
		return assistantwire.AssistantMigrationUnknown, "unknown", nil, nil
	}
	status, ok := f.convStatus[id]
	if ok && status == assistantwire.AssistantMigrationRunning && f.settleOnStatus {
		next := assistantwire.AssistantMigrationSucceeded
		if f.failOnStatus {
			next = assistantwire.AssistantMigrationFailed
		}
		f.convStatus[id] = next
		for i := range f.batchResults[id] {
			f.batchResults[id][i].Status = next
		}
	}
	if !ok {
		if len(f.batchResults[id]) > 0 {
			return assistantwire.AssistantMigrationSucceeded, "", f.batchResults[id], nil
		}
		return assistantwire.AssistantMigrationUnknown, "unknown", nil, nil
	}
	return status, "", f.batchResults[id], nil
}

func (f *fakePorts) InspectTasks(_ context.Context, source string, _ []string) (
	[]assistantwire.AssistantMigrationItem, error) {
	return []assistantwire.AssistantMigrationItem{
		{ID: "task-1", Kind: assistantwire.AssistantMigrationTask, Status: assistantwire.AssistantMigrationReady,
			Selected: f.taskMachine["task-1"] == source, Title: "Daily review"},
		{ID: "task-own-chat", Kind: assistantwire.AssistantMigrationTask,
			Status: assistantwire.AssistantMigrationBlocked, ReasonCode: "own_chat_required"},
	}, nil
}

func (f *fakePorts) CaptureTask(_ context.Context, id string) (json.RawMessage, error) {
	raw, _ := json.Marshal(map[string]any{"machine": f.taskMachine[id], "revision": f.taskRevision[id]})
	return raw, nil
}

func (f *fakePorts) RebindTask(_ context.Context, id, target string, before json.RawMessage) (
	json.RawMessage, error) {
	f.calls["task"]++
	if f.taskFault.err != nil {
		if f.taskFault.commit {
			f.taskMachine[id] = target
			f.taskRevision[id]++
		}
		return nil, f.taskFault.err
	}
	var snapshot struct {
		Machine  string `json:"machine"`
		Revision int    `json:"revision"`
	}
	if err := json.Unmarshal(before, &snapshot); err != nil {
		return nil, err
	}
	if f.taskMachine[id] == target {
		after, _ := json.Marshal(map[string]any{"machine": target, "revision": f.taskRevision[id]})
		return after, nil
	}
	if f.taskMachine[id] != snapshot.Machine || f.taskRevision[id] != snapshot.Revision {
		return nil, ErrConflict
	}
	f.taskMachine[id] = target
	f.taskRevision[id]++
	after, _ := json.Marshal(map[string]any{"machine": target, "revision": f.taskRevision[id]})
	return after, nil
}

func (f *fakePorts) RestoreTask(_ context.Context, id string, before, _ json.RawMessage) error {
	f.calls["task-restore"]++
	if f.restoreFault.err != nil {
		return f.restoreFault.err
	}
	var snapshot struct {
		Machine  string `json:"machine"`
		Revision int    `json:"revision"`
	}
	if err := json.Unmarshal(before, &snapshot); err != nil {
		return err
	}
	if f.taskMachine[id] == snapshot.Machine {
		return nil
	}
	if f.taskMachine[id] != "target" {
		return ErrConflict
	}
	f.taskMachine[id] = snapshot.Machine
	f.taskRevision[id] = snapshot.Revision
	return nil
}

func (f *fakePorts) InspectInboxTwin(context.Context, string) (assistantwire.AssistantMigrationItem, error) {
	status := assistantwire.AssistantMigrationReady
	if f.twinMachine != "source" {
		status = assistantwire.AssistantMigrationSkipped
	}
	return assistantwire.AssistantMigrationItem{
		ID: "inbox_twin", Kind: assistantwire.AssistantMigrationInboxTwin, Status: status,
		Selected: status == assistantwire.AssistantMigrationReady,
	}, nil
}

func (f *fakePorts) CaptureInboxTwin(context.Context) (json.RawMessage, error) {
	return json.Marshal(map[string]string{"machine": f.twinMachine})
}

func (f *fakePorts) RebindInboxTwin(_ context.Context, target string, _ json.RawMessage) (
	json.RawMessage, error) {
	f.calls["twin"]++
	if f.twinFault.err != nil {
		if f.twinFault.commit {
			f.twinMachine = target
		}
		return nil, f.twinFault.err
	}
	f.twinMachine = target
	return json.Marshal(map[string]string{"machine": target})
}

func (f *fakePorts) RestoreInboxTwin(_ context.Context, before, _ json.RawMessage) error {
	f.calls["twin-restore"]++
	if f.restoreFault.err != nil {
		return f.restoreFault.err
	}
	var snapshot map[string]string
	if err := json.Unmarshal(before, &snapshot); err != nil {
		return err
	}
	if f.twinMachine != "target" && f.twinMachine != snapshot["machine"] {
		return ErrConflict
	}
	f.twinMachine = snapshot["machine"]
	return nil
}

func (f *fakePorts) ListAssistantFiles(_ context.Context, machine, directory string) (
	[]assistantwire.AssistantMigrationItem, bool, error) {
	f.calls["list:"+machine+":"+directory]++
	return f.directories[directory], f.truncatedDirs[directory], nil
}

func (f *fakePorts) StatAssistantFile(_ context.Context, machine, name string) (bool, bool, error) {
	f.calls["stat:"+machine]++
	return f.targetFiles[name], f.targetDirs[name], nil
}

func (f *fakePorts) CopyAssistantFile(_ context.Context, _, _, name string) error {
	f.calls["copy"]++
	if f.fileFault.err != nil {
		if f.fileFault.commit {
			f.targetFiles[name] = true
			f.copied = append(f.copied, name)
		}
		return f.fileFault.err
	}
	if f.targetFiles[name] {
		return ErrTargetExists
	}
	f.targetFiles[name] = true
	f.copied = append(f.copied, name)
	return nil
}

func (f *fakePorts) seedDefaultFiles() {
	f.directories[""] = []assistantwire.AssistantMigrationItem{
		{Path: "notes.md", Bytes: 12},
		{Path: "CLAUDE.md", Bytes: 100},
		{Path: "AGENTS.md", Bytes: 100},
		{Path: ".persona-assistant-full.md", Bytes: 100},
		{Path: ".claude", Directory: true},
		{Path: ".agents", Directory: true},
	}
	f.directories[".claude"] = []assistantwire.AssistantMigrationItem{
		{Path: ".claude/rules", Directory: true},
		{Path: ".claude/skills", Directory: true},
		{Path: ".claude/settings.json", Bytes: 20},
	}
	f.directories[".claude/rules"] = []assistantwire.AssistantMigrationItem{
		{Path: ".claude/rules/persona-assistant-generated.md", Bytes: 20},
		{Path: ".claude/rules/personal.md", Bytes: 20},
	}
	f.directories[".claude/skills"] = []assistantwire.AssistantMigrationItem{
		{Path: ".claude/skills/persona-ext-guides", Directory: true},
		{Path: ".claude/skills/custom", Directory: true},
	}
	f.directories[".claude/skills/persona-ext-guides"] = []assistantwire.AssistantMigrationItem{
		{Path: ".claude/skills/persona-ext-guides/generated.md", Bytes: 20},
	}
	f.directories[".claude/skills/custom"] = []assistantwire.AssistantMigrationItem{
		{Path: ".claude/skills/custom/SKILL.md", Bytes: 20},
	}
	f.directories[".agents"] = []assistantwire.AssistantMigrationItem{
		{Path: ".agents/rules", Directory: true},
	}
	f.directories[".agents/rules"] = []assistantwire.AssistantMigrationItem{
		{Path: ".agents/rules/persona-assistant-generated.md", Bytes: 20},
		{Path: ".agents/rules/personal.md", Bytes: 20},
	}
}
