package sourcesubs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/subscriptions"
)

// cardHost is a manager that only shows cards; confirm answers them.
type cardHost struct {
	Host
	confirm func(proto.Interaction, approval.Operation) (approval.Outcome, error)
}

func (cardHost) Lang() i18n.Lang               { return i18n.En }
func (cardHost) Location() *time.Location      { return time.UTC }
func (cardHost) Logf(string, ...any)           {}
func (cardHost) Cwd(string, string) string     { return "" }
func (cardHost) Registry() *connector.Registry { return connector.NewRegistry(nil) }
func (c cardHost) Confirm(_ context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
	return c.confirm(ix, op)
}

// noticesConn is a connector with one source of made-up notices.
type noticesConn struct{}

func (noticesConn) ID() string   { return "example" }
func (noticesConn) Name() string { return "Example" }
func (noticesConn) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapCatalog}}
}
func (noticesConn) Catalog(context.Context) ([]connector.CatalogSource, error) {
	return []connector.CatalogSource{{ID: "notices", Name: "Notices", Tools: []connector.CatalogTool{
		{Name: "list_notices", Title: "List notices", Description: "Made-up notices", ReadOnly: true,
			InputSchema: json.RawMessage(`{"type":"object","properties":{"since":{"type":"string"},"limit":{"type":"integer"}}}`)}}}}, nil
}
func (noticesConn) CatalogCall(context.Context, connector.CatalogQuery) (string, error) {
	return `{"items":[{"id":"n0","title":"Notice 0","from":{"name":"Office"},"at":"2026-11-10T08:00:00Z","text":"Made-up text"},` +
		`{"id":"n1","title":"Notice 1","from":{"name":"Office"},"at":"2026-11-10T08:01:00Z","text":"Made-up text"}]}`, nil
}

func (c noticesConn) Find(_ context.Context, id string) (subscriptions.ConnectorInfo, bool) {
	return subscriptions.ConnectorInfo{ID: "example", Conn: c, Status: connector.StateOK, Enabled: true}, id == "example"
}
func (c noticesConn) All(ctx context.Context) []subscriptions.ConnectorInfo {
	info, _ := c.Find(ctx, "example")
	return []subscriptions.ConnectorInfo{info}
}

const noticesRecipe = `{"mode":"items","tool":"list_notices","args":{"since":"{{since}}"},"items_path":"$.items",` +
	`"fields":{"id":"$.id","title":"$.title","sender":"$.from.name","time":"$.at","body":"$.text"},"kind":"sub_notice","group_by":"source"}`

