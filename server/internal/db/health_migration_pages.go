package db

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// healthPageBytes bounds the source rows of one converter page. Its answer, base64 and record overhead included, stays
// far below the 64 MiB frame. A single larger row still travels alone.
const healthPageBytes = 4 << 20

// HealthLegacyPage is one converter input. It stands on its own: the rows its rows refer to come with it, so the same
// referenced row can be in several pages and convert to the same record each time.
type HealthLegacyPage struct {
	Domain string
	Rows   json.RawMessage
}

// healthSourceRef says that a page carries the rows of Field whose Key equals this table's Column.
type healthSourceRef struct{ Field, Column, Key string }

// healthReferenced is the key column of every field some other table refers to.
var healthReferenced = func() map[string]string {
	out := map[string]string{}
	for _, spec := range healthSourceTables {
		for _, ref := range spec.Refs {
			out[ref.Field] = ref.Key
		}
	}
	return out
}()

// healthPageWriter cuts the frozen rows into pages while they are read.
type healthPageWriter struct {
	installationID string
	pages          []HealthLegacyPage
	referenced     map[string][]json.RawMessage
	tellOrder      map[string]int64

	domain   string
	fields   map[string][]json.RawMessage
	attached map[string]bool
	size     int
}

func healthColumns(raw json.RawMessage) (map[string]json.RawMessage, error) {
	var columns map[string]json.RawMessage
	err := json.Unmarshal(raw, &columns)
	return columns, err
}

func healthRefKey(field string, value json.RawMessage) string {
	if len(value) == 0 || string(value) == "null" {
		return ""
	}
	return field + "\x00" + string(value)
}

func (w *healthPageWriter) add(field string, raw json.RawMessage) {
	if w.fields == nil {
		w.fields, w.attached = map[string][]json.RawMessage{}, map[string]bool{}
	}
	w.fields[field] = append(w.fields[field], raw)
	w.size += len(raw)
}

func (w *healthPageWriter) row(spec healthSourceTable, raw json.RawMessage) error {
	if w.size > 0 && w.size+len(raw) > healthPageBytes {
		if err := w.flush(); err != nil {
			return err
		}
	}
	w.domain = spec.Domain
	key, isReferenced := healthReferenced[spec.Field]
	if !isReferenced && len(spec.Refs) == 0 && spec.Table != "health_tells" {
		w.add(spec.Field, raw)
		return nil
	}
	columns, err := healthColumns(raw)
	if err != nil {
		return fmt.Errorf("%s: %w", spec.Table, err)
	}
	if spec.Table == "health_tells" {
		var id string
		if err := json.Unmarshal(columns["id"], &id); err != nil {
			return err
		}
		raw = append(raw[:len(raw)-1:len(raw)-1], fmt.Sprintf(`,"order":%d}`, w.tellOrder[id])...)
	}
	w.add(spec.Field, raw)
	if ref := healthRefKey(spec.Field, columns[key]); isReferenced && ref != "" {
		w.referenced[ref] = append(w.referenced[ref], raw)
	}
	for _, ref := range spec.Refs {
		refKey := healthRefKey(ref.Field, columns[ref.Column])
		if refKey == "" || w.attached[refKey] {
			continue
		}
		w.attached[refKey] = true
		for _, referenced := range w.referenced[refKey] {
			w.add(ref.Field, referenced)
		}
	}
	return nil
}

// flush makes a page of rows only of the collected rows.
func (w *healthPageWriter) flush() error {
	if len(w.fields) == 0 {
		return nil
	}
	rows := map[string]any{"partial": true}
	for field, values := range w.fields {
		rows[field] = values
	}
	w.fields, w.attached, w.size = nil, nil, 0
	return w.page(w.domain, rows)
}

