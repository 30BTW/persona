// Package inboxjobtest runs the extension's Inbox collection beside another one over a made-up Lark account, which a fake
// lark-cli serves, and compares what they read, keep and hand over.
//
//persona:layer testkit
package inboxjobtest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/inboxjob"
	"github.com/nwverse/persona/server/extensions/lark/inboxread"
	"github.com/nwverse/persona/server/extensions/lark/syncstore/syncstoretest"
	"pgregory.net/rapid"
)

const (
	Group  = "oc_example_group"
	Direct = "oc_example_dm"

	me   = "ou_example_user"
	peer = "ou_example_peer"
	doc  = "https://example.feishu.cn/docx/doc_example"
)

// The fake answers each command from a file of its own, and fails the way lark-cli does when there is none.
const script = `#!/bin/sh
d='%s'
printf '%%s\n' "$*" >> "$d/calls"
[ "$1" = --profile ] && shift 2
case "$1 $2 $*" in
  "auth "*) f=auth ;;
  "api "*/bot/v3/info*) f=bot ;;
  "im +messages-search "*--sender*) f=seed ;;
  "im +messages-search "*--page-token*) f=search2 ;;
  "im +messages-search "*) f=search ;;
  "im +chat-list "*) f=chats ;;
  "im chats "*) f=chat-$5 ;;
  "im +chat-messages-list "*|"im +threads-messages-list "*) f=history-$4 ;;
  "drive +inspect "*) f=inspect ;;
  "drive +list-comments "*) f=comments ;;
  "drive metas "*) f=metas ;;
  *) f=empty ;;
esac
[ -e "$d/$f" ] && exec cat "$d/$f"
echo '{"ok":false,"error":{"type":"api","message":"unavailable"}}' >&2
exit 3
`

// World is the account. Set a message or comment, then Publish.
type World struct {
	t        testing.TB
	dir      string
	CLI      string
	Now      time.Time
	messages []map[string]any
	comments []map[string]any
	Down     bool // searches fail
	Paged    bool // a search has a second page
}

func NewWorld(t testing.TB, dir string) *World {
	w := &World{t: t, dir: dir, CLI: filepath.Join(dir, "lark-cli"), Now: time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)}
	if err := os.WriteFile(w.CLI, fmt.Appendf(nil, script, dir), 0o700); err != nil {
		t.Fatal(err)
	}
	w.SignIn(me)
	w.answer("bot", map[string]any{"open_id": "ou_example_bot"})
	w.answer("empty", map[string]any{"items": []any{}, "messages": []any{}, "results": []any{}, "has_more": false})
	w.answer("seed", map[string]any{"messages": []any{}, "has_more": false})
	w.answer("chats", map[string]any{"chats": []any{map[string]any{"chat_id": Direct, "name": "Example Peer", "chat_mode": "p2p", "p2p_target_type": "user", "p2p_target_id": peer}}})
	w.answer("chat-"+Direct, map[string]any{"chat_mode": "p2p"})
	w.answer("chat-"+Group, map[string]any{"chat_mode": "group", "name": "Example Group"})
	w.answer("inspect", map[string]any{"url": doc, "canonical_url": doc, "file_token": "doc_example", "file_type": "docx", "title": "Example design document"})
	w.answer("metas", map[string]any{"metas": []any{map[string]any{"doc_token": "doc_example", "owner_id": "ou_example_other"}}})
	w.Publish()
	return w
}

// SignIn makes somebody the user of lark-cli, whom nobody has written to yet. An empty ID signs out.
func (w *World) SignIn(openID string) {
	w.messages, w.comments = nil, nil
	user := map[string]any{"status": "not_logged_in", "tokenStatus": "missing"}
	if openID != "" {
		user = map[string]any{"status": "ready", "available": true, "openId": openID, "userName": "Example User", "tokenStatus": "valid",
			"scope": "im:message:readonly search:message search:docs:read docs:document.comment:read", "expiresAt": "2031-01-01T00:00:00Z", "refreshExpiresAt": "2031-02-01T00:00:00Z"}
	}
	w.put("auth", map[string]any{"appId": "cli_example", "brand": "lark", "identity": "user", "identities": map[string]any{"user": user}})
}

