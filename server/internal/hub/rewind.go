package hub

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// POST /api/v1/sessions/{mid}/{sid}/rewind (#2436): go back in a Claude session to before one of its messages — the node
// types Claude Code's /rewind into the session's terminal and walks its screens (node/rewind.go). That restores files
// and removes the conversation after the message, so only a full device may ask; an answer-only device (the watch) and
// the tokens an extension holds are refused here and by the lists of what they may call. The body is read field by
// field: only the named fields reach the node, so a request cannot make it press anything else.
//
//	{"prompt": "<the message>", "occurrence": 1, "prompts_after": 0, "restore": "conversation"|"code_and_conversation",
//	 "checkpoint_turn": 3}
//
// occurrence counts the messages with this exact text from the end (1 = the last one), prompts_after the user's
// messages that came after it (optional). checkpoint_turn (with restore code_and_conversation) chooses the atomic
// checkpoint path (Labs: workspace_checkpoint_rewind): the turn's checkpoint is proved to exist first, the
// conversation is rewound, and only then is the working tree restored (and a pre-restore ref written), so a
// conversation rewind that fails leaves every file as it was. Answers {"prompt", "restore", "code_restored",
// "input_cleared"}, plus "restored_files", "backup_ref" and "checkpoint_turn" on the checkpoint path; the node's
// refusals (dialog_open, input_draft, rewind_busy, rewind_unsupported, rewind_nothing, rewind_mismatch, rewind_failed,
// checkpoint_not_found) are 409 with their code and a message to show.

const (
	rewindMaxPrompt = 256 << 10
	rewindMaxCount  = 100000
	// The node gives up after 90 s (node/rewind.go); the hub waits a little longer to hear why.
	rewindTimeout = 100 * time.Second
	// Listing checkpoints is a read of hidden refs; restoring waits for the snapshot it writes first.
	checkpointListTimeout    = 15 * time.Second
	checkpointRestoreTimeout = 3 * time.Minute
)

type rewindRequest struct {
	Prompt          string             `json:"prompt"`
	Occurrence      int                `json:"occurrence"`
	PromptsAfter    *int               `json:"prompts_after"`
	Restore         string             `json:"restore"`
	TargetItemID    proto.ItemID       `json:"target_item_id"`
	ExpectedHistory string             `json:"expected_history"`
	Reason          proto.RewindReason `json:"reason"`
	// CheckpointTurn is the turn whose captured working tree goes back with the conversation (the atomic
	// checkpoint path); 0 is the node's own code rewind, as before.
	CheckpointTurn int64 `json:"checkpoint_turn"`
}

func (h *Hub) rewindSession(w http.ResponseWriter, r *http.Request, m *Machine) {
	if principalOf(r.Context()).Role != roleFull {
		writeErr(w, http.StatusForbidden, errors.New("rewinding a session needs a full device"))
		return
	}
	sid := r.PathValue("sid")
	if paneAddress(sid) {
		writeErr(w, http.StatusBadRequest, errors.New("a terminal opened by pane is not a session"))
		return
	}
	var body rewindRequest
	if err := decodeJSONBody(w, r, &body, rewindMaxPrompt+8<<10); err != nil {
		writeBodyErr(w, err, errors.New("bad request body"))
		return
	}
	hasTargetID := strings.TrimSpace(string(body.TargetItemID)) != ""
	switch {
	case !hasTargetID && (strings.TrimSpace(body.Prompt) == "" || len(body.Prompt) > rewindMaxPrompt):
		writeErr(w, http.StatusBadRequest, errors.New("prompt or target_item_id is required"))
		return
	case len(body.Prompt) > rewindMaxPrompt:
		writeErr(w, http.StatusBadRequest, errors.New("prompt is too long"))
		return
	case hasTargetID && len(body.TargetItemID) > 512:
		writeErr(w, http.StatusBadRequest, errors.New("target_item_id is too long"))
		return
	case !hasTargetID && (body.Occurrence < 1 || body.Occurrence > rewindMaxCount):
		writeErr(w, http.StatusBadRequest, errors.New("occurrence is required"))
		return
	case body.Occurrence < 0 || body.Occurrence > rewindMaxCount:
		writeErr(w, http.StatusBadRequest, errors.New("occurrence is out of range"))
		return
	case body.PromptsAfter != nil && (*body.PromptsAfter < 0 || *body.PromptsAfter > rewindMaxCount):
		writeErr(w, http.StatusBadRequest, errors.New("prompts_after is out of range"))
		return
	case body.Restore != "conversation" && body.Restore != "code_and_conversation":
		writeErr(w, http.StatusBadRequest, errors.New("restore is conversation or code_and_conversation"))
		return
	case !body.Reason.Valid():
		writeErr(w, http.StatusBadRequest, errors.New("reason must be rewind or edit"))
		return
	case len(body.ExpectedHistory) > 512:
		writeErr(w, http.StatusBadRequest, errors.New("expected_history is too long"))
		return
	case body.CheckpointTurn < 0 || body.CheckpointTurn > rewindMaxCount:
		writeErr(w, http.StatusBadRequest, errors.New("checkpoint_turn is out of range"))
		return
	case body.CheckpointTurn > 0 && body.Restore != "code_and_conversation":
		writeErr(w, http.StatusBadRequest, errors.New("checkpoint_turn goes with code_and_conversation"))
		return
	}
	if body.CheckpointTurn > 0 {
		h.rewindToCheckpoint(w, r, m, sid, body.Restore, body.CheckpointTurn, body)
		return
	}
	params := map[string]any{"session_id": sid, "restore": body.Restore}
	if body.Prompt != "" {
		params["prompt"] = body.Prompt
	}
	if body.Occurrence > 0 {
		params["occurrence"] = body.Occurrence
	}
	if body.PromptsAfter != nil {
		params["prompts_after"] = *body.PromptsAfter
	}
	if hasTargetID {
		params["target_item_id"] = strings.TrimSpace(string(body.TargetItemID))
	}
	if body.ExpectedHistory != "" {
		params["expected_history"] = body.ExpectedHistory
	}
	if body.Reason != "" {
		params["reason"] = string(body.Reason)
	}
	out, ok := h.callNode(w, r, m, assistantwire.DeviceSessionRewind, params, rewindTimeout, "hub-rewind.outdated", nil)
	if !ok {
		return
	}
	if len(out) == 0 {
		out = json.RawMessage(`{}`)
	}
	writeRawJSON(w, out)
}

