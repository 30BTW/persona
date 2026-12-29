//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestChannelNewSaveFailurePreservesThread(t *testing.T) {
	s, f, sent := threadsChannelService(t, true)
	const thread = "oc_group:omt_topic"
	s.seedThreadBinding("examplechat", thread, "server", "existing")
	s.store().(*memStore).FailPuts(errors.New("synthetic thread reset write failure"))

	ctx := context.Background()
	message := channel.Message{Owner: new(true), ID: "reset", Thread: thread, Text: "/new next message"}
	binding, _, err := s.threadBindingForTest(ctx, "examplechat", message)
	if err != nil {
		t.Fatal(err)
	}
	if run, err := s.receiveChannelMessage(ctx, binding, message, "", nil); run != nil || err == nil || f.sent() != 0 {
		t.Fatalf("failed reset forwarded follow-up text: run=%+v err=%v", run, err)
	}
	if got := boundThread(s, thread); got != "existing" {
		t.Fatalf("failed reset changed thread binding to %q", got)
	}
	if want := i18n.T(s.botLang(ctx), "http-status.unavailable"); len(*sent) != 1 || (*sent)[0]["text"] != want {
		t.Fatalf("replies = %+v, want one reply %q", *sent, want)
	}
}
