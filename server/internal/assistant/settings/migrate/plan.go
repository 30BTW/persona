package migrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	maxConversationSelection = 2000
	maxFileCount             = 1000
	maxDirectoryCount        = 100
	maxFileDepth             = 24
	maxSingleFileBytes       = 128 << 20
	maxTotalFileBytes        = 1 << 30
)

type inventoryError struct {
	code string
}

func (e *inventoryError) Error() string { return e.code }

func (s *Service) buildPlan(ctx context.Context, req assistantwire.AssistantMigrationCreateRequest,
	snapshots *planSnapshots) (assistantwire.AssistantMigrationPlan, error) {
	moveTwin := true
	if req.MoveInboxTwin != nil {
		moveTwin = *req.MoveInboxTwin
	}
	plan := assistantwire.AssistantMigrationPlan{
		Target: assistantwire.AssistantMigrationTarget{
			MachineID: req.TargetMachineID, Online: false, LauncherState: "unknown", MappingState: "unknown",
		},
		DefaultMachine: assistantwire.AssistantMigrationItem{
			ID: "default", Kind: assistantwire.AssistantMigrationDefaultMachine, Required: true, Selected: true,
			Status: assistantwire.AssistantMigrationUnknown,
		},
		Conversations: []assistantwire.AssistantMigrationItem{}, Tasks: []assistantwire.AssistantMigrationItem{},
		Files: []assistantwire.AssistantMigrationItem{}, Spaces: []assistantwire.AssistantMigrationItem{},
		Blockers: []string{}, Notices: []string{}, Counts: []assistantwire.AssistantMigrationCount{},
		IncludeFiles: req.IncludeFiles, IncludeOtherConversations: req.IncludeOtherConversations,
		MoveInboxTwin: moveTwin, FilesPreservedOnUndo: true,
	}
	if s.ports == nil {
		plan.Blockers = append(plan.Blockers, "assistant_ports_unavailable")
		return finalizePlan(plan, snapshots), nil
	}
	source, rawDefault, err := s.ports.DefaultMachine(ctx)
	if err != nil {
		return plan, fmt.Errorf("read assistant default machine: %w", err)
	}
	snapshots.DefaultRaw = rawDefault
	plan.SourceMachineID = assistantwire.AssistantMigrationMachineID(source)
	if source == "" {
		plan.Blockers = append(plan.Blockers, "source_machine_unknown")
	}
	if source == string(req.TargetMachineID) && source != "" {
		plan.Blockers = append(plan.Blockers, "already_on_target")
	}
	target, err := s.ports.InspectTarget(ctx, string(req.TargetMachineID))
	if err != nil {
		plan.Target.ReasonCode = "target_unknown"
		plan.Blockers = append(plan.Blockers, "target_unknown")
	} else {
		plan.Target = target
		snapshots.Launcher = target.LauncherName
		plan.Target.MachineID = req.TargetMachineID
		if !target.Online {
			plan.Blockers = append(plan.Blockers, "target_offline")
		}
		switch target.LauncherState {
		case "available":
		case "unavailable", "unsupported":
			plan.Blockers = append(plan.Blockers, "target_launcher_unavailable")
		default:
			plan.Blockers = append(plan.Blockers, "target_launcher_unknown")
		}
		switch target.MappingState {
		case "exact", "mapped", "not_required":
			if target.MappingState == "mapped" {
				plan.Notices = append(plan.Notices, "launcher_mapping_review")
			}
		case "unsupported":
			plan.Blockers = append(plan.Blockers, "target_launcher_mapping_unsupported")
		default:
			plan.Blockers = append(plan.Blockers, "target_launcher_mapping_unknown")
		}
	}

	selectionSpecified := req.ConversationIDs != nil
	var selected []string
	if selectionSpecified {
		selected, err = normalizedSelection(*req.ConversationIDs)
		if err != nil {
			return plan, err
		}
	}
	conversations, err := s.ports.InspectConversations(ctx, source, string(req.TargetMachineID),
		plan.Target.LauncherName, req.IncludeOtherConversations, selected, selectionSpecified)
	if err != nil {
		plan.Blockers = append(plan.Blockers, "conversations_unknown")
	} else {
		for i := range conversations {
			conversations[i].Kind = assistantwire.AssistantMigrationConversation
			if !selectableStatus(conversations[i].Status) {
				conversations[i].Selected = false
			}
			if conversations[i].Required && !selectableStatus(conversations[i].Status) {
				plan.Blockers = append(plan.Blockers, "required_conversation_unavailable")
			}
			if conversations[i].Status == assistantwire.AssistantMigrationBusy {
				conversations[i].Retryable = true
			}
		}
		plan.Conversations = conversations
	}
	selectedConversationIDs := make([]string, 0, len(plan.Conversations))
	for _, item := range plan.Conversations {
		if item.Selected && selectableStatus(item.Status) {
			selectedConversationIDs = append(selectedConversationIDs, string(item.ID))
		}
	}
	tasks, err := s.ports.InspectTasks(ctx, source, selectedConversationIDs)
	if err != nil {
		plan.Blockers = append(plan.Blockers, "tasks_unknown")
	} else {
		for i := range tasks {
			tasks[i].Kind = assistantwire.AssistantMigrationTask
			tasks[i].Selected = tasks[i].Selected && tasks[i].Status == assistantwire.AssistantMigrationReady
			if !tasks[i].Selected {
				tasks[i].Status = normalizeSkipped(tasks[i].Status)
				continue
			}
			before, captureErr := s.ports.CaptureTask(ctx, string(tasks[i].ID))
			if captureErr != nil || len(before) == 0 {
				tasks[i].Selected = false
				tasks[i].Status = assistantwire.AssistantMigrationUnknown
				tasks[i].ReasonCode = "task_snapshot_unknown"
				plan.Blockers = append(plan.Blockers, "task_snapshot_unknown")
				continue
			}
			snapshots.Tasks[string(tasks[i].ID)] = before
		}
		plan.Tasks = tasks
	}
	twin, err := s.ports.InspectInboxTwin(ctx, source)
	if err != nil {
		plan.InboxTwin = assistantwire.AssistantMigrationItem{
			ID: "inbox_twin", Kind: assistantwire.AssistantMigrationInboxTwin,
			Status: assistantwire.AssistantMigrationUnknown, ReasonCode: "inbox_twin_unknown",
		}
		plan.Blockers = append(plan.Blockers, "inbox_twin_unknown")
	} else {
		twin.Kind = assistantwire.AssistantMigrationInboxTwin
		if !moveTwin {
			twin.Selected = false
			if twin.Status == assistantwire.AssistantMigrationReady {
				twin.Status = assistantwire.AssistantMigrationSkipped
				twin.ReasonCode = "opt_out"
			}
		} else if twin.Status == assistantwire.AssistantMigrationReady {
			twin.Selected = true
		} else {
			twin.Selected = false
		}
		if twin.Selected {
			before, captureErr := s.ports.CaptureInboxTwin(ctx)
			if captureErr != nil || len(before) == 0 {
				twin.Selected = false
				twin.Status = assistantwire.AssistantMigrationUnknown
				twin.ReasonCode = "inbox_twin_snapshot_unknown"
				plan.Blockers = append(plan.Blockers, "inbox_twin_snapshot_unknown")
			} else {
				snapshots.Twin = before
			}
		}
		plan.InboxTwin = twin
	}
	if req.IncludeFiles {
		files, err := s.inventoryFiles(ctx, source, string(req.TargetMachineID))
		if err != nil {
			var ie *inventoryError
			code := "files_inventory_unknown"
			if errors.As(err, &ie) {
				code = ie.code
			}
			plan.Blockers = append(plan.Blockers, code)
		} else {
			plan.Files = files
		}
	} else {
		plan.Notices = append(plan.Notices, "files_opt_out")
	}
	spaces, err := s.ports.InspectSpaces(ctx, source, string(req.TargetMachineID))
	if err != nil {
		plan.Spaces = []assistantwire.AssistantMigrationItem{{
			ID: "spaces", Kind: assistantwire.AssistantMigrationSpace,
			Status: assistantwire.AssistantMigrationUnknown, ReasonCode: "spaces_unknown",
		}}
	} else {
		for i := range spaces {
			spaces[i].Kind = assistantwire.AssistantMigrationSpace
			spaces[i].Selected = false
		}
		if spaces == nil {
			plan.Spaces = []assistantwire.AssistantMigrationItem{}
		} else {
			plan.Spaces = spaces
		}
	}
	plan.Notices = append(plan.Notices, "independent_spaces_review", "copied_files_remain_on_undo")
	if len(plan.Blockers) == 0 {
		plan.DefaultMachine.Status = assistantwire.AssistantMigrationReady
	} else {
		plan.DefaultMachine.Status = assistantwire.AssistantMigrationBlocked
		plan.DefaultMachine.ReasonCode = "preflight_blocked"
	}
	return finalizePlan(plan, snapshots), nil
}

