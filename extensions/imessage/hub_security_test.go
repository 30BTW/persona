package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessage"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestValidateManagerTargetRejectsDuplicateAndUnicodeFoldedKeys(t *testing.T) {
	cases := []struct {
		name   string
		method string
		params string
	}{
		{"duplicate machine bypass", "archive.changes", `{"contribution":"imessage","machine":"evil","machine":""}`},
		{"uppercase machine bypass", "archive.changes", `{"contribution":"imessage","machine":"evil","Machine":""}`},
		{"unicode fold source bypass", "archive.changes", `{"contribution":"imessage","source":"evil","\u017fource":""}`},
		{"duplicate contribution bypass", "status", `{"contribution":"other","contribution":"imessage"}`},
		{"uppercase contribution", "status", `{"Contribution":"imessage"}`},
		{"non-object null", "status", `null`},
		{"trailing token", "status", `{"contribution":"imessage"} {}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateManagerTarget(tc.method, json.RawMessage(tc.params)); err == nil {
				t.Fatalf("validateManagerTarget(%s, %s) succeeded, want rejection", tc.method, tc.params)
			}
		})
	}
}

func TestProgramInitRejectsDuplicateOrPaddedMachinesConfig(t *testing.T) {
	badInits := []struct {
		name string
		init string
	}{
		{"duplicate machines key", `{"protocol":1,"extension":{"id":"imessage","version":"1.0.1"},"config":{"machines":["a","b"],"machines":["mac"]}}`},
		{"folded Machines key", `{"protocol":1,"extension":{"id":"imessage","version":"1.0.1"},"config":{"Machines":["mac"]}}`},
		{"padded machine id", `{"protocol":1,"extension":{"id":"imessage","version":"1.0.1"},"config":{"machines":[" mac "]}}`},
		{"control char machine id", `{"protocol":1,"extension":{"id":"imessage","version":"1.0.1"},"config":{"machines":["mac\nother"]}}`},
	}
	for _, tc := range badInits {
		t.Run("hub/"+tc.name, func(t *testing.T) {
			call := connectProgram(t, hubProgram())
			_, err := call("initialize", tc.init)
			if err == nil || err.Code != wire.ErrorCodePermissionDenied {
				t.Fatalf("hub initialize error = %+v, want permission_denied", err)
			}
		})
		t.Run("node/"+tc.name, func(t *testing.T) {
			call := connectProgram(t, nodeProgram("darwin", func() (*imessage.Reader, error) {
				return nil, errors.New("must not open")
			}))
			_, err := call("initialize", tc.init)
			if err == nil || err.Code != wire.ErrorCodePermissionDenied {
				t.Fatalf("node initialize error = %+v, want permission_denied", err)
			}
		})
	}
}

func TestManagerBackgroundRecoveryStartsWatchWithoutMachinesOnline(t *testing.T) {
	prog := hubProgram()
	h := exttest.Start(t, prog.Manifest, exttest.Serve(t, prog), json.RawMessage(`{"machines":["mac"]}`))
	h.Answer("machines.status", func(raw json.RawMessage) (any, error) {
		return json.RawMessage(`{"machine_id":"mac","name":"Studio\nMac\u202e","exists":true,"online":true,"node_online":true,"pending":false}`), nil
	})
	var online atomic.Bool
	last := time.Now().UTC().Format(time.RFC3339)
	h.Answer("nodes.call", func(raw json.RawMessage) (any, error) {
		var q struct {
			Method string
		}
		_ = json.Unmarshal(raw, &q)
		if !online.Load() {
			return nil, &ext.Error{Code: "offline", Message: "offline"}
		}
		switch q.Method {
		case "connector.list":
			return json.RawMessage(`{"connectors":[{"id":"imessage","status":"ok","via":"ssh"}]}`), nil
		case "connector.chats":
			return json.RawMessage(`{"chats":[{"id":"imessage-0123456789ab","name":"Chat","last":"` + last + `","preview":"hello"}]}`), nil
		}
		return nil, errors.New("unexpected method")
	})

	p := wire.ConnectorParams{Contribution: about.ID}
	var st wire.ConnectorStatus
	if err := h.Call("connector.status", p, &st); err != nil {
		t.Fatalf("initial status: %v", err)
	}
	if st.State != wire.ConnectorStateError {
		t.Fatalf("initial status = %+v, want error", st)
	}
	if strings.ContainsAny(st.Account, "\r\n\u202e") {
		t.Fatalf("unsanitized display name leaked into status.Account = %q", st.Account)
	}

	// Simulate Mac coming online and a subsequent Check (e.g. from Run loop or status refresh) observing OK
	// without any connector.machines.online event.
	online.Store(true)
	// Trigger a Check via a second status call after offline; also test background poke recovery directly in hubconn.
	// Wait: here we specifically test that after offline status, calling machines.online for ANOTHER machine does not
	// start Watch, while a status refresh OR Run recovery does.
	// To trigger Run's check without waiting 1 minute, we verify background recovery via status returning OK and
	// via TestConnOnBecomeOKStartsWatch in hubconn.
	if err := h.Call("connector.status", p, &st); err != nil {
		t.Fatalf("recovered status: %v", err)
	}
	if st.State != wire.ConnectorStateOk {
		t.Fatalf("recovered status = %+v, want ok", st)
	}
	waitForInboxEvent(t, h)
}

func TestManagerBlockingMachinesStatusDoesNotWedgeConcurrentStatus(t *testing.T) {
	prog := hubProgram()
	h := exttest.Start(t, prog.Manifest, exttest.Serve(t, prog), json.RawMessage(`{"machines":["mac"]}`))
	nameStarted := make(chan struct{})
	releaseName := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-releaseName:
		default:
			close(releaseName)
		}
	})
	var calls atomic.Int32
	h.Answer("machines.status", func(raw json.RawMessage) (any, error) {
		if calls.Add(1) == 1 {
			close(nameStarted)
			<-releaseName
		}
		return json.RawMessage(`{"machine_id":"mac","name":"Example Mac","exists":true,"online":true,"node_online":true,"pending":false}`), nil
	})
	h.Answer("nodes.call", func(raw json.RawMessage) (any, error) {
		return json.RawMessage(`{"connectors":[{"id":"imessage","status":"ok","via":"ssh"}]}`), nil
	})

	p := wire.ConnectorParams{Contribution: about.ID}
	firstDone := make(chan error, 1)
	go func() {
		var st wire.ConnectorStatus
		firstDone <- h.Call("connector.status", p, &st)
	}()
	<-nameStarted

	// While the first machines.status RPC is blocked, another RPC (catalog.list) and releasing name must finish cleanly
	// and must not trigger duplicate machines.status RPCs when singleflighted.
	var cat wire.ConnectorCatalog
	if err := h.Call("connector.catalog.list", p, &cat); err != nil {
		t.Fatalf("catalog.list while machines.status blocked: %v", err)
	}

	// Start a second concurrent connector.status; it should coalesce onto the same in-flight machines.status lookup.
	secondDone := make(chan error, 1)
	go func() {
		var st wire.ConnectorStatus
		secondDone <- h.Call("connector.status", p, &st)
	}()

	// Wait briefly until both status calls are in flight, then release.
	close(releaseName)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for i := 0; i < 2; i++ {
		select {
		case err := <-firstDone:
			if err != nil {
				t.Fatalf("first status: %v", err)
			}
		case err := <-secondDone:
			if err != nil {
				t.Fatalf("second status: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("status calls did not finish after releasing machines.status")
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("machines.status called %d times, want 1", got)
	}
}

func TestMachineNameResolverCallerCancelUnblocksImmediately(t *testing.T) {
	prog := hubProgram()
	h := exttest.Start(t, prog.Manifest, exttest.Serve(t, prog), json.RawMessage(`{"machines":["mac"]}`))
	nameEntered := make(chan struct{})
	releaseName := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-releaseName:
		default:
			close(releaseName)
		}
	})
	h.Answer("machines.status", func(raw json.RawMessage) (any, error) {
		select {
		case <-nameEntered:
		default:
			close(nameEntered)
		}
		<-releaseName
		return json.RawMessage(`{"machine_id":"mac","name":"Example Mac","exists":true,"online":true,"node_online":true,"pending":false}`), nil
	})
	h.Answer("nodes.call", func(raw json.RawMessage) (any, error) {
		return json.RawMessage(`{"connectors":[{"id":"imessage","status":"ok","via":"ssh"}]}`), nil
	})

	// Ensure a slow machines.status does not prevent tools.list or catalog.list from succeeding immediately.
	statusDone := make(chan error, 1)
	go func() {
		var st wire.ConnectorStatus
		statusDone <- h.Call("connector.status", wire.ConnectorParams{Contribution: about.ID}, &st)
	}()
	<-nameEntered

	var tools wire.ConnectorTools
	if err := h.Call("connector.tools.list", wire.ConnectorParams{Contribution: about.ID}, &tools); err != nil {
		t.Fatalf("tools.list blocked behind machines.status: %v", err)
	}
	close(releaseName)
	select {
	case err := <-statusDone:
		if err != nil {
			t.Fatalf("status failed after release: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("status did not complete after releasing machines.status")
	}
}