// noticesSources are the subscriptions of a manager that already has sub_kept, run every interval seconds, and has read
// the connector's catalog.
func noticesSources(t *testing.T, interval int, confirm func(proto.Interaction, approval.Operation) (approval.Outcome, error)) Sources {
	t.Helper()
	var recipe subscriptions.Recipe
	if err := json.Unmarshal([]byte(noticesRecipe), &recipe); err != nil {
		t.Fatal(err)
	}
	store := subscriptions.NewMemStore()
	if err := store.CreateSubscription(t.Context(), subscriptions.Subscription{ID: "sub_kept", Connector: "example", Source: "notices",
		SourceName: "Notices", Label: "Office notices", Recipe: recipe, IntervalSeconds: interval, MinIntervalSeconds: 300, ToInbox: true, Revision: 3,
		CreatedAt: time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	e := &Entry{}
	e.Use(subscriptions.New(subscriptions.Options{Store: store, Connectors: noticesConn{}, Lang: func() i18n.Lang { return i18n.En }}))
	if _, err := e.Service().Catalog(t.Context(), "example"); err != nil {
		t.Fatal(err)
	}
	return New(e, cardHost{confirm: confirm})
}

// keptApproval is a change as testdata/approvals.json keeps it: its card, and what the manager stores to apply it after
// a restart. The file was written by the code before it moved here (#44694); a stored approval outlives an upgrade, so
// it only changes with a reader for the old form.
type keptApproval struct {
	Name    string          `json:"name"`
	Card    string          `json:"card"`
	Input   string          `json:"input"`
	Durable json.RawMessage `json:"durable"`
}

func keptApprovals(t *testing.T) []keptApproval {
	t.Helper()
	raw, err := os.ReadFile("testdata/approvals.json")
	if err != nil {
		t.Fatal(err)
	}
	var out []keptApproval
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

var approvalCalls = map[string]string{
	"create": `{"action":"create","connector":"example","source":"notices","label":"Office notices","recipe":` + noticesRecipe +
		`,"interval_seconds":1800,"triage_rules":"Only what needs me","fallback_tier":"fyi","to_inbox":true,"to_kb":false}`,
	"update recipe": `{"action":"update","id":"sub_kept","revision":3,"recipe":{"group_by":"thread","fields":{"body":null}},` +
		`"existing":"baseline","label":"Notices by thread"}`,
	"update settings": `{"action":"update","id":"sub_kept","revision":3,"pause":true,"fallback_tier":"wait"}`,
	"delete":          `{"action":"delete","id":"sub_kept","revision":3,"delete_data":true}`,
}

// A change is shown and stored exactly as before the move.
func TestApprovalsKeepTheirStoredForm(t *testing.T) {
	kept := keptApprovals(t)
	if len(kept) != len(approvalCalls) {
		t.Fatalf("%d kept approvals for %d calls", len(kept), len(approvalCalls))
	}
	for _, want := range kept {
		t.Run(want.Name, func(t *testing.T) {
			asked := 0
			s := noticesSources(t, 900, func(ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
				asked++
				if ix.Summary != want.Card || string(ix.ToolInput) != want.Input {
					t.Errorf("card %q\ninput %s", ix.Summary, ix.ToolInput)
				}
				raw, err := json.Marshal(op.Durable)
				if err != nil {
					t.Fatal(err)
				}
				var got, kept map[string]any
				if err := errors.Join(json.Unmarshal(raw, &got), json.Unmarshal(want.Durable, &kept)); err != nil {
					t.Fatal(err)
				}
				for _, k := range []string{"interaction_id", "created_at", "expires_at"} { // this call's own
					got[k] = kept[k]
				}
				if !reflect.DeepEqual(got, kept) {
					t.Errorf("stored %s\nwant %s", raw, want.Durable)
				}
				return approval.Outcome{Text: op.Unanswered}, nil
			})
			if res := s.CallTool(t.Context(), "mac", "conv1", "subscription_save", json.RawMessage(approvalCalls[want.Name])); res.IsError || asked != 1 {
				t.Errorf("asked %d times: %+v", asked, res)
			}
		})
	}
}

// An approval stored before the move is still applied, once: a second time the subscription is no longer what the card
// showed. The intervals are one digit here: a stored number of ten or more comes back as 9e2, which its field does not
// take, so such a create or update is refused after a restart (as before the move). An update then passes every check of
// the approval and reaches the service, which refuses the interval itself.
func TestApprovalsStoredBeforeTheMoveApply(t *testing.T) {
	yes := true
	interval := regexp.MustCompile(`"interval_seconds": \d+`)
	for _, kept := range keptApprovals(t) {
		t.Run(kept.Name, func(t *testing.T) {
			var d approval.Durable
			if err := json.Unmarshal(interval.ReplaceAll(kept.Durable, []byte(`"interval_seconds": 5`)), &d); err != nil {
				t.Fatal(err)
			}
			s := noticesSources(t, 5, nil)
			if _, err := s.ExecuteApproval(t.Context(), d, proto.Resolution{}); !errors.Is(err, approval.ErrNotApplied) {
				t.Fatalf("applied without the owner: %v", err)
			}
			text, err := s.ExecuteApproval(t.Context(), d, proto.Resolution{Allow: &yes})
			var refused *subscriptions.Error
			if strings.HasPrefix(kept.Name, "update") && errors.As(err, &refused) && refused.Code == subscriptions.CodeIntervalTooShort {
				return
			}
			var out struct {
				Saved bool `json:"saved"`
			}
			if err != nil || json.Unmarshal([]byte(text), &out) != nil || !out.Saved {
				t.Fatalf("applied: %q %v", text, err)
			}
			if _, err := s.ExecuteApproval(t.Context(), d, proto.Resolution{Allow: &yes}); !errors.Is(err, approval.ErrStale) {
				t.Fatalf("applied twice: %v", err)
			}
		})
	}
}

func TestSubscriptionCardStampsDecisionClass(t *testing.T) {
	var seen []proto.Interaction
	h := New(&Entry{}, cardHost{confirm: func(ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		seen = append(seen, ix)
		return approval.Outcome{Text: op.Denied}, nil
	}})
	ctx := context.Background()
	by := asker{machine: "m1", session: "s1"}
	if _, err := h.askSubscriptionCard(ctx, by, "Feed", "create", "Create feed", "sub1", func(context.Context) (string, error) { return "ok", nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := h.askSubscriptionCard(ctx, by, "Feed", "delete", "Delete feed", "sub1", func(context.Context) (string, error) { return "ok", nil }); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 {
		t.Fatalf("saw %d subscription cards, want 2", len(seen))
	}
	if seen[0].DecisionClass != proto.DecisionOwnerKnows {
		t.Errorf("create subscription class = %q, want %q", seen[0].DecisionClass, proto.DecisionOwnerKnows)
	}
	if seen[1].DecisionClass != proto.DecisionIrreversible {
		t.Errorf("delete subscription class = %q, want %q", seen[1].DecisionClass, proto.DecisionIrreversible)
	}
}

// Before the subscriptions run, the manager's callers get nothing from them, and a tool or a stored approval says so.
func TestAnEntryThatIsNotRunning(t *testing.T) {
	ctx := t.Context()
	e := &Entry{}
	e.ConnectorChanged(ctx, "example")
	migrated, merr := e.Migrated(ctx)
	archives, aerr := e.Archives(ctx)
	if _, archive := e.Archive(ctx, "sub_x"); archive || e.Running() || e.Shown() || len(migrated)+len(archives) != 0 || merr != nil || aerr != nil {
		t.Fatalf("migrated %v %v, archives %v %v, archive %v", migrated, merr, archives, aerr, archive)
	}
	if e.Owns(ctx, "example", "thread") {
		t.Fatal("owns a connector's thread")
	}
	s := New(e, cardHost{})
	incidents, err := s.Incidents(ctx, time.Now)
	if len(incidents) != 0 || err != nil || s.QueueNotices(ctx, time.Now(), nil) != nil || s.Tools() != nil {
		t.Fatalf("incidents %v %v", incidents, err)
	}
	if res := s.CallTool(ctx, "mac", "conv1", "subscription_list", json.RawMessage(`{}`)); !res.IsError {
		t.Fatalf("a tool answered: %+v", res)
	}
	yes := true
	if _, err := s.ExecuteApproval(ctx, approval.Durable{}, proto.Resolution{Allow: &yes}); !errors.Is(err, approval.ErrNotApplied) {
		t.Fatalf("an approval: %v", err)
	}
}
