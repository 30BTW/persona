package imessage

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestNamespaceRejectsDuplicateFoldedAndNonObjectEnvelopes(t *testing.T) {
	handler := ManagerProgram().Namespaces[ext.ConnectorNamespace]
	for _, raw := range []string{
		`{"contribution":"imessage","contribution":"other"}`,
		`{"contribution":"imessage","CONTRIBUTION":"other"}`,
		`{"contribution":"imessage","Source":"x"}`,
		`[1]`,
		`"imessage"`,
		`123`,
		`null`,
		`{} {}`,
		`{`,
	} {
		_, err := handler(context.Background(), "status", json.RawMessage(raw))
		var e *ext.Error
		if !errors.As(err, &e) || e.Message != "invalid parameters" {
			t.Fatalf("envelope %s err = %v, want invalid parameters", raw, err)
		}
	}
}

func TestNamespaceAcceptsValidEnvelopeWithoutRemoteCallForForeignContribution(t *testing.T) {
	handler := ManagerProgram().Namespaces[ext.ConnectorNamespace]
	_, err := handler(context.Background(), "status", json.RawMessage(`{"contribution":"other","future":true}`))
	var e *ext.Error
	if !errors.As(err, &e) || e.Code != wire.ErrorCodeNoContribution {
		t.Fatalf("foreign contribution err = %v, want no-contribution", err)
	}
}
