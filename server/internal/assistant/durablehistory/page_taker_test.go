package durablehistory

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func takePage(ctx context.Context, t *testing.T, c *Component, params map[string]any) (page Page, takes int, raw json.RawMessage, handled bool, err error) {
	t.Helper()
	body, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	raw, handled, err = c.Answer(WithPageTaker(ctx, func(p Page) { page = p; takes++ }), "pc", assistantwire.DeviceSessionItems, body)
	return page, takes, raw, handled, err
}

// slowStore never answers an item read: only the reader's own bound or its end stops it.
type slowStore struct{ *pageStore }

func (slowStore) ConversationItems(ctx context.Context, _, _, _ string, _, _, _ int, _ bool) ([]logwire.Item, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestATakenPageIsTheEncodedOne(t *testing.T) {
	c, host, node, st := newDeltaFixture(t)
	seedDeltaHistory(t, st, deltaItems(30), 7)
	params := map[string]any{"session_id": "s1", "turns": 3, "lazy_images": true}
	read := func(name string) Page {
		t.Helper()
		want := deltaAnswerT(t, c, params)
		page, takes, raw, handled, err := takePage(t.Context(), t, c, params)
		if err != nil || !handled || takes != 1 || string(raw) != "null" {
			t.Fatalf("%s: takes=%d raw=%s handled=%v err=%v", name, takes, raw, handled, err)
		}
		got, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		encoded, _ := json.Marshal(want)
		if string(got) != string(encoded) {
			t.Fatalf("%s: took\n%s\nwant\n%s", name, got, encoded)
		}
		return page
	}
	host.setSession(proto.Session{SessionID: "s1", Rev: 7})
	if page := read("stored"); page.Partial || len(page.Items) != 6 {
		t.Fatalf("stored page: %+v", page)
	}
	if n := len(node.snapshot()); n != 0 {
		t.Fatalf("a stored page asked the source %d times", n)
	}
	host.SetDevices(assistantwire.Device{ID: "pc"})
	if page := read("offline"); !page.Partial || !page.Fallback {
		t.Fatalf("an offline machine's page must say so: %+v", page)
	}
	host.SetDevices(assistantwire.Device{ID: "pc", Online: true, Reachable: true})
	end := 40
	source := Page{Items: deltaItems(40)[34:], History: "h2", ToSeq: &end}
	node.setAnswer(func(ctx context.Context, _ Params) (any, error) {
		if take, _ := pageTaker(ctx); take != nil {
			t.Error("a source read carries its reader's page taker")
		}
		return source, nil
	})
	host.setSession(proto.Session{SessionID: "s1", Rev: 8})
	page, takes, raw, handled, err := takePage(t.Context(), t, c, params)
	if err != nil || !handled || takes != 1 || string(raw) != "null" || !reflect.DeepEqual(page, source) {
		t.Fatalf("source page: takes=%d raw=%s handled=%v err=%v page=%+v", takes, raw, handled, err, page)
	}
}

func TestOnlyPagesAreTaken(t *testing.T) {
	c, host, node, st := newDeltaFixture(t)
	seedDeltaHistory(t, st, deltaItems(30), 7)
	host.setSession(proto.Session{SessionID: "s1", Rev: 7})
	_, takes, raw, handled, err := takePage(t.Context(), t, c, map[string]any{"session_id": "s1", "user_inputs": true})
	var index proto.UserInputIndex
	if err != nil || !handled || takes != 0 || json.Unmarshal(raw, &index) != nil || index.Total != 15 {
		t.Fatalf("user inputs: takes=%d handled=%v err=%v raw=%s", takes, handled, err, raw)
	}
	failed := errors.New("source failed")
	node.setAnswer(func(context.Context, Params) (any, error) { return nil, failed })
	host.setSession(proto.Session{SessionID: "s1", Rev: 8})
	if _, takes, _, handled, err := takePage(t.Context(), t, c, map[string]any{"session_id": "s1", "turns": 1}); err == nil || !handled || takes != 0 {
		t.Fatalf("a failed source read: takes=%d handled=%v err=%v", takes, handled, err)
	}
	if _, takes, _, handled, _ := takePage(t.Context(), t, c, map[string]any{"session_id": "s1", "turns": 1, "strict_read": true}); handled || takes != 0 {
		t.Fatalf("a strict read is the source's: takes=%d handled=%v", takes, handled)
	}
}

func TestASlowStoredTurnPageStillReadsTheSource(t *testing.T) {
	c, host, node, st := newDeltaFixture(t)
	seedDeltaHistory(t, st, deltaItems(30), 7)
	host.setSession(proto.Session{SessionID: "s1", Rev: 7})
	host.SetStore(slowStore{st})
	c.history.durableRead = 20 * time.Millisecond
	end := 30
	source := Page{Items: deltaItems(30)[24:], History: "h1", ToSeq: &end}
	node.setAnswer(func(context.Context, Params) (any, error) { return source, nil })
	page, takes, _, handled, err := takePage(t.Context(), t, c, map[string]any{"session_id": "s1", "turns": 3})
	if err != nil || !handled || takes != 1 || !reflect.DeepEqual(page.Items, source.Items) {
		t.Fatalf("takes=%d handled=%v err=%v page=%+v", takes, handled, err, page)
	}
	c.history.durableRead = time.Minute
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, takes, _, _, err := takePage(ctx, t, c, map[string]any{"session_id": "s1", "turns": 3}); !errors.Is(err, context.DeadlineExceeded) || takes != 0 {
		t.Fatalf("a reader out of time: takes=%d err=%v", takes, err)
	}
}