// rewindToCheckpoint is the atomic code-and-conversation rewind behind the workspace_checkpoint_rewind Labs switch:
// the checkpoint is proved to exist before anything moves, the conversation is rewound first, and the working tree is
// restored only once that succeeded. A failed or unsupported conversation rewind therefore touches no file.
func (h *Hub) rewindToCheckpoint(w http.ResponseWriter, r *http.Request, m *Machine, sid, restore string, turn int64, body rewindRequest) {
	// 1. The target exists, before the conversation or a single file moves.
	listOut, ok := h.callNode(w, r, m, assistantwire.DeviceCheckpointList, map[string]any{"session_id": sid}, checkpointListTimeout, "hub-rewind.checkpoints_outdated", nil)
	if !ok {
		return
	}
	var list assistantwire.CheckpointsResponse
	if err := json.Unmarshal(listOut, &list); err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	found := false
	for _, cp := range list.Checkpoints {
		if cp.Turn == turn {
			found = true
			break
		}
	}
	if !found {
		writeErrCode(w, http.StatusConflict, "checkpoint_not_found", errors.New("no checkpoint was captured for that turn"))
		return
	}

	// 2. The conversation. Its refusals reach the app as they always have; nothing on disk has changed yet.
	conv := map[string]any{"session_id": sid, "restore": "conversation"}
	if body.Prompt != "" {
		conv["prompt"] = body.Prompt
	}
	if body.Occurrence > 0 {
		conv["occurrence"] = body.Occurrence
	}
	if body.PromptsAfter != nil {
		conv["prompts_after"] = *body.PromptsAfter
	}
	if tid := strings.TrimSpace(string(body.TargetItemID)); tid != "" {
		conv["target_item_id"] = tid
	}
	if body.ExpectedHistory != "" {
		conv["expected_history"] = body.ExpectedHistory
	}
	if body.Reason != "" {
		conv["reason"] = string(body.Reason)
	}
	convOut, ok := h.callNode(w, r, m, assistantwire.DeviceSessionRewind, conv, rewindTimeout, "hub-rewind.outdated", nil)
	if !ok {
		return
	}

	// 3. The files, with the pre-restore snapshot written on the node first.
	restoreOut, ok := h.callNode(w, r, m, assistantwire.DeviceCheckpointRestore,
		map[string]any{"session_id": sid, "turn": turn}, checkpointRestoreTimeout, "hub-rewind.checkpoints_outdated", nil,
		func(err error) bool {
			// The conversation is already rewound; say that clearly rather than implying nothing happened.
			writeErrCode(w, http.StatusConflict, "checkpoint_restore_failed",
				errors.New("the conversation was rewound, but the working tree could not be restored: "+err.Error()))
			return true
		})
	if !ok {
		return
	}
	var res struct {
		Turn       int64    `json:"turn"`
		Hash       string   `json:"hash"`
		BackupRef  string   `json:"backup_ref"`
		BackupHash string   `json:"backup_hash"`
		Restored   int      `json:"restored"`
		Removed    int      `json:"removed"`
		Files      []string `json:"files"`
	}
	if err := json.Unmarshal(restoreOut, &res); err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	out := map[string]any{"restore": restore, "checkpoint_turn": res.Turn, "checkpoint_hash": res.Hash,
		"backup_ref": res.BackupRef, "backup_hash": res.BackupHash,
		"restored_count": res.Restored, "removed_count": res.Removed, "restored_files": res.Files,
		"restored": res.Restored + res.Removed, "code_restored": res.Restored+res.Removed > 0,
		"conversation_rewound": true}
	if len(convOut) > 0 {
		var convMap map[string]any
		if json.Unmarshal(convOut, &convMap) == nil {
			for k, v := range convMap {
				if _, mine := out[k]; !mine {
					out[k] = v
				}
			}
		}
	}
	writeJSON(w, out)
}
