package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"pgregory.net/rapid"
)

// Whatever the row sizes: every row is sent once and in order, a page never outgrows its limit unless one row does, and
// it carries exactly the rows of other tables its own rows refer to.
func TestHealthPagesStandOnTheirOwn(t *testing.T) {
	table := func(name string) healthSourceTable {
		return healthSourceTables[slices.IndexFunc(healthSourceTables, func(s healthSourceTable) bool { return s.Table == name })]
	}
	rapid.Check(t, func(t *rapid.T) {
		type page struct {
			Partial bool               `json:"partial"`
			Sources []struct{ ID int } `json:"sources"`
			Samples []struct {
				UUID   string `json:"uuid"`
				Source *int   `json:"source_id"`
			} `json:"samples"`
		}
		var pages []page
		var sizes []int
		w := &healthPageWriter{referenced: map[string][]json.RawMessage{}, emit: func(p HealthLegacyPage) error {
			var decoded page
			if err := json.Unmarshal(p.Rows, &decoded); err != nil {
				return err
			}
			if p.Domain != "archive" || !decoded.Partial {
				return fmt.Errorf("page %s partial=%v", p.Domain, decoded.Partial)
			}
			pages, sizes = append(pages, decoded), append(sizes, len(p.Rows))
			return nil
		}}
		send := func(spec healthSourceTable, rows []string) {
			for _, row := range rows {
				if err := w.row(spec, json.RawMessage(row)); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.flush(); err != nil {
				t.Fatal(err)
			}
		}
		send(table("health_archive_sources"), []string{`{"id":1}`, `{"id":2}`, `{"id":3}`})
		if len(pages) != 1 || len(pages[0].Sources) != 3 {
			t.Fatalf("source pages = %+v", pages)
		}
		pages, sizes = nil, nil

		var rows, want []string
		for i := range rapid.IntRange(0, 12).Draw(t, "samples") {
			size := rapid.SampledFrom([]int{10, 1 << 20, 3 << 20, healthPageBytes + 1}).Draw(t, "size")
			source := rapid.SampledFrom([]string{"null", "1", "2"}).Draw(t, "source")
			want = append(want, fmt.Sprint(i))
			rows = append(rows, fmt.Sprintf(`{"uuid":"%d","source_id":%s,"metadata":"%s"}`, i, source, strings.Repeat("m", size)))
		}
		send(table("health_archive_samples"), rows)
		var got []string
		for i, p := range pages {
			if sizes[i] > healthPageBytes+1024 && len(p.Samples) != 1 {
				t.Fatalf("page of %d rows is %d bytes", len(p.Samples), sizes[i])
			}
			refs, held := map[int]bool{}, map[int]bool{}
			for _, sample := range p.Samples {
				got = append(got, sample.UUID)
				if sample.Source != nil {
					refs[*sample.Source] = true
				}
			}
			for _, source := range p.Sources {
				if held[source.ID] || !refs[source.ID] {
					t.Fatalf("page %d holds source %d without need", i, source.ID)
				}
				held[source.ID] = true
			}
			if len(held) != len(refs) {
				t.Fatalf("page %d lacks a source it refers to", i)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("samples = %v, want %v", got, want)
		}
	})
}

type failingPartTx struct {
	pgx.Tx
	err error
}

func (t failingPartTx) QueryRow(context.Context, string, ...any) pgx.Row { return failingRow{t.err} }

type failingRow struct{ err error }

func (r failingRow) Scan(...any) error { return r.err }

// Only a part that is not there is a difference between the old and the new data. A failed read stays what it is.
func TestHealthReportPartReadFailureIsNotAMismatch(t *testing.T) {
	lost := errors.New("connection lost")
	if err := readHealthReportPart(t.Context(), failingPartTx{err: lost}, "space", "part", new([]byte)); !errors.Is(err, lost) || errors.Is(err, ErrHealthMigrationVerification) {
		t.Fatalf("a failed read = %v", err)
	}
	if err := readHealthReportPart(t.Context(), failingPartTx{err: pgx.ErrNoRows}, "space", "part", new([]byte)); !errors.Is(err, ErrHealthMigrationVerification) {
		t.Fatalf("a missing part = %v", err)
	}
}

// The stored reports are asked for by page, not one by one. A workout without one stays without, a failed read fails.
func TestHealthWorkoutReportsAreReadByPage(t *testing.T) {
	settings := map[string]json.RawMessage{"health.workout.receipt.not-a-uuid": json.RawMessage(`true`)}
	for i := range 2*healthSourcePageSize + 1 {
		settings[fmt.Sprintf("health.workout.receipt.00000000-0000-4000-8000-%012d", i)] = json.RawMessage(`true`)
	}
	calls := 0
	workouts, err := healthLegacyWorkouts(settings, func(ids []uuid.UUID) (map[string]json.RawMessage, error) {
		if calls++; len(ids) > healthSourcePageSize {
			t.Fatalf("a page of %d", len(ids))
		}
		return map[string]json.RawMessage{"00000000-0000-4000-8000-000000000400": json.RawMessage(`{"id":"r"}`)}, nil
	})
	if err != nil || calls != 3 || len(workouts) != len(settings) {
		t.Fatalf("%d workouts in %d reads, %v", len(workouts), calls, err)
	}
	for _, workout := range workouts {
		if workout.hasReport() != strings.HasSuffix(workout.key, "000400") {
			t.Fatalf("workout %s report = %s", workout.key, workout.Report)
		}
	}
	lost := errors.New("connection lost")
	if _, err := healthLegacyWorkouts(settings, func([]uuid.UUID) (map[string]json.RawMessage, error) { return nil, lost }); !errors.Is(err, lost) {
		t.Fatalf("a failed read = %v", err)
	}
}
