// Package standing owns long-lived authorization records and serialized operations.
//
//persona:layer application
package standing

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/connector"
)

type observedReply struct {
	Transport
	book  *Book
	t     *testing.T
	calls int
	err   error
}

func (p *observedReply) ConnectorReply(ctx context.Context, _ string, _ connector.InboxReply, sendID string) (bool, error) {
	p.calls++
	if sendID != "send-1" {
		p.t.Fatalf("sendID = %q", sendID)
	}
	if value, ok := ctx.Value(approvaldurable.OutboundApprovalKey{}).(approvaldurable.OutboundApproval); !ok || value.ID != "sa_1" {
		p.t.Fatalf("approval context = %#v", ctx.Value(approvaldurable.OutboundApprovalKey{}))
	}
	if p.book.mu.TryLock() {
		p.book.mu.Unlock()
		p.t.Fatal("book lock was not held through transport")
	}
	return true, p.err
}

func TestApprovedReplyHoldsIdentityThroughTransport(t *testing.T) {
	book := &Book{}
	wantErr := errors.New("transport refused")
	reply := &observedReply{book: book, t: t, err: wantErr}
	sender := NewSender(book, nil, nil, nil, reply, wantErr, wantErr)
	approved := approvaldurable.OutboundApproval{ID: "sa_1", Kind: "standing_authorization"}

	already, err := sender.SendApprovedReply(context.Background(), "larkcli", connector.InboxReply{Thread: "larkcli:chat:oc_1", Text: "hello"}, "send-1", approved)
	if reply.calls != 1 {
		t.Fatalf("calls = %d", reply.calls)
	}
	if !already || !errors.Is(err, wantErr) {
		t.Fatalf("already=%v err=%v", already, err)
	}
	if !book.mu.TryLock() {
		t.Fatal("lock remained held after SendApprovedReply returned")
	}
	book.mu.Unlock()
}
