package syncsucc_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/syncsucc"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The uninstall gate reads every extension-owned row straight from the database. It must still
// protect an owner when the build declares no successor (provided == nil), for example a
// persona_without_lark build or a removed declaration.
func TestRemovalGateWithoutDeclarationsUsesDatabaseRows(t *testing.T) {
	store := openStore(t)
	ctx := context.Background()

	// No botport declaration is involved: the row is written directly through the generic
	// capability owner transaction, exactly as a handover would.
	_, err := store.ChangeCapabilityOwner(ctx, "lark.sync", capabilitywire.FirstTenure(),
		capabilitywire.OwnerExtension, capabilitywire.SuccessorID("lark"),
		func(pgx.Tx) error { return nil })
	if err != nil {
		t.Fatal(err)
	}

	gate := syncsucc.RemovalGate(store)
	err = gate(ctx, extension.Record{ID: "lark"})
	if err == nil {
		t.Fatal("the extension owning lark.sync must not be removable without a declaration")
	}
	var m *i18n.Message
	if !errors.As(err, &m) || !strings.HasSuffix(m.Key, ".hand_back_first") {
		t.Fatalf("want hand_back_first, got %v", err)
	}

	// A read failure fails closed even with no declarations.
	broken := &brokenOwnerStore{}
	if err := syncsucc.RemovalGate(broken)(ctx, extension.Record{ID: "lark"}); err == nil {
		t.Fatal("an unreadable owner store must block uninstall")
	}
}

type brokenOwnerStore struct{}

func (brokenOwnerStore) ExtensionCapabilityOwners(context.Context) ([]capabilitywire.Tenure, error) {
	return nil, context.DeadlineExceeded
}
