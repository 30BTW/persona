package collab

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/collabwire"
)

// kvCell is one key of a settings-like key-value store.
type kvCell struct {
	mu   sync.Mutex
	raw  []byte
	fail error
}

func (c *kvCell) load() ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.raw...), nil
}

func (c *kvCell) save(raw []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fail != nil {
		return c.fail
	}
	c.raw = append([]byte(nil), raw...)
	return nil
}

func TestKVStoreSurvivesRestartAndRollsBackFailedSaves(t *testing.T) {
	ctx := context.Background()
	cell := &kvCell{}
	store, err := NewKVStore(cell.load, cell.save)
	if err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(store)
	g, err := eng.CreateGroup(ctx, collabwire.CreateGroupRequest{Name: "Release room"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.AddMember(ctx, collabwire.AddMemberRequest{GroupID: g.ID, ParticipantID: "owner", DisplayName: "Owner",
		Kind: collabwire.ParticipantKindHuman, Role: collabwire.GroupMemberRoleOwner,
		Binding: collabwire.ParticipantBinding{EndpointKind: collabwire.BindingEndpointKindHumanDevice}}); err != nil {
		t.Fatal(err)
	}

	// A save that fails leaves nothing behind: the group keeps its last durable name.
	cell.mu.Lock()
	cell.fail = errors.New("database is away")
	cell.mu.Unlock()
	if _, err := eng.CreateGroup(ctx, collabwire.CreateGroupRequest{Name: "Never saved"}); err == nil {
		t.Fatal("expected the failed save to surface")
	}
	groups, _ := eng.ListGroups(ctx)
	if len(groups) != 1 {
		t.Fatalf("failed save left %d groups in memory, want 1", len(groups))
	}
	cell.mu.Lock()
	cell.fail = nil
	cell.mu.Unlock()

	// A new store over the same value is the same state, and new ids never reuse old ones.
	reopened, err := NewKVStore(cell.load, cell.save)
	if err != nil {
		t.Fatal(err)
	}
	eng2 := NewEngine(reopened)
	got, err := eng2.GetGroup(ctx, g.ID)
	if err != nil || got.Name != "Release room" {
		t.Fatalf("reloaded group = %+v, %v", got, err)
	}
	members, _ := eng2.ListMembers(ctx, g.ID)
	if len(members) != 1 || members[0].ParticipantID != "owner" {
		t.Fatalf("reloaded members = %+v", members)
	}
	g2, err := eng2.CreateGroup(ctx, collabwire.CreateGroupRequest{Name: "Second"})
	if err != nil {
		t.Fatal(err)
	}
	if g2.ID == g.ID {
		t.Fatalf("reloaded engine reused id %s", g.ID)
	}
}

func TestKVStoreNeedsLoadAndSave(t *testing.T) {
	if _, err := NewKVStore(nil, nil); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("NewKVStore(nil, nil) = %v, want ErrInvalidInput", err)
	}
}
