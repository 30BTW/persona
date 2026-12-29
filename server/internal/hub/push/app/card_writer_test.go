package app_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/push/app"
)

type blockedCardStore struct {
	deliveryFixture
	started chan struct{}
	release chan struct{}
	active  atomic.Int32
	overlap atomic.Bool
	once    sync.Once
}

func (s *blockedCardStore) AppendCardDelivery(ctx context.Context, manager, key string, a assistantwire.CardAttempt) error {
	if s.active.Add(1) != 1 {
		s.overlap.Store(true)
	}
	defer s.active.Add(-1)
	s.once.Do(func() { close(s.started) })
	select {
	case <-s.release:
		return s.deliveryFixture.AppendCardDelivery(ctx, manager, key, a)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestCardDeliveryQueueFullAndCloseFlush(t *testing.T) {
	store := &blockedCardStore{started: make(chan struct{}), release: make(chan struct{})}
	var messages []string
	w := app.NewCardWriter(store, app.WriteGate{}, func(format string, args ...any) {
		messages = append(messages, fmt.Sprintf(format, args...))
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	defer w.Close(ctx)
	log := w.Log("owner", "occurrence")
	log.Response("apns", 200)
	select {
	case <-store.started:
	case <-ctx.Done():
		t.Fatal("writer never started")
	}

	// A blocked database must not hold device selection, socket results or
	// a concurrent producer, even after the entire waiting queue fills.
	produced := make(chan struct{})
	go func() {
		ws := log.Sockets()
		ws.Queued(true)
		ws.Buffered()
		ws.Save()
		var group sync.WaitGroup
		for range 8 {
			group.Go(func() {
				for range app.CardQueueSize / 8 {
					log.Response("relay", 200)
				}
			})
		}
		group.Wait()
		close(produced)
	}()
	select {
	case <-produced:
	case <-time.After(time.Second):
		close(store.release)
		t.Fatal("a producer waited for the database")
	}
	close(store.release)
	if err := w.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if store.overlap.Load() || len(store.rows) != app.CardQueueSize+1 {
		t.Fatalf("expected one writer and a full drain, got %d attempts", len(store.rows))
	}
	if store.rows[0].Channel != "apns" || store.rows[1].Status != "queued" || store.rows[2].Status != "buffered" {
		t.Fatal("queue did not preserve admission order")
	}
	if len(messages) != 1 || !strings.Contains(messages[0], "dropped 2 attempts") {
		t.Fatalf("unexpected overflow log: %v", messages)
	}
	log.Response("relay", 200)
	if err := w.Close(ctx); err != nil || len(store.rows) != app.CardQueueSize+1 {
		t.Fatal("closed writer accepted another attempt")
	}
}

func TestCardDeliveryCloseCancelsBlockedWrite(t *testing.T) {
	store := &blockedCardStore{started: make(chan struct{}), release: make(chan struct{})}
	w := app.NewCardWriter(store, app.WriteGate{}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	w.Log("owner", "card").Response("apns", 200)
	select {
	case <-store.started:
	case <-ctx.Done():
		t.Fatal("writer never started")
	}
	expired, stop := context.WithCancel(ctx)
	stop()
	if err := w.Close(expired); !errors.Is(err, context.Canceled) {
		t.Fatalf("close = %v", err)
	}
	if err := w.Close(ctx); err != nil || store.active.Load() != 0 || len(store.rows) != 0 {
		t.Fatal("worker survived shutdown")
	}
}

func TestCardDeliveryResumeAndConcurrentClose(t *testing.T) {
	var paused atomic.Bool
	paused.Store(true)
	rejected := make(chan struct{})
	var released atomic.Int32
	gate := app.NewWriteGate(nil, func(func()) bool {
		if paused.Load() {
			close(rejected)
			return false
		}
		return true
	}, func() { released.Add(1) })
	store := &deliveryFixture{}
	w := app.NewCardWriter(store, gate, nil)
	log := w.Log("owner", "card")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	log.Response("relay", 410)
	select {
	case <-rejected:
	case <-ctx.Done():
		t.Fatal("writer did not observe the pause")
	}
	paused.Store(false)
	w.Resume()
	var group sync.WaitGroup
	for range 16 {
		group.Go(func() { log.Response("apns", 200) })
		group.Go(func() {
			if err := w.Close(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	if len(store.rows) == 0 || store.rows[0].ErrorCode != "http_410" || int(released.Load()) != len(store.rows) {
		t.Fatalf("resume lost the accepted row or leaked a write turn: %v", store.rows)
	}
}
