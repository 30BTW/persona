package db

import (
	"io/fs"
	"slices"
	"strings"
	"testing"
)

func TestHealthIntakeMigrationOwnsSequence(t *testing.T) {
	files, err := fs.Glob(migrations, "migrations/manager/*_health_intake.sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("migration: %v %v", files, err)
	}
	b, err := migrations.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ALTER SEQUENCE health_intake_seq OWNED BY health_intake.seq;",
		"CREATE UNIQUE INDEX IF NOT EXISTS health_intake_seq_idx ON health_intake (seq);",
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("migration lacks %s", want)
		}
	}
	if !slices.Contains(ManagerTables(), "health_intake") || slices.Contains(HubTables(), "health_intake") {
		t.Fatal("health_intake belongs only to the manager's migration set")
	}
}
