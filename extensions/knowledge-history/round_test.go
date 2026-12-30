package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func TestStandaloneDriverWithoutPressureProviderDegradesSafely(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	x := &exchange{ctx: ctx, cancel: cancel, out: make(chan operation, 1), in: make(chan answer, 1)}
	r := &remote{x: x}
	d := r.driver()
	if d.pressureProbe == nil {
		t.Fatal("missing host pressure sampling")
	}
	if d.cursorBatchLimit != defaultCursorBatchLimit {
		t.Fatal(d.cursorBatchLimit)
	}
}
func TestRoundProtocol(t *testing.T) {
	mux := program(t.Context()).HTTP
	post := func(input string, want int) operation {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/step", strings.NewReader(input)))
		if w.Code != want {
			t.Fatalf("status %d want %d", w.Code, want)
		}
		var op operation
		if want == 200 && json.Unmarshal(w.Body.Bytes(), &op) != nil {
			t.Fatal(w.Body.String())
		}
		return op
	}
	probe := `{"v":2,"round":"r","seq":0,"kind":"probe"}`
	if op := post(probe, 200); op.Op != "done" {
		t.Fatal(op)
	}
	for _, bad := range []string{probe + probe, strings.Replace(probe, "round", "Round", 1), strings.Replace(probe, `"v"`, `"v":2,"v"`, 1), strings.Replace(probe, "seq", "body", 1), `{"v":2,"round":"r","seq":1.1}`, `{"v":2,"round":"r","kind":"probe","result":1}`} {
		post(bad, 400)
	}
	post(strings.Replace(probe, ":2", ":1", 1), 426)
	start := strings.Replace(probe, "probe", "start", 1)
	if op := post(start, 200); op.Op != "env" || op.Round != "r" {
		t.Fatal(op)
	}
	post(start, 409)
	post(`{"v":2,"round":"r","seq":2,"kind":"reply","result":{}}`, 409)
	post(`{"v":2,"round":"other","seq":1,"kind":"cancel"}`, 409)
	post(`{"v":2,"round":"r","seq":1,"kind":"cancel"}`, 200)
	post(`{"v":2,"round":"r","seq":1,"kind":"cancel"}`, 409)
}
func TestRoundCancellationReleasesWait(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	r := rounds{root: ctx, run: func(x *exchange) error {
		defer close(done)
		return x.ask("wait", time.Second, &struct{}{}, time.Second)
	}}
	if op, status := r.advance(ctx, answer{V: bridgeVersion, Kind: "start", Round: "cancel"}); status != 200 || op.Op != "wait" {
		cancel()
		t.Fatal(op, status)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("engine outlived program")
	}
}

func TestFreshGateSettings(t *testing.T) {
	x := &exchange{ctx: t.Context(), out: make(chan operation, 1), in: make(chan answer, 1)}
	r := &remote{x: x}
	for _, size := range []int{23, 0} {
		e := environment{Enabled: true}
		e.Sources = append(e.Sources, struct {
			Ref      string
			Settings history.KBHistorySource
		}{Ref: "s"})
		if size != 0 {
			e.Sources[0].Settings = history.KBHistorySource{RunLast: []string{"a"}, DeferChats: []string{"b"}, PageLimit: size}
		}
		raw, _ := json.Marshal(e)
		x.in <- answer{Result: raw}
		if err := r.refresh("gate"); err != nil || (<-x.out).Op != "gate" {
			t.Fatal(err)
		}
		src := r.config.Sources[0]
		if src.PageLimit != size || (size == 0) != (len(src.RunLast) == 0) || (size == 0) != (len(src.DeferChats) == 0) {
			t.Fatal(src)
		}
	}
}

func TestActiveChatKeys(t *testing.T) {
	x := &exchange{ctx: t.Context(), out: make(chan operation, 1), in: make(chan answer, 1)}
	r := &remote{x: x, keys: map[string]rowKey{}, progress: map[string]checkpoint{}}
	idx := &remoteIndex{io: r}
	for i, chat := range []string{"a", "b", "a", "b"} {
		r.selectChat(chat)
		if len(r.keys)+len(r.progress)+len(idx.hits) != 0 {
			t.Fatal("stale rows")
		}
		keys := map[string]rowKey{}
		var hits []history.HistoryAnchor
		for j := range 1000 {
			id := fmt.Sprintf("%d-%d", i, j)
			keys[id] = rowKey{Key: id}
			hits = append(hits, history.HistoryAnchor{Chat: chat, Message: &history.SourceMessage{ID: id}})
		}
		raw, _ := json.Marshal(map[string]any{"Keys": keys, "Hits": hits, "Last": true})
		x.in <- answer{Result: raw}
		got, err := idx.anchorsForChat(chat)
		if err != nil || len(r.keys) != 1000 || len(got) != 1000 || r.keyOf(*got[0].Message) != hits[0].Message.ID {
			t.Fatal(err, len(r.keys))
		}
		if (<-x.out).Op != "chatHits" {
			t.Fatal("missing request")
		}
		r.progress[chat] = checkpoint{}
	}
}
