package node

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAskOnceHubUnavailableIsNodeGoneOnlyForResumableCard(t *testing.T) {
	for _, tc := range []struct {
		name      string
		resumable bool
		wantGone  bool
	}{
		{name: "resumable hub_away", resumable: true, wantGone: true},
		{name: "non-resumable hub_away", resumable: false, wantGone: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, hub := runtimeNode(t)
			hub.mu.Lock()
			hub.resolveErr = func(proto.Interaction) error {
				return &rpc.Error{Code: nodeproto.ErrHubAway, Message: "the manager cannot reach the hub now"}
			}
			hub.mu.Unlock()

			ix := proto.Interaction{Resumable: tc.resumable, ExpiresAt: time.Now().Add(time.Minute)}
			_, ok, err := n.askOnce(context.Background(), ix)
			if ok {
				t.Fatal("a failed hub call must not answer the interaction")
			}
			if got := errors.Is(err, errNodeGone); got != tc.wantGone {
				t.Fatalf("errNodeGone = %v (%v), want %v", got, err, tc.wantGone)
			}
		})
	}
}

func TestHubAskUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "rpc closed", err: rpc.ErrClosed, want: true},
		{name: "dropped after send", err: rpc.ErrDropped, want: true},
		{name: "eof", err: io.EOF, want: true},
		{name: "unexpected eof", err: io.ErrUnexpectedEOF, want: true},
		{name: "closed pipe", err: io.ErrClosedPipe, want: true},
		{name: "closed network connection", err: net.ErrClosed, want: true},
		{name: "manager cannot reach hub", err: &rpc.Error{Code: nodeproto.ErrHubAway, Message: "hub away"}, want: true},
		{name: "hub stopping", err: &rpc.Error{Code: "hub_stopping", Message: "hub stopping"}, want: true},
		{name: "hub state loading", err: &rpc.Error{Code: "state_loading", Message: "loading"}, want: true},
		{name: "temporarily unavailable", err: &rpc.Error{Code: "unavailable", Message: "unavailable"}, want: true},
		{name: "wrapped transport error", err: errors.Join(errors.New("interaction.create"), io.EOF), want: true},
		{name: "bad request", err: &rpc.Error{Code: "bad_request", Message: "bad interaction"}, want: false},
		{name: "deadline", err: context.DeadlineExceeded, want: false},
		{name: "caller canceled", err: context.Canceled, want: false},
		{name: "ordinary failure", err: errors.New("decode failed"), want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := hubAskUnavailable(tc.err); got != tc.want {
				t.Fatalf("hubAskUnavailable(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestAskOnceWithoutHubKeepsResumableCardAlive(t *testing.T) {
	n := &Node{}
	for _, tc := range []struct {
		name      string
		resumable bool
		wantGone  bool
	}{
		{name: "resumable", resumable: true, wantGone: true},
		{name: "no stable id", resumable: false, wantGone: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ok, err := n.askOnce(context.Background(), proto.Interaction{Resumable: tc.resumable})
			if ok {
				t.Fatal("a missing hub must not answer the interaction")
			}
			if got := errors.Is(err, errNodeGone); got != tc.wantGone {
				t.Fatalf("errNodeGone = %v (%v), want %v", got, err, tc.wantGone)
			}
		})
	}
}