func normalizedSelection(ids []assistantwire.AssistantMigrationItemID) ([]string, error) {
	if len(ids) > maxConversationSelection {
		return nil, fmt.Errorf("%w: too many conversations", ErrInvalidRequest)
	}
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if !validIdentifier(string(id), 256) {
			return nil, fmt.Errorf("%w: conversation id", ErrInvalidRequest)
		}
		if !seen[string(id)] {
			seen[string(id)] = true
			out = append(out, string(id))
		}
	}
	sort.Strings(out)
	return out, nil
}

func selectableStatus(status assistantwire.AssistantMigrationItemStatus) bool {
	return status == assistantwire.AssistantMigrationReady || status == assistantwire.AssistantMigrationBusy
}

func normalizeSkipped(status assistantwire.AssistantMigrationItemStatus) assistantwire.AssistantMigrationItemStatus {
	switch status {
	case assistantwire.AssistantMigrationBlocked, assistantwire.AssistantMigrationUnsupported,
		assistantwire.AssistantMigrationUnknown, assistantwire.AssistantMigrationSkipped:
		return status
	default:
		return assistantwire.AssistantMigrationSkipped
	}
}

func finalizePlan(plan assistantwire.AssistantMigrationPlan, snapshots *planSnapshots) assistantwire.AssistantMigrationPlan {
	if plan.Conversations == nil {
		plan.Conversations = []assistantwire.AssistantMigrationItem{}
	}
	if plan.Tasks == nil {
		plan.Tasks = []assistantwire.AssistantMigrationItem{}
	}
	if plan.Files == nil {
		plan.Files = []assistantwire.AssistantMigrationItem{}
	}
	if plan.Spaces == nil {
		plan.Spaces = []assistantwire.AssistantMigrationItem{}
	}
	if plan.Blockers == nil {
		plan.Blockers = []string{}
	}
	if plan.Notices == nil {
		plan.Notices = []string{}
	}
	plan.Blockers = sortedUnique(plan.Blockers)
	plan.Notices = sortedUnique(plan.Notices)
	sortItems(plan.Conversations)
	sortItems(plan.Tasks)
	sortItems(plan.Files)
	sortItems(plan.Spaces)
	plan.Counts = plan.Counts[:0]
	counts := make(map[string]int)
	add := func(items []assistantwire.AssistantMigrationItem) {
		for _, item := range items {
			counts[string(item.Kind)+"\x00"+string(item.Status)]++
		}
	}
	add([]assistantwire.AssistantMigrationItem{plan.DefaultMachine, plan.InboxTwin})
	add(plan.Conversations)
	add(plan.Tasks)
	add(plan.Files)
	add(plan.Spaces)
	for key, count := range counts {
		kind, status, _ := strings.Cut(key, "\x00")
		plan.Counts = append(plan.Counts, assistantwire.AssistantMigrationCount{
			Kind:   assistantwire.AssistantMigrationItemKind(kind),
			Status: assistantwire.AssistantMigrationItemStatus(status), Count: count,
		})
	}
	sort.Slice(plan.Counts, func(i, j int) bool {
		if plan.Counts[i].Kind != plan.Counts[j].Kind {
			return plan.Counts[i].Kind < plan.Counts[j].Kind
		}
		return plan.Counts[i].Status < plan.Counts[j].Status
	})
	plan.CanExecute = len(plan.Blockers) == 0
	snapshotRaw, _ := json.Marshal(snapshots)
	snapshotSum := sha256.Sum256(snapshotRaw)
	plan.SnapshotDigest = hex.EncodeToString(snapshotSum[:])
	digestPlan := plan
	digestPlan.PlanDigest = ""
	raw, _ := json.Marshal(digestPlan)
	sum := sha256.Sum256(raw)
	plan.PlanDigest = hex.EncodeToString(sum[:])
	return plan
}

