package inboxread

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestReplyVisibilityOptionsRoundTrip(t *testing.T) {
	c := testCollector(t, "success")
	setReplyVisibility(t, c, `{"inbox_exclude_chats":["oc_example_dm"],"inbox_exclude_direct_chats":true}`)
	var options InboxOptions
	if err := json.Unmarshal(c.Options(), &options); err != nil {
		t.Fatal(err)
	}
	if len(options.InboxExcludeChats) != 1 || options.InboxExcludeChats[0] != "oc_example_dm" || !options.InboxExcludeDirectChats {
		t.Fatalf("visibility options did not round-trip: %+v", options)
	}
	if err := c.SetOptions(json.RawMessage(`{"inbox_exclude_chats":["duplicate","duplicate"]}`)); err == nil {
		t.Fatal("duplicate excluded chat ids were accepted")
	}
}

func TestReplyVisibilityDirectSweepAndSearch(t *testing.T) {
	t.Run("explicit list skips direct history body", func(t *testing.T) {
		log := t.TempDir() + "/calls.log"
		t.Setenv("LARKCLI_FAKE_LOG", log)
		c := testCollector(t, "inbox_lag")
		setReplyVisibility(t, c, `{"inbox_exclude_chats":["oc_lag_dm"]}`)
		messages, err := c.sweepDirectChats(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(messages)
		if strings.Contains(string(raw), "oc_lag_dm") {
			t.Fatalf("excluded direct history was returned: %s", raw)
		}
		calls := fakeReplyCalls(t, log)
		for _, line := range strings.Split(calls, "\n") {
			if strings.Contains(line, "+chat-messages-list") && strings.Contains(line, "oc_lag_dm") {
				t.Fatalf("excluded direct history had a body read: %s", calls)
			}
		}
	})

	t.Run("all direct switch skips the sweep entirely", func(t *testing.T) {
		log := t.TempDir() + "/calls.log"
		t.Setenv("LARKCLI_FAKE_LOG", log)
		c := testCollector(t, "inbox_lag")
		setReplyVisibility(t, c, `{"inbox_exclude_direct_chats":true}`)
		messages, err := c.sweepDirectChats(context.Background())
		if err != nil || len(messages) != 0 {
			t.Fatalf("all-direct sweep = %+v, %v", messages, err)
		}
		if calls := fakeReplyCalls(t, log); calls != "" {
			t.Fatalf("all-direct sweep made downstream calls: %s", calls)
		}
	})

	for _, tc := range []struct {
		name string
		cfg  string
		want bool
	}{
		{name: "default keeps direct chats", cfg: `{}`, want: true},
		{name: "explicit list filters search", cfg: `{"inbox_exclude_chats":["oc_example_dm"]}`},
		{name: "all direct filters search", cfg: `{"inbox_exclude_direct_chats":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testCollector(t, "inbox_p2p")
			setReplyVisibility(t, c, tc.cfg)
			if _, err := c.pollChat(context.Background()); err != nil {
				t.Fatal(err)
			}
			things, err := c.Collect(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(things)
			visible := strings.Contains(string(raw), "Direct question")
			if visible != tc.want {
				t.Fatalf("direct-chat visibility = %v, want %v: %s", visible, tc.want, raw)
			}
		})
	}
}

func TestReplyVisibilityPollSkipsBodySearch(t *testing.T) {
	for _, tc := range []struct {
		name       string
		cfg        string
		wantSearch bool
	}{
		{name: "legacy configuration keeps search", cfg: `{}`, wantSearch: true},
		{name: "explicit list disables body-returning search", cfg: `{"inbox_exclude_chats":["oc_example_dm"]}`},
		{name: "all-direct switch disables body-returning search", cfg: `{"inbox_exclude_direct_chats":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := t.TempDir() + "/calls.log"
			t.Setenv("LARKCLI_FAKE_LOG", log)
			c := testCollector(t, "inbox_p2p")
			setReplyVisibility(t, c, tc.cfg)
			if _, err := c.pollChat(context.Background()); err != nil {
				t.Fatal(err)
			}
			calls := fakeReplyCalls(t, log)
			if got := strings.Contains(calls, "+messages-search"); got != tc.wantSearch {
				t.Fatalf("body-returning search called=%v, want %v: %s", got, tc.wantSearch, calls)
			}
		})
	}
}

func TestReplyVisibilityPollPreservesLegacySearchState(t *testing.T) {
	c := testCollector(t, "inbox_p2p")
	c.inboxState.PageToken = "saved-search-page"
	c.inboxState.TopicsSeeded = false
	setReplyVisibility(t, c, `{"inbox_exclude_chats":["oc_example_dm"]}`)
	if _, err := c.pollChat(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c.inboxState.PageToken != "saved-search-page" || c.inboxState.TopicsSeeded {
		t.Fatalf("visibility-only round changed legacy search progress: %+v", c.inboxState)
	}
	setReplyVisibility(t, c, `{}`)
	if _, err := c.pollChat(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !c.inboxState.TopicsSeeded {
		t.Fatal("legacy polling never performed its historical topic seed after visibility was disabled")
	}
}

func TestReplyVisibilityFiltersRetainedThings(t *testing.T) {
	c := testCollector(t, "success")
	c.inboxCollecting = true
	c.inboxThings = map[string]wire.ConnectorInboxThing{
		"private": {Thread: "private", Kind: "dm", Context: "SECRET-DM", Tags: []wire.ConnectorTag{{Key: tagChat, Value: "oc_example_dm"}}},
		"group":   {Thread: "group", Kind: "group", Context: "ORDINARY-OK", Tags: []wire.ConnectorTag{{Key: tagChat, Value: "oc_example_group"}}},
	}
	setReplyVisibility(t, c, `{"inbox_exclude_chats":["oc_example_dm"]}`)
	things, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(things)
	if strings.Contains(string(raw), "SECRET-DM") || !strings.Contains(string(raw), "ORDINARY-OK") {
		t.Fatalf("retained things were not filtered: %s", raw)
	}
}
