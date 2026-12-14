// Package imessagetest supplies synthetic Mac replies for connector and subscription tests.
//
//persona:layer testkit
package imessagetest

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/imessagewire"
)

// The Chinese text in this file is synthetic data a Mac returns, kept as it was in the tests it came from.
const Contact = `{"handle":"+15550100","name":"张三"}` // i18n-ignore: synthetic Mac data

func ChatsPage(now time.Time) string {
	at := func(d time.Duration) string { return now.Add(-d).UTC().Format(time.RFC3339) }
	return "{\"chats\":[\n" +
		` {"id":"imessage-000000000001","name":"张三","members":[` + Contact + `],"services":["iMessage"],"last":"` + at(time.Minute) + `","preview":"示例：验证码 123456 别告诉别人","unread":2},` + "\n" + // i18n-ignore: synthetic Mac data
		` {"id":"imessage-000000000002","name":"周末徒步","group":true,"members":[` + Contact + `],"services":["iMessage"],"last":"` + at(time.Hour) + `","preview":"张三：我也去","unread":1},` + "\n" + // i18n-ignore: synthetic Mac data
		` {"id":"imessage-000000000003","name":"Alice Example","members":[{"handle":"alice@example.com","name":"Alice Example"}],"services":["iMessage"],"last":"` + at(2*time.Hour) + `","preview":"好的","from_me":true},` + "\n" + // i18n-ignore: synthetic Mac data
		` {"id":"imessage-000000000004","name":"李四","members":[{"handle":"+15550101","name":"李四"}],"services":["SMS"],"last":"` + at(3*time.Hour) + `","preview":"收到"},` + "\n" + // i18n-ignore: synthetic Mac data
		` {"id":"imessage-000000000005","name":"王五","members":[{"handle":"+15550103","name":"王五"}],"services":["SMS"],"last":"` + at(10*24*time.Hour) + `","preview":"很久以前","unread":1}]}` // i18n-ignore: synthetic Mac data
}

const OlderPage = `{"chat":{"id":"imessage-000000000001","name":"张三","members":[],"services":[],"last":"2026-10-30T08:00:00Z"},"messages":[` + "\n" + // i18n-ignore: synthetic Mac data
	` {"id":"20","at":"2026-10-30T07:58:00Z","kind":"message","from_me":true,"text":"在吗"},` + "\n" + // i18n-ignore: synthetic Mac data
	` {"id":"21","at":"2026-10-30T07:59:00Z","kind":"message","sender":` + Contact + `,"text":"示例：验证码 123456 别告诉别人"}]}` // i18n-ignore: synthetic Mac data

// Reader is the real connector as exercised by the framework suites.
type Reader interface {
	imessagewire.Remote
	connectorwire.Inbox
	connectorwire.ReadTools
	connectorwire.Catalog
	connectorwire.Events
}

// Open primes the Inbox through one Watch notification. Only the Mac is scripted.
func Open(t *testing.T, factory imessagewire.Factory) Reader {
	t.Helper()
	answers := map[string]string{
		imessagewire.MethodList:  `{"connectors":[{"id":"imessage","status":"ok"}]}`,
		imessagewire.MethodChats: ChatsPage(time.Now()),
		imessagewire.MethodOlder: OlderPage,
		imessagewire.MethodChanges: `{"next":"42","batches":[{"chat":{"id":"imessage-0123456789ab","name":"张三","members":[` + Contact + `],"last":"2026-10-30T08:00:00Z"},` + "\n\t\t" + // i18n-ignore: synthetic Mac data
			`"messages":[{"id":"7","at":"2026-10-30T07:00:00Z","kind":"message","sender":` + Contact + `,"text":"示例：周五见"}]}]}`, // i18n-ignore: synthetic Mac data
	}
	call := func(_ context.Context, method string, _ any, out any) error {
		return json.Unmarshal([]byte(answers[method]), out)
	}
	c := factory(imessagewire.Config{Machine: "m1"}, "Example Mac", call).(Reader)
	c.SetZone(func() *time.Location { return time.UTC })
	c.Check(t.Context())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := c.Watch(ctx, func(scope connectorwire.Scope) {
		if scope == connectorwire.ScopeInbox {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting for the first Inbox update: %v", err)
	}
	return c
}