func sortItems(items []assistantwire.AssistantMigrationItem) {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Required != items[j].Required {
			return items[i].Required
		}
		return items[i].ID < items[j].ID
	})
}

func sortedUnique(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	sort.Strings(out)
	return out
}

func (s *Service) inventoryFiles(ctx context.Context, source, target string) (
	[]assistantwire.AssistantMigrationItem, error) {
	files := []assistantwire.AssistantMigrationItem{}
	directories := 0
	var bytes int64
	var visit func(directory string, depth int) error
	visit = func(directory string, depth int) error {
		if depth > maxFileDepth {
			return &inventoryError{code: "files_depth_limit"}
		}
		entries, truncated, err := s.ports.ListAssistantFiles(ctx, source, directory)
		if err != nil {
			return &inventoryError{code: "files_inventory_unknown"}
		}
		if truncated {
			return &inventoryError{code: "files_directory_truncated"}
		}
		for _, entry := range entries {
			rel, err := cleanMigrationPath(entry.Path, entry.Directory)
			if err != nil {
				return &inventoryError{code: "files_unsafe_path"}
			}
			if path.Dir(rel) != cleanDirectory(directory) {
				return &inventoryError{code: "files_inventory_not_direct_child"}
			}
			if excludedGeneratedPath(rel, entry.Directory) {
				continue
			}
			if entry.Directory {
				directories++
				if directories > maxDirectoryCount {
					return &inventoryError{code: "files_directory_limit"}
				}
				if err := visit(rel, depth+1); err != nil {
					return err
				}
				continue
			}
			if entry.Bytes < 0 || entry.Bytes > maxSingleFileBytes {
				return &inventoryError{code: "files_size_limit"}
			}
			bytes += entry.Bytes
			if len(files) >= maxFileCount || bytes > maxTotalFileBytes {
				return &inventoryError{code: "files_total_limit"}
			}
			exists, isDirectory, err := s.ports.StatAssistantFile(ctx, target, rel)
			if err != nil {
				return &inventoryError{code: "files_target_unknown"}
			}
			item := entry
			item.ID = assistantwire.AssistantMigrationItemID("file:" + rel)
			item.Kind = assistantwire.AssistantMigrationFile
			item.Path = rel
			item.Directory = false
			item.Selected = false
			if exists {
				item.Status = assistantwire.AssistantMigrationSkippedExist
				item.ReasonCode = "target_exists"
				if isDirectory {
					item.ReasonCode = "target_is_directory"
				}
			} else {
				item.Status = assistantwire.AssistantMigrationReady
				item.Selected = true
			}
			files = append(files, item)
		}
		return nil
	}
	if err := visit("", 0); err != nil {
		return nil, err
	}
	sortItems(files)
	return files, nil
}

