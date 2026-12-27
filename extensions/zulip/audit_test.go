package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestAuditCredentialClearAndStaleRecord(t *testing.T) {
	var calls atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		email, password, ok := r.BasicAuth()
		if !ok || email != testEmail || password != testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/api/v1/users/me/subscriptions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		calls.Add(1)
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)

	a := &app{client: newClient(srv.URL, testEmail, testToken)}
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, srv.URL)),
		Secrets: map[string]string{"api_email": testEmail, "api_token": testToken},
	}}
	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := a.callTool(context.Background(), "zulip_streams", json.RawMessage(`{}`))
		done <- err
	}()
	<-entered

	empty := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(`{}`),
		Secrets: map[string]string{},
	}}
	if _, err := a.init(context.Background(), empty, nil); err != nil {
		t.Fatal(err)
	}
	if got := a.currentClient(); got.email != "" || got.token != "" || got.base != "" {
		t.Errorf("credentials remained after clear: %+v", got)
	}
	once.Do(func() { close(release) })
	<-done

	if st := a.status(); st["state"] != "not_configured" {
		t.Errorf("stale request changed state to %v", st)
	}
	if _, ok := a.status()["error"]; ok {
		t.Errorf("stale request left an error in status: %+v", a.status())
	}

	before := calls.Load()
	if _, err := a.callTool(context.Background(), "zulip_streams", json.RawMessage(`{}`)); err == nil {
		t.Error("cleared client still called Zulip")
	}
	if after := calls.Load(); after != before {
		t.Errorf("cleared client made %d new request(s)", after-before)
	}
}

func TestAuditStrictArgumentJSON(t *testing.T) {
	for _, raw := range []string{
		`{"stream_id":7,"stream_id":8}`,
		`{"stream_id":7,"Stream_ID":8}`,
		`{"stream_id":7,"unknown":1}`,
		`{"stream_id":7} {"topic":"x"}`,
		`[1]`,
		`{"stream_id":"7"}`,
	} {
		if _, err := decodeToolArgs("zulip_messages", json.RawMessage(raw)); err == nil {
			t.Errorf("accepted invalid arguments %s", raw)
		}
	}
}

func TestAuditToolArgumentAllowlistsAndUnknownName(t *testing.T) {
	cases := []struct {
		tool string
		raw  string
		want bool
	}{
		{"zulip_streams", `{}`, true},
		{"zulip_streams", `{"stream_id":7}`, false},
		{"zulip_streams", `{"topic":"x"}`, false},
		{"zulip_topics", `{"stream_id":7}`, true},
		{"zulip_topics", `{"topic":"x"}`, false},
		{"zulip_topics", `{"anchor":7}`, false},
		{"zulip_messages", `{"stream_id":7,"topic":"x","anchor":8,"first_unread":true}`, true},
		{"zulip_messages", `{"stream_id":7,"unknown":1}`, false},
	}
	for _, tc := range cases {
		_, err := decodeToolArgs(tc.tool, json.RawMessage(tc.raw))
		if (err == nil) != tc.want {
			t.Errorf("%s %s: err=%v wantOK=%v", tc.tool, tc.raw, err, tc.want)
		}
	}

	_, err := decodeToolArgs("zulip_unknown", json.RawMessage(`{"broken":`))
	if err == nil || !strings.Contains(err.Error(), "no tool zulip_unknown") {
		t.Fatalf("unknown tool error = %v", err)
	}

	a := newFakeZulip(t).app()
	_, err = a.callTool(context.Background(), "zulip_unknown", json.RawMessage(`{"broken":`))
	if err == nil || !strings.Contains(err.Error(), "no tool zulip_unknown") {
		t.Fatalf("callTool decoded arguments before rejecting unknown tool: %v", err)
	}
}

func TestAuditStrictConnectorJSON(t *testing.T) {
	f := newFakeZulip(t)
	a := f.app()
	ctx := context.Background()
	raw := json.RawMessage(`{"contribution":"zulip","name":"zulip_streams","args":{},"args":{}}`)
	if _, err := a.connector(ctx, "tools.call", raw); err == nil {
		t.Error("accepted duplicate connector args")
	}

	large := make([]byte, 300*1024)
	for i := range large {
		large[i] = 'x'
	}
	bad := append([]byte(`{"contribution":"zulip","name":"tools.list","unknown":"`), large...)
	bad = append(bad, []byte(`"}`)...)
	if _, err := a.connector(ctx, "tools.list", bad); err == nil {
		t.Error("accepted oversized connector parameters")
	}
}

