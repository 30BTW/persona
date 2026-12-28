package eventbus

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestAckGapPrunesAcknowledgedTopicsAndPreventsRevokedLeak(t *testing.T) {
	all := HostTopics()
	if len(all) < 2 {
		t.Fatalf("need at least 2 host topics, got %v", all)
	}
	topicA, topicB := all[0], all[1]

	t.Run("widened gap with revoked topic does not emit false event.gap via stale acked topic", func(t *testing.T) {
		store := NewMemoryStore()
		var revokeB atomic.Bool
		inFirstEvent := make(chan struct{})
		releaseFirstEvent := make(chan struct{})
		inFirstGap := make(chan struct{})
		releaseFirstGap := make(chan struct{})
		var event1Gate, gap1Gate atomic.Bool

		rec := &recorder{}
		rec.notify = func(ctx context.Context, event string, params map[string]any) error {
			if event == eventName(topicA) && event1Gate.CompareAndSwap(false, true) {
				close(inFirstEvent)
				<-releaseFirstEvent
			}
			if event == "event.gap" && gap1Gate.CompareAndSwap(false, true) {
				close(inFirstGap)
				<-releaseFirstGap
			}
			return nil
		}

		bus := New(store)
		defer bus.Close()

		sub := durableSubscriber("sub-prune-revoke", "ext", []string{topicA, topicB}, rec).
			WithQueue(1).
			WithGuard(func(topic string) error {
				if topic == topicB && revokeB.Load() {
					return ErrRevoked
				}
				return nil
			})
		if err := bus.Subscribe(context.Background(), sub); err != nil {
			t.Fatal(err)
		}

		// Seq 1 (topicA) becomes in-flight; seq 2 (topicA) overflows immediately because queue=1 is full with inflight.
		bus.Publish(topicA, map[string]any{"n": 1})
		<-inFirstEvent
		bus.Publish(topicA, map[string]any{"n": 2})

		// Let seq 1 complete so worker begins delivering event.gap(2..2, topics=[topicA]).
		close(releaseFirstEvent)
		<-inFirstGap

		// While event.gap(2..2) is in flight, overflow seq 3 (topicB) into the gap (seq 4 stays pending in queue=1)
		// and revoke topicB before event.gap(2..2) finishes.
		revokeB.Store(true)
		bus.Publish(topicB, map[string]any{"n": 3})
		bus.Publish(topicB, map[string]any{"n": 4})

		close(releaseFirstGap)

		// Wait until seq 4 is dropped and offset reaches 4.
		waitFor(t, "offset reaches 4", func() bool {
			return delivered(t, store, "sub-prune-revoke") >= 4
		})

		var gaps []captured
		for _, ev := range rec.snapshot() {
			if ev.event == "event.gap" {
				gaps = append(gaps, ev)
			}
		}
		if len(gaps) != 1 {
			t.Fatalf("expected exactly 1 event.gap (for seq 2), got %d: %+v", len(gaps), gaps)
		}
	})

	t.Run("widened gap reports only topics still dropped in unacknowledged suffix", func(t *testing.T) {
		store := NewMemoryStore()
		inFirstEvent := make(chan struct{})
		releaseFirstEvent := make(chan struct{})
		inFirstGap := make(chan struct{})
		releaseFirstGap := make(chan struct{})
		var event1Gate, gap1Gate atomic.Bool

		rec := &recorder{}
		rec.notify = func(ctx context.Context, event string, params map[string]any) error {
			if event == eventName(topicA) && event1Gate.CompareAndSwap(false, true) {
				close(inFirstEvent)
				<-releaseFirstEvent
			}
			if event == "event.gap" && gap1Gate.CompareAndSwap(false, true) {
				close(inFirstGap)
				<-releaseFirstGap
			}
			return nil
		}

		bus := New(store)
		defer bus.Close()

		sub := durableSubscriber("sub-prune-topics", "ext", []string{topicA, topicB}, rec).WithQueue(1)
		if err := bus.Subscribe(context.Background(), sub); err != nil {
			t.Fatal(err)
		}

		bus.Publish(topicA, map[string]any{"n": 1})
		<-inFirstEvent
		bus.Publish(topicA, map[string]any{"n": 2})

		close(releaseFirstEvent)
		<-inFirstGap

		bus.Publish(topicB, map[string]any{"n": 3})
		bus.Publish(topicB, map[string]any{"n": 4})
		close(releaseFirstGap)

		waitFor(t, "offset reaches 4", func() bool {
			return delivered(t, store, "sub-prune-topics") >= 4
		})

		var gaps []captured
		for _, ev := range rec.snapshot() {
			if ev.event == "event.gap" {
				gaps = append(gaps, ev)
			}
		}
		if len(gaps) != 2 {
			t.Fatalf("expected 2 event.gap deliveries, got %d: %+v", len(gaps), gaps)
		}
		topics2, _ := gaps[1].params["topics"].([]string)
		if !slices.Equal(topics2, []string{topicB}) {
			t.Fatalf("second event.gap topics = %v, want [%s]", topics2, topicB)
		}
	})

	t.Run("restored unknown-topic gap clears unknownTopics once acknowledged", func(t *testing.T) {
		s := &subscription{
			cfg: Subscriber{
				topics: []string{topicA, topicB},
				guard: func(topic string) error {
					if topic == topicB {
						return ErrRevoked
					}
					return nil
				},
			},
			capacity: 1,
		}
		s.restore(Subscription{nextSeq: 4, delivered: 0, floor: 3})
		if s.gap == nil || !s.gap.unknownTopics {
			t.Fatalf("expected restored unknown-topic gap, got %+v", s.gap)
		}
		s.recordDropLocked(Record{seq: 4, topic: topicB, at: time.Now()})
		s.ackGap(3)
		if s.gap == nil || s.gap.from != 4 || s.gap.to != 4 {
			t.Fatalf("gap after ackGap(3) = %+v, want 4..4", s.gap)
		}
		if s.gap.unknownTopics {
			t.Fatalf("ackGap(3) left stale unknownTopics=true for gap 4..4")
		}
		b := New(NewMemoryStore())
		defer b.Close()
		if topics, allowed := b.gapTopicsAllowed(s, s.gap); allowed || len(topics) != 0 {
			t.Fatalf("gapTopicsAllowed = (%v, %v), want (nil, false) for revoked topicB", topics, allowed)
		}
	})
}

