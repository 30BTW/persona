package sourcesubs

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/subscriptions"
)

func TestDurableSubscriptionIntegerFieldsDecodeAfterRestart(t *testing.T) {
	interval := 900
	rawArgs, err := json.Marshal(saveArgs{
		Action: "update", ID: "sub_1", Revision: 10, Interval: &interval,
		Recipe: json.RawMessage(`{"mode":"items","tool":"list","args":{"per_page":15}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	d, err := approval.NewDurable(approval.FamilyExtSubscription, "subscription_save", rawArgs)
	if err != nil {
		t.Fatal(err)
	}
	d, err = d.WithMeta(extSubscriptionDurableMeta{
		TargetID:         "sub_1",
		ExpectedRevision: 10,
		ExpectedAfter: extSubscriptionExpected{
			IntervalSeconds: 900,
		},
		ResolvedRecipe: &subscriptions.Recipe{
			Mode: "items",
			Tool: "list",
			Args: json.RawMessage(`{"per_page":15}`),
		},
		Warnings: json.RawMessage(`{"count":10}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	// PostgreSQL JSONB readback writes these numbers as 10 and 900; decoding the
	// stored envelope canonicalizes them again before the executor reads them.
	var stored map[string]any
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	rewritten, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	var restored approval.Durable
	if err := json.Unmarshal(rewritten, &restored); err != nil {
		t.Fatal(err)
	}

	var args saveArgs
	if err := json.Unmarshal(restored.CanonicalArgs(), &args); err != nil {
		t.Fatalf("decode subscription args %s: %v", restored.CanonicalArgs(), err)
	}
	if args.Revision != 10 || args.Interval == nil || *args.Interval != 900 {
		t.Fatalf("subscription args = %+v interval %v", args.Revision, args.Interval)
	}
	var recipe struct {
		Args struct {
			PerPage int `json:"per_page"`
		} `json:"args"`
	}
	if err := json.Unmarshal(args.Recipe, &recipe); err != nil || recipe.Args.PerPage != 15 {
		t.Fatalf("subscription recipe %s = %+v, err %v", args.Recipe, recipe, err)
	}
	var meta extSubscriptionDurableMeta
	if err := json.Unmarshal(restored.Meta(), &meta); err != nil {
		t.Fatalf("decode subscription meta %s: %v", restored.Meta(), err)
	}
	if meta.ExpectedRevision != 10 || meta.ExpectedAfter.IntervalSeconds != 900 {
		t.Fatalf("subscription meta = %+v", meta)
	}
	var metaRecipe struct {
		Args struct {
			PerPage int `json:"per_page"`
		} `json:"args"`
	}
	rawRecipe, err := json.Marshal(meta.ResolvedRecipe)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawRecipe, &metaRecipe); err != nil || metaRecipe.Args.PerPage != 15 {
		t.Fatalf("resolved recipe %s = %+v, err %v", rawRecipe, metaRecipe, err)
	}
	var warnings struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal(meta.Warnings, &warnings); err != nil || warnings.Count != 10 {
		t.Fatalf("warnings %s = %+v, err %v", meta.Warnings, warnings, err)
	}
}
