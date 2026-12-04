package db

import (
	"slices"
	"testing"
)

func TestEmbeddedMigrationsAreExpandOnly(t *testing.T) {
	violations, err := CheckEmbeddedMigrations(AllSets)
	if err != nil {
		t.Fatalf("CheckEmbeddedMigrations: %v", err)
	}
	if len(violations) != 0 {
		for _, v := range violations {
			t.Error(v.String())
		}
	}
}

func TestCheckMigrationSourcesExpandOnlyContractRules(t *testing.T) {
	t.Run("expand-only statements pass", func(t *testing.T) {
		violations := CheckMigrationSources("manager", []MigrationSource{
			{Name: "20261204000001_init.sql", SQL: `
				-- DROP TABLE in comment is ignored.
				/* ALTER TABLE items DROP COLUMN x; */
				CREATE TABLE items (
					id text PRIMARY KEY,
					status text NOT NULL CHECK (status IN ('open', 'closed')),
					note text NOT NULL DEFAULT 'DROP TABLE in string'
				);
			`},
			{Name: "20261204000002_expand.sql", SQL: `
				ALTER TABLE items
					ADD COLUMN IF NOT EXISTS priority int NOT NULL DEFAULT 0,
					ADD COLUMN IF NOT EXISTS extra text,
					ADD COLUMN IF NOT EXISTS computed int GENERATED ALWAYS AS (priority + 1) STORED;
				CREATE TEMP TABLE scratch (id text);
				DROP TABLE scratch;
			`},
			{Name: "20261204000003_widen_check.sql", SQL: `
				ALTER TABLE items DROP CONSTRAINT items_status_check;
				ALTER TABLE items ADD CONSTRAINT items_status_check CHECK (status IN ('open', 'closed', 'archived'));
			`},
			{Name: "20261204000004_set_not_null_with_default.sql", SQL: `
				ALTER TABLE items ADD COLUMN registered_at timestamptz;
				UPDATE items SET registered_at = now();
				ALTER TABLE items ALTER COLUMN registered_at SET NOT NULL;
				ALTER TABLE items ALTER COLUMN registered_at SET DEFAULT now();
			`},
		})
		if len(violations) != 0 {
			t.Fatalf("unexpected violations on expand-only migrations: %+v", violations)
		}
	})

	cases := []struct {
		name  string
		setup string
		mig   string
		want  []string
	}{
		{
			name:  "drop table",
			setup: "CREATE TABLE legacy (id text PRIMARY KEY);",
			mig:   "DROP TABLE IF EXISTS legacy;",
			want:  []string{"drop_table"},
		},
		{
			name:  "truncate table",
			setup: "CREATE TABLE items (id text PRIMARY KEY);",
			mig:   "TRUNCATE TABLE items;",
			want:  []string{"truncate_table"},
		},
		{
			name:  "drop column",
			setup: "CREATE TABLE items (id text PRIMARY KEY, old_col text);",
			mig:   "ALTER TABLE items DROP COLUMN IF EXISTS old_col;",
			want:  []string{"drop_column"},
		},
		{
			name:  "alter column type",
			setup: "CREATE TABLE items (id text PRIMARY KEY, payload text);",
			mig:   "ALTER TABLE items ALTER COLUMN payload SET DATA TYPE jsonb USING payload::jsonb;",
			want:  []string{"alter_column_type"},
		},
		{
			name:  "rename table and column",
			setup: "CREATE TABLE items (id text PRIMARY KEY, title text);",
			mig:   "ALTER TABLE items RENAME COLUMN title TO name; ALTER TABLE items RENAME TO records;",
			want:  []string{"rename_column", "rename_table"},
		},
		{
			name:  "add not null without default",
			setup: "CREATE TABLE items (id text PRIMARY KEY);",
			mig:   "ALTER TABLE items ADD COLUMN required_col text NOT NULL;",
			want:  []string{"add_not_null_no_default"},
		},
		{
			name:  "set not null without default",
			setup: "CREATE TABLE items (id text PRIMARY KEY, opt text);",
			mig:   "ALTER TABLE items ALTER COLUMN opt SET NOT NULL;",
			want:  []string{"set_not_null_no_default"},
		},
		{
			name:  "drop primary key",
			setup: "CREATE TABLE items (id text PRIMARY KEY);",
			mig:   "ALTER TABLE items DROP CONSTRAINT items_pkey;",
			want:  []string{"drop_primary_key"},
		},
		{
			name:  "narrow check constraint",
			setup: "CREATE TABLE blockers (id text PRIMARY KEY, state text NOT NULL CHECK (state IN ('waiting', 'active', 'done')));",
			mig: `
				ALTER TABLE blockers DROP CONSTRAINT blockers_state_check;
				ALTER TABLE blockers ADD CONSTRAINT blockers_state_check CHECK (state IN ('active', 'done'));
			`,
			want: []string{"narrow_check_constraint"},
		},
		{
			name:  "destructive ddl inside DO block",
			setup: "CREATE TABLE items (id text PRIMARY KEY, old_col text);",
			mig: `
				DO $$
				BEGIN
					IF to_regclass('items') IS NOT NULL THEN
						ALTER TABLE items DROP COLUMN old_col;
					END IF;
				END $$;
			`,
			want: []string{"drop_column"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			violations := CheckMigrationSources("manager", []MigrationSource{
				{Name: "20261204000001_setup.sql", SQL: tc.setup},
				{Name: "20261204000002_bad.sql", SQL: tc.mig},
			})
			var got []string
			for _, v := range violations {
				got = append(got, v.Rule)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("rules = %v, want %v (violations=%+v)", got, tc.want, violations)
			}
		})
	}
}
