package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/health/internal/legacyio"
)

func TestLegacyMigrationModeIsolatedFromOrdinaryProgram(t *testing.T) {
	ordinary := newService(Options{}).program()
	if ordinary.Namespaces[legacyMigrationNamespace] != nil {
		t.Fatal("ordinary Health program exposes the migration namespace")
	}
	if ordinary.UI[homeUI].Render == nil || len(ordinary.Shortcuts) == 0 {
		t.Fatal("ordinary program lost its home/shortcuts")
	}

	if !legacyMigrationProcess([]string{"--health-legacy-migration"}) {
		t.Fatal("migration argv not recognized")
	}
	if legacyMigrationProcess(nil) || legacyMigrationProcess([]string{"--other"}) {
		t.Fatal("unrelated argv entered migration mode")
	}

	migration := newService(Options{})
	migration.migrationMode = true
	migration.migration = &migrationService{context: legacyMigrationContext{Token: "secret", Installation: "install"}}
	program := migration.program()
	if program.UI != nil || program.Shortcuts != nil {
		t.Fatal("migration process exposes ordinary contributions")
	}
	if program.Namespaces[legacyMigrationNamespace] == nil {
		t.Fatal("migration namespace missing")
	}
}

func TestLegacyMigrationHandlerRequiresContextAndDeterministic(t *testing.T) {
	svc := &migrationService{context: legacyMigrationContext{Token: "secret", Installation: "install"}}
	rows := json.RawMessage(`{"installation_id":"install","tells":[{"id":"t1","client_id":"c1","created_at":"2026-12-22T00:00:00Z","updated_at":"2026-12-22T00:00:00Z","status":"received","text":"x"}]}`)
	call := func(token, domain string) (any, error) {
		params, _ := json.Marshal(map[string]any{
			"version": legacyio.FormatVersion, "domain": domain, "token": token, "rows": rows,
		})
		return svc.handler(context.Background(), "convert", params)
	}
	if _, err := call("wrong", "devices"); err == nil {
		t.Fatal("accepted wrong token")
	}
	if _, err := call("secret", "unknown"); err == nil {
		t.Fatal("accepted unknown domain")
	}
	first, err := call("secret", "devices")
	if err != nil {
		t.Fatal(err)
	}
	second, err := call("secret", "devices")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(second)
	if string(a) != string(b) {
		t.Fatal("same input produced different responses")
	}
	if _, err := svc.handler(context.Background(), "publish", nil); err == nil {
		t.Fatal("accepted non-convert method")
	}
}

// v0.29.0 sends a whole domain and has not approved the collection a large report is split into. It must be told before
// it writes anything, while everything it could convert before still converts.
func TestLegacyWholeDomainRefusesAReportItsHubCannotStore(t *testing.T) {
	svc := &migrationService{context: legacyMigrationContext{Token: "secret", Installation: "install"}}
	convert := func(version, minutes int) error {
		report := `{"id":"w1","heart_rate":[` + strings.TrimSuffix(strings.Repeat(`{"minute":1,"bpm":100.5},`, minutes), ",") + `]}`
		params, err := json.Marshal(map[string]any{"version": version, "domain": "devices", "token": "secret",
			"rows": map[string]any{"installation_id": "install", "host_pointers": map[string]any{"tasks": []any{}},
				"tells": []any{map[string]any{"id": "t1", "client_id": "c1", "created_at": "2026-12-22T00:00:00Z", "updated_at": "2026-12-22T00:00:00Z",
					"status": "received", "text": "x", "source": "watch", "attempts": 0, "uncertain": false}},
				"workouts": []any{map[string]any{"workout_id": "w1", "accepted": true, "report": json.RawMessage(report)}}}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = svc.handler(t.Context(), "convert", params)
		return err
	}
	var refused *ext.Error
	if err := convert(1, 6000); !errors.As(err, &refused) || refused.Code != "invalid_source" || !strings.Contains(refused.Message, "Update Persona") {
		t.Fatalf("whole domain with a large report = %v", err)
	}
	if err := convert(1, 60); err != nil {
		t.Fatalf("whole domain with a small report = %v", err)
	}
	if err := convert(2, 6000); err != nil {
		t.Fatalf("page with a large report = %v", err)
	}
}

// The Manager names the report to the owner, so the refusal carries its facts apart from the message.
func TestLegacyRefusalNamesTheLargeReport(t *testing.T) {
	svc := &migrationService{context: legacyMigrationContext{Token: "secret", Installation: "install"}}
	params := `{"version":2,"domain":"devices","token":"secret","rows":{"installation_id":"install","partial":true,"workouts":[{"workout_id":"w1","accepted":true,"report":{"t":"` +
		strings.Repeat("a", 1<<20) + `"}}]}}`
	_, err := svc.handler(t.Context(), "convert", json.RawMessage(params))
	var refused *ext.Error
	if !errors.As(err, &refused) || refused.Code != "invalid_source" || string(refused.Data) != `{"workout_id":"w1","bytes":1048584,"limit":1048576}` {
		t.Fatalf("refusal = %+v", err)
	}
}

func TestAllLegacyDomainsRegistered(t *testing.T) {
	for _, domain := range []string{"intake", "strength", "archive", "devices"} {
		if legacyConverters[domain] == nil {
			t.Fatalf("domain %s not registered", domain)
		}
	}
	if len(legacyConverters) != 4 {
		t.Fatalf("converter count = %d, want exactly the four Health domains", len(legacyConverters))
	}
}

var _ = ext.Protocol