func cleanDirectory(value string) string {
	if value == "" {
		return "."
	}
	return value
}

func cleanMigrationPath(value string, directory bool) (string, error) {
	if value == "" || len(value) > 1024 || strings.ContainsAny(value, "\x00\r\n\\") ||
		strings.HasPrefix(value, "/") || path.IsAbs(value) {
		return "", ErrInvalidRequest
	}
	clean := path.Clean(value)
	if clean != value || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", ErrInvalidRequest
	}
	if directory && clean == "." {
		return "", ErrInvalidRequest
	}
	return clean, nil
}

func excludedGeneratedPath(value string, directory bool) bool {
	base := path.Base(value)
	generatedFiles := map[string]bool{
		"CLAUDE.md": true, "AGENTS.md": true,
		".persona-assistant-prepared-claude.md": true,
		".persona-assistant-prepared-agents.md": true,
		".persona-assistant-full.md":            true,
		".persona-assistant-full-agents.md":     true,
		".persona-assistant-instruction-mode":   true,
	}
	if !directory && generatedFiles[base] {
		return true
	}
	for _, dir := range []string{".claude/rules", ".agents/rules"} {
		if path.Dir(value) == dir || strings.HasSuffix(path.Dir(value), "/"+dir) {
			matched, _ := path.Match("persona-assistant-*.md", base)
			if matched {
				return true
			}
		}
	}
	for _, dir := range []string{".claude/skills/persona-ext-guides", ".agents/skills/persona-ext-guides"} {
		if value == dir || strings.HasPrefix(value, dir+"/") ||
			strings.HasSuffix(value, "/"+dir) || strings.Contains(value, "/"+dir+"/") {
			return true
		}
	}
	return false
}
