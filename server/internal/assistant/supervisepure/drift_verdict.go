package supervisepure

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	driftCheckMaxResponseBytes  = 16 * 1024
	driftOutputNoteMaxRunes     = 160
	driftOutputGuidanceMaxRunes = 200
	driftGoalAligned            = "aligned"
	driftGoalMinorDrift         = "minor_drift"
	driftGoalOffTrack           = "off_track"
	driftActionContinue         = "continue"
	driftActionPivot            = "pivot"
	driftActionConverge         = "converge"
	driftActionEscalate         = "escalate"
)

// DriftCheckVerdict is a parsed, strictly validated drift check reply.
type DriftCheckVerdict struct {
	goalDrift   string
	goalNote    string
	failureLoop bool
	loopNote    string
	action      string
	guidance    string
}

func (v DriftCheckVerdict) GoalDrift() string { return v.goalDrift }
func (v DriftCheckVerdict) GoalNote() string  { return v.goalNote }
func (v DriftCheckVerdict) FailureLoop() bool { return v.failureLoop }
func (v DriftCheckVerdict) LoopNote() string  { return v.loopNote }
func (v DriftCheckVerdict) Action() string    { return v.action }
func (v DriftCheckVerdict) Guidance() string  { return v.guidance }

func validDriftGoal(g string) bool {
	return g == driftGoalAligned || g == driftGoalMinorDrift || g == driftGoalOffTrack
}

func validDriftAction(a string) bool {
	return a == driftActionContinue || a == driftActionPivot || a == driftActionConverge || a == driftActionEscalate
}

// ParseDriftCheckVerdict strictly decodes and validates a single JSON verdict object without
// loose substring extraction (no FirstObject) or unknown fields.
func ParseDriftCheckVerdict(raw string, sanitize func(string, int) string) (DriftCheckVerdict, error) {
	if sanitize == nil {
		sanitize = textfmt.Clip
	}
	if len(raw) > driftCheckMaxResponseBytes {
		return DriftCheckVerdict{}, fmt.Errorf("drift check: response exceeds %d bytes", driftCheckMaxResponseBytes)
	}
	body := strings.TrimSpace(raw)
	if body == "" {
		return DriftCheckVerdict{}, errors.New("drift check: empty response")
	}
	var err error
	body, err = textfmt.UnwrapSingleCodeFence(body)
	if err != nil {
		return DriftCheckVerdict{}, err
	}
	if !strings.HasPrefix(body, "{") || !strings.HasSuffix(body, "}") {
		return DriftCheckVerdict{}, errors.New("drift check: response must be a single JSON object")
	}
	var parsed struct {
		GoalDrift   string `json:"goal_drift"`
		GoalNote    string `json:"goal_note"`
		FailureLoop *bool  `json:"failure_loop"`
		LoopNote    string `json:"loop_note"`
		Action      string `json:"action"`
		Guidance    string `json:"guidance"`
	}
	dec := json.NewDecoder(strings.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&parsed); err != nil {
		return DriftCheckVerdict{}, fmt.Errorf("drift check: invalid json: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return DriftCheckVerdict{}, errors.New("drift check: unexpected trailing json tokens")
	}
	if parsed.FailureLoop == nil {
		return DriftCheckVerdict{}, errors.New("drift check: missing failure_loop boolean")
	}
	goal := strings.TrimSpace(parsed.GoalDrift)
	if !validDriftGoal(goal) {
		return DriftCheckVerdict{}, fmt.Errorf("drift check: invalid goal_drift %q", parsed.GoalDrift)
	}
	action := strings.TrimSpace(parsed.Action)
	if !validDriftAction(action) {
		return DriftCheckVerdict{}, fmt.Errorf("drift check: invalid action %q", parsed.Action)
	}
	v := DriftCheckVerdict{
		goalDrift:   goal,
		goalNote:    sanitize(parsed.GoalNote, driftOutputNoteMaxRunes),
		failureLoop: *parsed.FailureLoop,
		loopNote:    sanitize(parsed.LoopNote, driftOutputNoteMaxRunes),
		action:      action,
		guidance:    sanitize(parsed.Guidance, driftOutputGuidanceMaxRunes),
	}
	if !v.failureLoop {
		v.loopNote = ""
	}
	if v.action != driftActionContinue && v.guidance == "" {
		return DriftCheckVerdict{}, errors.New("drift check: non-continue action requires non-empty guidance")
	}
	return v, nil
}
