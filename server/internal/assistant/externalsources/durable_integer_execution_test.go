package externalsources

import (
	"encoding/json"
	"testing"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

func TestDurableExternalSourceIntegerPolicyDecodesAfterRestart(t *testing.T) {
	minutes := 15
	in := externalSourcesWriteInput{
		Action: "set_policy",
		Policy: &w.ExternalPolicy{DigestIntervalMinutes: &minutes},
	}
	rawArgs, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	d, err := approvalops.NewDurable(approvalops.FamilyExternalSources, WriteTool, rawArgs)
	if err != nil {
		t.Fatal(err)
	}
	d, err = d.WithMeta(externalSourcesDurableMeta{
		BeforePolicy: &w.ExternalScopedPolicy{Policy: w.ExternalPolicy{DigestIntervalMinutes: &minutes}},
		BeforeBinding: &w.ExternalBinding{
			ExternalBindingInput: w.ExternalBindingInput{
				Policy: w.ExternalPolicy{DigestIntervalMinutes: &minutes},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	var restored approvalops.Durable
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	var gotIn externalSourcesWriteInput
	if err := json.Unmarshal(restored.CanonicalArgs(), &gotIn); err != nil {
		t.Fatalf("decode external source args %s: %v", restored.CanonicalArgs(), err)
	}
	if gotIn.Policy == nil || gotIn.Policy.DigestIntervalMinutes == nil || *gotIn.Policy.DigestIntervalMinutes != 15 {
		t.Fatalf("external source args policy = %+v", gotIn.Policy)
	}
	var meta externalSourcesDurableMeta
	if err := json.Unmarshal(restored.Meta(), &meta); err != nil {
		t.Fatalf("decode external source meta %s: %v", restored.Meta(), err)
	}
	if meta.BeforePolicy == nil || meta.BeforePolicy.Policy.DigestIntervalMinutes == nil ||
		*meta.BeforePolicy.Policy.DigestIntervalMinutes != 15 {
		t.Fatalf("external source meta = %+v", meta.BeforePolicy)
	}
}