func (w *World) put(name string, v any) {
	raw, err := json.Marshal(v)
	if err == nil {
		err = os.WriteFile(filepath.Join(w.dir, name), raw, 0o600)
	}
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *World) answer(name string, data any) { w.put(name, map[string]any{"ok": true, "data": data}) }

// Say adds a message said ago. In a group it can mention the owner, and be in a topic.
func (w *World) Say(chat, from, text, topic string, mention bool, ago time.Duration) {
	m := map[string]any{"message_id": fmt.Sprintf("om_%d", len(w.messages)), "msg_type": "text", "create_time": w.Now.Add(-ago).Format(time.RFC3339),
		"sender": map[string]any{"id": from, "sender_type": "user", "name": from}, "content": fmt.Sprintf("{\"text\":%q}", text), "chat_id": chat, "chat_type": "p2p", "chat_name": "Example Peer"}
	if chat != Direct {
		m["chat_type"], m["chat_name"] = "group", "Example Group"
	}
	if topic != "" {
		m["thread_id"] = topic
	}
	if mention {
		m["mentions"] = []any{map[string]any{"id": me, "id_type": "open_id", "key": "@_user_1", "name": "Example User"}}
	}
	w.messages = append(w.messages, m)
}

// Comment adds a comment that mentions the owner, or a reply to the last one.
func (w *World) Comment(from string, reply bool) {
	at := w.Now.Format(time.RFC3339)
	said := map[string]any{"user_id": from, "create_time": at, "content": map[string]any{"elements": []any{
		map[string]any{"type": "text_run", "text": "Please review"}, map[string]any{"type": "mention", "mention_user": map[string]any{"open_id": me}}}}}
	if reply && len(w.comments) > 0 {
		last := w.comments[len(w.comments)-1]
		list := last["reply_list"].(map[string]any)
		said["reply_id"] = fmt.Sprintf("%s_%d", last["comment_id"], len(list["replies"].([]any)))
		list["replies"], last["update_time"] = append(list["replies"].([]any), said), at
		return
	}
	id := fmt.Sprintf("comment_%d", len(w.comments))
	said["reply_id"] = id + "_0"
	w.comments = append(w.comments, map[string]any{"comment_id": id, "create_time": at, "update_time": at, "is_solved": false, "quote": "The checklist", "user_id": from,
		"reply_list": map[string]any{"replies": []any{said}, "has_more": false}})
}

// Edit changes the last reply of the comment n, or the comment itself while it has none.
func (w *World) Edit(n int) {
	if n >= len(w.comments) {
		return
	}
	replies := w.comments[n]["reply_list"].(map[string]any)["replies"].([]any)
	replies[len(replies)-1].(map[string]any)["update_time"] = w.Now.Format(time.RFC3339)
}

// Publish makes the account as it is now what lark-cli answers.
func (w *World) Publish() {
	histories := map[string][]any{Direct: {}, Group: {}}
	var found []any
	for _, m := range slices.Backward(w.messages) { // newest first
		found = append(found, m)
		at := m["chat_id"].(string)
		if topic, ok := m["thread_id"].(string); ok {
			at = topic
		}
		histories[at] = append(histories[at], m)
	}
	for at, messages := range histories {
		w.answer("history-"+at, map[string]any{"messages": messages, "has_more": false})
	}
	half := len(found)
	if w.Paged {
		half /= 2
	}
	w.answer("search", map[string]any{"messages": found[:half], "has_more": w.Paged, "page_token": "page-two"})
	w.answer("search2", map[string]any{"messages": found[half:], "has_more": false})
	w.answer("comments", map[string]any{"items": w.comments, "has_more": false})
	if w.Down {
		_ = os.Remove(filepath.Join(w.dir, "search"))
	}
}