func TestRapidAckGapPrunesTopicsAgainstSequenceOracle(t *testing.T) {
	all := HostTopics()
	if len(all) < 2 {
		t.Skip("need at least 2 host topics")
	}
	choices := []string{"", all[0], all[1]}
	rapid.Check(t, func(rt *rapid.T) {
		s := &subscription{capacity: 1}
		dropped := map[uint64]string{}
		var next uint64 = 1
		steps := rapid.IntRange(1, 30).Draw(rt, "steps")
		for range steps {
			if rapid.Bool().Draw(rt, "drop") || s.gap == nil {
				topic := rapid.SampledFrom(choices).Draw(rt, "topic")
				s.recordDropLocked(Record{seq: next, topic: topic})
				dropped[next] = topic
				next++
			} else {
				ackTo := rapid.Uint64Range(s.gap.from, s.gap.to).Draw(rt, "ackTo")
				s.ackGap(ackTo)
				for seq := range dropped {
					if seq <= ackTo {
						delete(dropped, seq)
					}
				}
			}

			if len(dropped) == 0 {
				if s.gap != nil {
					rt.Fatalf("expected nil gap when all drops acknowledged, got %+v", s.gap)
				}
				continue
			}
			if s.gap == nil {
				rt.Fatalf("expected non-nil gap for remaining drops %v", dropped)
			}
			wantTopics := map[string]bool{}
			wantUnknown := false
			for _, topic := range dropped {
				if topic == "" {
					wantUnknown = true
				} else {
					wantTopics[topic] = true
				}
			}
			if s.gap.unknownTopics != wantUnknown {
				rt.Fatalf("unknownTopics = %v, want %v (dropped=%v gap=%+v)", s.gap.unknownTopics, wantUnknown, dropped, s.gap)
			}
			gotTopics := map[string]bool{}
			for _, topic := range s.gap.topics {
				gotTopics[topic] = true
			}
			if len(gotTopics) != len(wantTopics) {
				rt.Fatalf("gap.topics = %v, want keys of %v (dropped=%v)", s.gap.topics, wantTopics, dropped)
			}
			for topic := range wantTopics {
				if !gotTopics[topic] {
					rt.Fatalf("missing topic %q in gap.topics %v (dropped=%v)", topic, s.gap.topics, dropped)
				}
			}
		}
	})
}