func TestAuditStrictAPIReceipts(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"duplicate result", `{"result":"error","result":"success","subscriptions":[]}`},
		{"case folded result", `{"Result":"success","subscriptions":[]}`},
		{"missing payload", `{"result":"success"}`},
		{"null payload", `{"result":"success","subscriptions":null}`},
		{"duplicate nested key", `{"result":"success","subscriptions":[{"stream_id":1,"stream_id":2,"name":"x"}]}`},
		{"folded nested key", `{"result":"success","subscriptions":[{"stream_id":1,"Stream_ID":2,"name":"x"}]}`},
		{"invalid utf8", `{"result":"success","subscriptions":[{"name":"` + string([]byte{0xff}) + `"}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(srv.Close)
			_, err := newClient(srv.URL, testEmail, testToken).streams(context.Background())
			if err == nil {
				t.Fatalf("accepted malformed receipt: %s", tc.body)
			}
		})
	}
}

func TestAuditListTruncationDisclosure(t *testing.T) {
	t.Run("topics", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			var topics []topic
			for i := 1; i <= 300; i++ {
				topics = append(topics, topic{Name: fmt.Sprintf("t%d", i), MaxID: int64(i)})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "topics": topics})
		}))
		t.Cleanup(srv.Close)
		a := &app{client: newClient(srv.URL, testEmail, testToken)}
		for _, locale := range []string{"en", "zh-Hans", "ja"} {
			v, err := a.page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Mode: "topics", StreamID: 7})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s: %v", locale, err)
			}
			if footer := v.Sections[0].Footer; footer == "" || !strings.Contains(footer, "250") {
				t.Fatalf("%s: expected topic footer disclosure, got %q", locale, footer)
			}
			if len(v.Sections[0].Items) > maxViewTopics {
				t.Fatalf("%s: topics items %d exceed %d", locale, len(v.Sections[0].Items), maxViewTopics)
			}
		}
	})

	t.Run("streams", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			var streams []stream
			for i := 1; i <= 300; i++ {
				streams = append(streams, stream{ID: int64(i), Name: fmt.Sprintf("s%d", i)})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "subscriptions": streams})
		}))
		t.Cleanup(srv.Close)
		a := &app{client: newClient(srv.URL, testEmail, testToken)}
		for _, locale := range []string{"en", "zh-Hans", "ja"} {
			v, err := a.page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s: %v", locale, err)
			}
			if footer := v.Sections[0].Footer; footer == "" || !strings.Contains(footer, "250") {
				t.Fatalf("%s: expected stream footer disclosure, got %q", locale, footer)
			}
			if len(v.Sections[0].Items) > maxViewItems {
				t.Fatalf("%s: stream items %d exceed %d", locale, len(v.Sections[0].Items), maxViewItems)
			}
		}
	})

	t.Run("messages", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			var msgs []message
			for i := 1; i <= 260; i++ {
				msgs = append(msgs, message{ID: int64(i), Content: fmt.Sprintf("m%d", i)})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "found_oldest": false, "messages": msgs})
		}))
		t.Cleanup(srv.Close)
		a := &app{client: newClient(srv.URL, testEmail, testToken)}
		for _, locale := range []string{"en", "zh-Hans", "ja"} {
			v, err := a.page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Mode: "messages", StreamID: 7, Topic: "x", Pages: maxMessagePages})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s: %v", locale, err)
			}
			if len(v.Sections[0].Items) > maxViewItems {
				t.Fatalf("%s: message items %d exceed %d", locale, len(v.Sections[0].Items), maxViewItems)
			}
			txt := textsFor(locale)
			wantTruncated := fmt.Sprintf(txt.messagesTruncated, maxViewItems)
			footer := v.Sections[0].Footer
			if !strings.Contains(footer, wantTruncated) || !strings.Contains(footer, txt.historyLimit) {
				t.Fatalf("%s: combined footer %q missing both notices", locale, footer)
			}
		}
	})
}

func TestAuditMessagePageHardCap(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		anchor := r.URL.Query().Get("anchor")
		id := int64(100)
		if anchor != "" && anchor != "newest" {
			var n int64
			_, _ = fmt.Sscanf(anchor, "%d", &n)
			id = n - 1
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"result":       "success",
			"found_oldest": false,
			"messages":     []message{{ID: id, SenderFullName: "Ann", Subject: "x", Content: "m"}},
		})
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testEmail, testToken)}
	req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	st := pageState{Mode: "messages", StreamID: 7, Topic: "x"}
	v, err := a.page(context.Background(), req, st)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 12; i++ {
		if v.Sections[0].More == nil {
			break
		}
		req.Action = "more"
		req.Values = v.Sections[0].More.Action.Values
		req.State = v.State
		res, err := a.action(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		v = res.View
	}
	if v.Sections[0].More != nil {
		t.Fatal("older-message pagination had no hard page cap")
	}
	if got := requests.Load(); got != int32(maxMessagePages) {
		t.Fatalf("server received %d requests, want %d", got, maxMessagePages)
	}
	if footer := v.Sections[0].Footer; footer == "" {
		t.Fatalf("expected page-limit footer, got %q", footer)
	}
	if len(v.Sections[0].Items) > maxViewItems {
		t.Fatalf("message items %d exceed %d", len(v.Sections[0].Items), maxViewItems)
	}
}

func TestAuditStrictPageState(t *testing.T) {
	for _, state := range []string{
		`{"m":"messages","s":7,"t":"x","p":11}`,
		`{"m":"messages","s":7,"t":"x","p":1,"p":2}`,
		`{"m":"messages","s":7,"t":"x","unknown":1}`,
		`{"m":"unknown"}`,
		`{"m":"topics","s":0}`,
	} {
		req := &ext.UIRequest{UIParams: wire.UIParams{State: state}}
		if _, err := readState(req); err == nil {
			t.Errorf("accepted invalid state %s", state)
		}
	}
}

func TestAuditConcurrentReinitAndCalls(t *testing.T) {
	f := newFakeZulip(t)
	a := f.app()
	ctx := context.Background()
	full := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, f.srv.URL)),
		Secrets: map[string]string{"api_email": testEmail, "api_token": testToken},
	}}
	empty := &ext.Init{InitializeParams: wire.InitializeParams{Config: json.RawMessage(`{}`)}}

	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				_, _ = a.init(ctx, full, nil)
				_, _ = a.init(ctx, empty, nil)
			}
		}()
	}
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				_, _ = a.callTool(ctx, "zulip_streams", json.RawMessage(`{}`))
				_, _ = a.render(ctx, &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
				_ = a.status()
			}
		}()
	}
	wg.Wait()
}

func TestAuditStrictInitConfig(t *testing.T) {
	a := newApp()
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(`{"instance_url":"https://example.com","instance_url":"https://other.example.com"}`),
		Secrets: map[string]string{"api_email": testEmail, "api_token": testToken},
	}}
	if _, err := a.init(context.Background(), in, nil); err == nil {
		t.Fatal("accepted duplicate configuration key")
	}
}

func TestAuditInitAdditiveConfigAndPartialCredentials(t *testing.T) {
	ctx := context.Background()

	t.Run("unknown additive field accepted", func(t *testing.T) {
		a := newApp()
		in := &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{"instance_url":"https://example.com","future_option":{"enabled":true}}`),
			Secrets: map[string]string{"api_email": testEmail, "api_token": testToken},
		}}
		if _, err := a.init(ctx, in, nil); err != nil {
			t.Fatal(err)
		}
		if got := a.currentClient(); got.base == "" || got.email != testEmail {
			t.Fatalf("valid config was not applied: %+v", got)
		}
	})

	t.Run("folded instance_url rejected", func(t *testing.T) {
		a := newApp()
		in := &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{"Instance_URL":"https://example.com"}`),
			Secrets: map[string]string{"api_email": testEmail, "api_token": testToken},
		}}
		if _, err := a.init(ctx, in, nil); err == nil {
			t.Fatal("accepted case-folded instance_url")
		}
	})

	t.Run("invalid URL clears old credentials before error", func(t *testing.T) {
		f := newFakeZulip(t)
		a := f.app()
		in := &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{"instance_url":"http://example.com"}`),
			Secrets: map[string]string{},
		}}
		if _, err := a.init(ctx, in, nil); err == nil {
			t.Fatal("accepted non-local HTTP instance URL without secrets")
		}
		if got := a.currentClient(); got.base != "" || got.email != "" || got.token != "" {
			t.Fatalf("old client retained after invalid URL: %+v", got)
		}
		if st := a.status(); st["state"] != "not_configured" {
			t.Fatalf("status = %v", st)
		}
	})

	t.Run("valid URL without secrets clears client", func(t *testing.T) {
		a := newApp()
		in := &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{"instance_url":"https://example.com"}`),
			Secrets: map[string]string{},
		}}
		if _, err := a.init(ctx, in, nil); err != nil {
			t.Fatal(err)
		}
		if got := a.currentClient(); got.base != "" || got.email != "" || got.token != "" {
			t.Fatalf("client retained without secrets: %+v", got)
		}
	})
}