// Calls are the commands run since the last time, without the profile.
func (w *World) Calls() []string {
	raw, err := os.ReadFile(filepath.Join(w.dir, "calls"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		w.t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(w.dir, "calls"))
	return strings.FieldsFunc(strings.ReplaceAll(string(raw), "--profile example ", ""), func(r rune) bool { return r == '\n' })
}

// Config is the host's settings for the world: everything the collection can read is on.
func (w *World) Config() inboxjob.Config {
	return inboxjob.Config{CLI: w.CLI, Profile: "example", Lang: "en", Prefer: "cli",
		Options: inboxread.InboxOptions{Documents: []string{doc}, InboxAllChats: []string{Group}}}
}

// Settings is a collector's store in memory, as the host keeps its settings.
type Settings map[string]json.RawMessage

func (s Settings) Setting(_ context.Context, key string, out any) (bool, error) {
	raw, ok := s[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (s Settings) PutSetting(_ context.Context, key string, value any) (err error) {
	s[key], err = json.Marshal(value)
	return err
}

// Host is the extension's host: its records, and what it was told.
type Host struct {
	*syncstoretest.Records
	Told int
}

func NewHost() *Host { return &Host{Records: syncstoretest.New([]string{inboxjob.Collection})} }

func (h *Host) ConnectorChanged(contribution, scope string) error {
	if contribution != inboxjob.ConnectorID || scope != wire.ConnectorScopeInbox {
		return fmt.Errorf("told of %s %s", contribution, scope)
	}
	h.Told++
	return nil
}

// Configure writes the config as the host will.
func (h *Host) Configure(cfg inboxjob.Config) {
	raw, err := json.Marshal(cfg)
	if err != nil {
		panic(err)
	}
	h.Put(inboxjob.Collection, "config", raw)
}

// Saved is a value the job keeps ("things", "progress") for the accounts it has had, one after another.
func (h *Host) Saved(name string) (doc []byte) {
	for _, key := range slices.Sorted(maps.Keys(h.Colls[inboxjob.Collection])) {
		if strings.HasPrefix(key, name+"/") {
			data, _ := base64.StdEncoding.DecodeString(h.Colls[inboxjob.Collection][key].DataB64)
			doc = append(doc, data...)
		}
	}
	return doc
}

// Start is a new process of the extension over h.
func (h *Host) Start(now func() time.Time) *inboxjob.Job {
	job := inboxjob.New(now)
	job.Use(h)
	return job
}

// Collect asks the job for its things the way the host does.
func Collect(ctx context.Context, job *inboxjob.Job) ([]wire.ConnectorInboxThing, error) {
	answer, err := job.Handler()(ctx, "inbox.collect", json.RawMessage(`{"contribution":"`+inboxjob.ConnectorID+`"}`))
	if err != nil {
		return nil, err
	}
	return answer.(wire.ConnectorCollectResult).Things, nil
}

// Other is the collection to compare with: a connector over its settings.
type Other interface {
	SetOptions(json.RawMessage) error
	Poll(context.Context) (bool, error)
}

// Parity drives both with the same account, clock and settings, and requires after every round that they made the same
// chat reads, hand over the same things and keep the same things and progress. start gives the other side a new process
// over its settings, and things what that hands over. hub makes of the extension's things what the hub does.
func Parity[T any](t *testing.T, start func(w *World, now func() time.Time, store Settings) Other, things func(Other) ([]T, error),
	hub func([]wire.ConnectorInboxThing, error) ([]T, error)) {
	root := t.TempDir()
	run := 0
	rapid.Check(t, func(rt *rapid.T) {
		run++
		dir := filepath.Join(root, fmt.Sprint(run))
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		w := NewWorld(t, dir)
		now := func() time.Time { return w.Now }
		cfg, host, store := w.Config(), NewHost(), Settings{}
		host.Configure(cfg)
		begin := func() Other {
			other := start(w, now, store)
			options, _ := json.Marshal(cfg.Options)
			if err := other.SetOptions(options); err != nil {
				rt.Fatal(err)
			}
			return other
		}
		job, other := host.Start(now), begin()
		var log []string
		for range rapid.IntRange(1, 5).Draw(rt, "rounds") {
			for range rapid.IntRange(0, 3).Draw(rt, "events") {
				from := rapid.SampledFrom([]string{peer, peer, me}).Draw(rt, "from")
				ago := time.Duration(rapid.IntRange(0, 30).Draw(rt, "ago")) * time.Minute
				event := rapid.SampledFrom([]string{"direct", "group", "topic", "comment", "reply", "edit", "hide", "restart", "down", "paged"}).Draw(rt, "event")
				log = append(log, event)
				switch event {
				case "direct":
					w.Say(Direct, from, "Direct question", "", false, ago)
				case "group":
					w.Say(Group, from, "Please review this", "", rapid.Bool().Draw(rt, "mention"), ago)
				case "topic":
					w.Say(Group, from, "In the topic", "omt_topic", rapid.Bool().Draw(rt, "mention"), ago)
				case "comment", "reply":
					w.Comment(from, event == "reply")
				case "edit":
					w.Edit(rapid.IntRange(0, 2).Draw(rt, "comment"))
				case "hide":
					hidden := rapid.SampledFrom([]string{"nothing", "group", "direct"}).Draw(rt, "hidden")
					cfg.Options.InboxExcludeDirectChats = hidden == "direct"
					cfg.Options.InboxExcludeChats = nil
					if hidden == "group" {
						cfg.Options.InboxExcludeChats = []string{Group}
					}
					host.Configure(cfg) // new settings are a new collector in the extension, so the other one begins again too
					other = begin()
				case "restart":
					job, other = host.Start(now), begin()
				case "down":
					w.Down = !w.Down
				case "paged":
					w.Paged = !w.Paged
				}
			}
			w.Publish()
			w.Calls()
			_, wantErr := other.Poll(ctx)
			wantCalls := chatReads(w.Calls())
			err := job.Round(ctx)
			calls := chatReads(w.Calls())
			log = append(log, fmt.Sprintf("round at %s: %v", w.Now.Format(time.TimeOnly), wantErr))
			if (err == nil) != (wantErr == nil) || !slices.Equal(calls, wantCalls) {
				rt.Fatalf("%q\nthe extension read (%v)\n%s\nwant (%v)\n%s", log, err, strings.Join(calls, "\n"), wantErr, strings.Join(wantCalls, "\n"))
			}
			theirs, wantErr := things(other)
			ours, err := hub(Collect(ctx, job))
			if err := errors.Join(err, wantErr); err != nil {
				rt.Fatal(err)
			}
			got, _ := json.Marshal(ours)
			want, _ := json.Marshal(theirs)
			for _, pair := range [][3]string{{"things", string(got), string(want)},
				{"kept things", string(host.Saved("things")), string(store[inboxread.ThingsKey])},
				{"kept progress", string(host.Saved("progress")), string(store[inboxread.ProgressKey])}} {
				a, b := values(rt, pair[1]), values(rt, pair[2])
				for i := range min(len(a), len(b)) {
					if a[i] != b[i] {
						rt.Fatalf("%q\nthe extension's %s: line %d is\n%s\nwant\n%s", log, pair[0], i, a[i], b[i])
					}
				}
				if len(a) != len(b) {
					rt.Fatalf("%q\nthe extension's %s are\n%s\nwant\n%s", log, pair[0], a, b)
				}
			}
			w.Now = w.Now.Add(time.Duration(rapid.IntRange(1, 20).Draw(rt, "wait")) * time.Minute)
		}
	})
}

// values are the lines of a JSON document without its key order; nothing, null and an empty list are the same.
func values(rt *rapid.T, doc string) []string {
	var v any
	if doc != "" {
		if err := json.Unmarshal([]byte(doc), &v); err != nil {
			rt.Fatal(err)
		}
	}
	if list, ok := v.([]any); ok && len(list) == 0 {
		v = nil
	}
	out, _ := json.MarshalIndent(v, "", " ")
	return strings.Split(string(out), "\n")
}

// chatReads leaves out what a new process or new settings look up again: who is signed in, and the watched documents.
func chatReads(calls []string) []string {
	return slices.DeleteFunc(calls, func(call string) bool { return !strings.HasPrefix(call, "im ") })
}