func (w *healthPageWriter) page(domain string, rows map[string]any) error {
	if domain == "devices" {
		rows["installation_id"] = w.installationID
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	w.pages = append(w.pages, HealthLegacyPage{Domain: domain, Rows: raw})
	return nil
}

// readTellOrder numbers the tells by the old delivery rule, created_at then id bytes.
func (w *healthPageWriter) readTellOrder(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT id, row_number() OVER (ORDER BY created_at, id COLLATE "C") FROM health_tells`)
	if err != nil {
		return err
	}
	w.tellOrder = map[string]int64{}
	var id string
	var order int64
	_, err = pgx.ForEachRow(rows, []any{&id, &order}, func() error {
		w.tellOrder[id] = order
		return nil
	})
	return err
}

// singles adds what a domain has once: its settings and the numbers that depend on rows of other pages.
func (w *healthPageWriter) singles(settings map[string]json.RawMessage, manifest HealthMigrationSourceManifest) error {
	intake := map[string]any{"has_entries": manifest.Tables["health_intake"].Rows > 0, "water_pending": manifest.Settings.WaterPending}
	for field, key := range map[string]string{"settings": "health.intake", "items": "health.items",
		"reminder": "health.intake.water_reminder", "water_import": "health.intake.water_import"} {
		if value, ok := settings[key]; ok {
			intake[field] = value
		}
	}
	if err := w.page("intake", intake); err != nil {
		return err
	}
	if value, ok := settings["health.archive"]; ok {
		if err := w.page("archive", map[string]any{"settings": value}); err != nil {
			return err
		}
	}
	return w.page("devices", map[string]any{"tell_count": len(w.tellOrder)})
}

// workouts adds the accepted reports and returns the digest each one must still have after the import.
func (w *healthPageWriter) workouts(ctx context.Context, tx pgx.Tx, settings map[string]json.RawMessage) (map[string][32]byte, error) {
	workouts, err := healthLegacyWorkouts(settings, func(ids []uuid.UUID) (map[string]json.RawMessage, error) {
		rows, err := tx.Query(ctx, `SELECT id::text, report FROM health_strength_workouts WHERE id = ANY($1::uuid[])`, ids)
		if err != nil {
			return nil, err
		}
		reports := make(map[string]json.RawMessage, len(ids))
		var id string
		var report []byte
		_, err = pgx.ForEachRow(rows, []any{&id, &report}, func() error {
			reports[id] = append(json.RawMessage(nil), report...)
			return nil
		})
		return reports, err
	})
	if err != nil {
		return nil, err
	}
	reports := map[string][32]byte{}
	w.domain = "devices"
	for _, workout := range workouts {
		if workout.hasReport() && (workout.TaskExists || workout.Accepted != nil && *workout.Accepted) {
			normalized, err := healthNormalizeValue(workout.Report)
			if err != nil {
				return nil, err
			}
			reports[workout.key] = sha256.Sum256(normalized)
		}
		raw, err := json.Marshal(workout)
		if err != nil {
			return nil, err
		}
		if w.size > 0 && w.size+len(raw) > healthPageBytes {
			if err := w.flush(); err != nil {
				return nil, err
			}
		}
		w.add("workouts", raw)
	}
	return reports, w.flush()
}

// ReadHealthLegacyPages reads the frozen source once more, as converter pages. It returns them after its transaction has
// ended, and none unless the source still has the committed snapshot digest.
func (d *DB) ReadHealthLegacyPages(ctx context.Context, expectedEpoch int64, expectedDigest [32]byte, installationID string,
	water HealthLegacyWaterState) (*HealthLegacySource, []HealthLegacyPage, error) {
	w := &healthPageWriter{installationID: installationID, referenced: map[string][]json.RawMessage{}}
	source, err := d.readHealthLegacySource(ctx, &expectedDigest, expectedEpoch, false, water, w)
	if err != nil {
		return nil, nil, err
	}
	return source, w.pages, nil
}

type healthLegacyWorkout struct {
	WorkoutID  string          `json:"workout_id"`
	Accepted   *bool           `json:"accepted,omitempty"`
	TaskID     string          `json:"task_id,omitempty"`
	TaskExists bool            `json:"task_exists,omitempty"`
	AcceptedAt *string         `json:"accepted_at,omitempty"`
	Report     json.RawMessage `json:"report,omitempty"`
	key        string
}

func (v healthLegacyWorkout) hasReport() bool { return len(v.Report) > 0 && string(v.Report) != "null" }

// healthLegacyWorkouts joins receipts, workout tasks and reports into one fact per workout. strengthReports reads
// the reports strength workouts stored before their tasks; it leaves out the ids that have none.
func healthLegacyWorkouts(settings map[string]json.RawMessage,
	strengthReports func(ids []uuid.UUID) (map[string]json.RawMessage, error)) ([]healthLegacyWorkout, error) {
	workouts := make([]healthLegacyWorkout, 0)
	workoutIndex := map[string]int{}
	for settingKey, value := range settings {
		const prefix = "health.workout.receipt."
		if !strings.HasPrefix(settingKey, prefix) {
			continue
		}
		workoutID := strings.TrimPrefix(settingKey, prefix)
		if workoutID == "" {
			continue
		}
		var accepted *bool
		var object struct {
			Accepted   *bool           `json:"accepted"`
			TaskID     string          `json:"task_id"`
			TaskExists bool            `json:"task_exists"`
			AcceptedAt *string         `json:"accepted_at"`
			Report     json.RawMessage `json:"report"`
		}
		if len(value) > 0 && value[0] == '{' {
			if err := json.Unmarshal(value, &object); err != nil {
				return nil, fmt.Errorf("workout receipt %s: %w", workoutID, err)
			}
			accepted = object.Accepted
		} else if err := json.Unmarshal(value, &accepted); err != nil {
			return nil, fmt.Errorf("workout receipt %s: %w", workoutID, err)
		}
		input := healthLegacyWorkout{WorkoutID: workoutID, Accepted: accepted, TaskID: object.TaskID,
			TaskExists: object.TaskExists, AcceptedAt: object.AcceptedAt, Report: object.Report,
			key: strings.ToLower(workoutID)}
		workoutIndex[input.key] = len(workouts)
		workouts = append(workouts, input)
	}

	// A task saved before the final receipt write is the only durable acceptance evidence for that window. Match it
	// to an existing receipt case-insensitively, and otherwise emit a task-only workout for the converter.
	if rawTasks := settings[healthAssistantTasksSetting]; len(rawTasks) > 0 {
		var tasks []json.RawMessage
		if err := json.Unmarshal(rawTasks, &tasks); err != nil {
			return nil, fmt.Errorf("assistant.tasks evidence: %w", err)
		}
		for i, raw := range tasks {
			var task healthWorkoutTaskHeader
			if err := json.Unmarshal(raw, &task); err != nil {
				return nil, fmt.Errorf("assistant.tasks evidence item %d: %w", i, err)
			}
			workoutKey, ok := healthWorkoutIdentity(task.ID, task.WorkoutID)
			if !ok {
				continue
			}
			index, found := workoutIndex[workoutKey]
			if !found {
				index = len(workouts)
				workoutIndex[workoutKey] = index
				workouts = append(workouts, healthLegacyWorkout{WorkoutID: workoutKey, key: workoutKey})
			}
			input := &workouts[index]
			if input.TaskID == "" {
				input.TaskID = task.ID
			}
			input.TaskExists = true
			if input.AcceptedAt == nil && task.CreatedAt != "" {
				acceptedAt := task.CreatedAt
				input.AcceptedAt = &acceptedAt
			}
			if !input.hasReport() {
				input.Report = healthWorkoutReportFromPrompt(task.Prompt, workoutKey)
			}
		}
	}

	// Strength workouts stored their original report relationally before task creation. Use it when the task prompt
	// is unavailable or was edited; never substitute a run summary for the measurement report.
	var ids []uuid.UUID
	for _, workout := range workouts {
		if id, err := uuid.Parse(workout.key); err == nil && id.String() == workout.key && !workout.hasReport() {
			ids = append(ids, id)
		}
	}
	for page := range slices.Chunk(ids, healthSourcePageSize) {
		reports, err := strengthReports(page)
		if err != nil {
			return nil, fmt.Errorf("strength workout reports: %w", err)
		}
		for key, report := range reports {
			if index, ok := workoutIndex[key]; ok {
				workouts[index].Report = report
			}
		}
	}

	// Deterministic order is part of the source input for the converter.
	sort.Slice(workouts, func(i, j int) bool {
		if workouts[i].key != workouts[j].key {
			return workouts[i].key < workouts[j].key
		}
		return workouts[i].WorkoutID < workouts[j].WorkoutID
	})
	return workouts, nil
}
