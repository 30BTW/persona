package extmgr

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/connector"
)

// jsonbStyleDurableRoundTrip rewrites numbers the way PostgreSQL JSONB does for
// the small, exact integers in these fixtures: 1e1 becomes 10 and 9e2 becomes 900.
func jsonbStyleDurableRoundTrip(t *testing.T, d approval.Durable) approval.Durable {
	t.Helper()
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatalf("marshal durable: %v", err)
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatalf("decode stored envelope: %v", err)
	}
	rewritten, err := json.Marshal(generic)
	if err != nil {
		t.Fatalf("rewrite JSONB-style numbers: %v", err)
	}
	var restored approval.Durable
	if err := json.Unmarshal(rewritten, &restored); err != nil {
		t.Fatalf("restore durable: %v", err)
	}
	return restored
}

func TestDurableConnectorIntegerArgsDecodeAfterRestart(t *testing.T) {
	d, err := approval.NewDurable(approval.FamilyExtConnector, "example_write",
		json.RawMessage(`{"number":10,"per_page":900}`))
	if err != nil {
		t.Fatal(err)
	}
	d, err = d.WithMeta(extConnectorDurableMeta{ConnectorID: "example", PayloadHashVersion: 10})
	if err != nil {
		t.Fatal(err)
	}
	d = jsonbStyleDurableRoundTrip(t, d)

	// Extension tools receive this JSON directly and may decode it into int fields.
	var args struct {
		Number  int `json:"number"`
		PerPage int `json:"per_page"`
	}
	if err := json.Unmarshal(d.CanonicalArgs(), &args); err != nil {
		t.Fatalf("decode connector args %s: %v", d.CanonicalArgs(), err)
	}
	if args.Number != 10 || args.PerPage != 900 {
		t.Fatalf("connector args = %+v", args)
	}
	var meta extConnectorDurableMeta
	if err := json.Unmarshal(d.Meta(), &meta); err != nil {
		t.Fatalf("decode connector meta %s: %v", d.Meta(), err)
	}
	if meta.ConnectorID != "example" || meta.PayloadHashVersion != 10 {
		t.Fatalf("connector meta = %+v", meta)
	}
}

func TestDurableSettingIntegerValueDecodesAfterRestart(t *testing.T) {
	rawArgs, err := json.Marshal(extSettingDurableArgs{
		Action: "set", Key: "example.count", Value: json.RawMessage(`{"count":15,"limit":900}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	d, err := approval.NewDurable(approval.FamilyExtSetting, "persona_settings", rawArgs)
	if err != nil {
		t.Fatal(err)
	}
	d, err = d.WithMeta(extSettingDurableMeta{Proposal: "set it", ExpectedDigest: "digest"})
	if err != nil {
		t.Fatal(err)
	}
	d = jsonbStyleDurableRoundTrip(t, d)

	var args extSettingDurableArgs
	if err := json.Unmarshal(d.CanonicalArgs(), &args); err != nil {
		t.Fatalf("decode setting args %s: %v", d.CanonicalArgs(), err)
	}
	var value struct {
		Count int `json:"count"`
		Limit int `json:"limit"`
	}
	if err := json.Unmarshal(args.Value, &value); err != nil {
		t.Fatalf("decode setting value %s: %v", args.Value, err)
	}
	if value.Count != 15 || value.Limit != 900 {
		t.Fatalf("setting value = %+v", value)
	}
	var meta extSettingDurableMeta
	if err := json.Unmarshal(d.Meta(), &meta); err != nil || meta.Proposal != "set it" {
		t.Fatalf("setting meta %s = %+v, err %v", d.Meta(), meta, err)
	}
}

func TestConnectorPayloadHashIgnoresIntegerNumberSpelling(t *testing.T) {
	const wantHash = "7674606a0f8845c81c47b8a8a73630ecaedc11a9f41874813102c4e51d63470e"
	for name, args := range map[string]string{
		"stored canonical": `{"number":1e1,"nested":{"per_page":9e2}}`,
		"execution plain":  `{"number":10,"nested":{"per_page":900}}`,
	} {
		if got := connector.PayloadHash("example", "example_write", json.RawMessage(args)); got != wantHash {
			t.Errorf("%s payload hash = %s, want %s", name, got, wantHash)
		}
	}
}
