package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestNormalizeBaseRejectsUnsafeHostsAndEncodedPathBytes(t *testing.T) {
	bad := []string{
		"https://persona.example.com。evil.com",
		"https://例子.测试",
		"https://persona.example.com／evil.com",
		"https://persona.example.com：8080",
		"https://persona.example.com\u0085.evil.com",
		"https://persona.example.com\u2028.evil.com",
		"https://persona.example.com\u202e.example.com",
		"https://persona.example.com\u00a0.example.com",
		"https://a!b.example.com",
		"https://a~b.example.com",
		"https://a(b).example.com",
		"https://a,b.example.com",
		"https://a;b.example.com",
		"https://a'b.example.com",
		"https://a*b.example.com",
		"https://a=b.example.com",
		"https://a+b.example.com",
		"https://a$b.example.com",
		"https://a&b.example.com",
		"https://.example.com",
		"https://example..com",
		"https://[::1%25eth0]",
		"https://[::1%25eth0]:8080",
		"https://[127.0.0.1]",
		"https://persona.example.com/%ff",
		"https://persona.example.com/%c0%ae",
		"https://persona.example.com/%e2%80%ae",
	}
	for _, raw := range bad {
		got, err := normalizeBase(raw)
		if err == nil {
			t.Errorf("normalizeBase(%q) = %q, want error", raw, got)
			continue
		}
		if msg := err.Error(); !utf8.ValidString(msg) || hasControlChar(msg) {
			t.Errorf("normalizeBase(%q) error %q has unsafe runes", raw, msg)
		}
	}

	for in, want := range map[string]string{
		"https://persona.example.com":           "https://persona.example.com",
		"https://my_hub.internal:8080/":         "https://my_hub.internal:8080",
		"https://example.com./":                 "https://example.com.",
		"https://[::1]/":                        "https://[::1]",
		"https://[2001:db8::1]:8443/base/":      "https://[2001:db8::1]:8443/base",
		"HTTPS://PERSONA.EXAMPLE.COM/Base/":     "https://PERSONA.EXAMPLE.COM/Base",
		"http://192.0.2.5:8080":                 "http://192.0.2.5:8080",
		"https://persona.example.com/a%20b/":    "https://persona.example.com/a%20b",
		"https://persona.example.com/%e5%af%b9": "https://persona.example.com/%e5%af%b9",
	} {
		got, err := normalizeBase(in)
		if err != nil || got != want {
			t.Errorf("normalizeBase(%q) = (%q, %v), want %q", in, got, err, want)
		}
	}
}

func TestValidPathRejectsEncodedInvalidUTF8AndQueryControls(t *testing.T) {
	for _, p := range []string{
		"/j/%ff",
		"/j/%c0%ae%c0%ae/",
		"/j/%e2%80%ae",
		"/?x=%00",
		"/?x=%0d%0a",
		"/#%00",
		"/#%7f",
		"/?x=%ff",
		"/?x=%zz",
		"/j/%C2%85",
		"/j/abc\u202e",
		"/j/abc\u2028",
		"/j/abc\u0085",
		"/j/abc\u200bdef",
		"/j/abc\ufeff",
		"/j/abc?x=\u202e",
	} {
		if validPath(p) {
			t.Errorf("validPath(%q) = true, want false", p)
		}
	}
	for _, p := range []string{
		"/j/%e5%af%b9%e8%af%9d",
		"/j/abc?u=https%3A%2F%2Fevil.com",
		"/j/abc?x=../y",
		"/j/abc?x=%2f",
		"/j/abc?x=%25",
	} {
		if !validPath(p) {
			t.Errorf("validPath(%q) = false, want true", p)
		}
	}
}

func TestPreCancelledContextIsRejected(t *testing.T) {
	a := testApp(t, `{"hub_url":"https://persona.example.com","path":"/j/keep"}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if v, err := a.render(ctx, req(3)); !errors.Is(err, context.Canceled) || v != nil {
		t.Errorf("render = (%v, %v), want (nil, context.Canceled)", v, err)
	}
	if res, err := a.action(ctx, req(3)); !errors.Is(err, context.Canceled) || res != nil {
		t.Errorf("action = (%v, %v), want (nil, context.Canceled)", res, err)
	}
	if res, err := a.connector(ctx, "status", json.RawMessage(`{}`)); !errors.Is(err, context.Canceled) || res != nil {
		t.Errorf("connector status = (%v, %v), want (nil, context.Canceled)", res, err)
	}
	if res, err := a.connector(ctx, "tools.list", json.RawMessage(`{}`)); !errors.Is(err, context.Canceled) || res != nil {
		t.Errorf("connector tools.list = (%v, %v), want (nil, context.Canceled)", res, err)
	}
	if res, err := a.connector(ctx, "tools.call", json.RawMessage(`{"name":"feishu_sidebar_link","args":{}}`)); !errors.Is(err, context.Canceled) || res != nil {
		t.Errorf("connector tools.call = (%v, %v), want (nil, context.Canceled)", res, err)
	}
	if text, err := a.callTool(ctx, "feishu_sidebar_link", json.RawMessage(`{}`)); !errors.Is(err, context.Canceled) || text != "" {
		t.Errorf("callTool = (%q, %v), want (\"\", context.Canceled)", text, err)
	}

	other := &ext.Init{InitializeParams: wire.InitializeParams{
		Config: json.RawMessage(`{"hub_url":"https://changed.example.com","path":"/j/changed"}`),
	}}
	if _, err := a.init(ctx, other, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("init(canceled) = %v, want context.Canceled", err)
	}
	if hubURL, path, _ := a.snapshot(); hubURL != "https://persona.example.com" || path != "/j/keep" {
		t.Fatalf("cancelled init changed snapshot: (%q, %q)", hubURL, path)
	}

	expired, cancelExpired := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancelExpired()
	if _, err := a.render(expired, req(3)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("render(expired) = %v, want context.DeadlineExceeded", err)
	}
}

func TestHardeningConcurrentCancelledInitAndReads(t *testing.T) {
	a := testApp(t, `{"hub_url":"https://persona.example.com","path":"/j/keep"}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	other := &ext.Init{InitializeParams: wire.InitializeParams{
		Config: json.RawMessage(`{"hub_url":"https://changed.example.com","path":"/j/changed"}`),
	}}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				switch id % 4 {
				case 0:
					_, _ = a.init(ctx, other, nil)
				case 1:
					_ = a.status()
				case 2:
					_, _ = a.render(context.Background(), req(3))
				case 3:
					_, _ = a.action(context.Background(), req(3))
				}
			}
		}(i)
	}
	wg.Wait()
	if hubURL, path, _ := a.snapshot(); hubURL != "https://persona.example.com" || path != "/j/keep" {
		t.Fatalf("cancelled init changed snapshot: (%q, %q)", hubURL, path)
	}
}

func TestRapidBadBaseRedactionAcrossPunctuationAndWhitespace(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom([]string{"http", "https", "ftp", ""}).Draw(rt, "scheme")
		user := "U" + rapid.StringMatching(`[A-Za-z0-9]{8,12}`).Draw(rt, "user")
		part1 := "A" + rapid.StringMatching(`[A-Za-z0-9]{8,12}`).Draw(rt, "part1")
		part2 := "B" + rapid.StringMatching(`[A-Za-z0-9]{8,12}`).Draw(rt, "part2")
		delim := rapid.SampledFrom([]string{" ", "\t", "\\", "/", "?", "#", "\n", "\u202e", "@", "://"}).Draw(rt, "delim")
		raw := user + ":" + part1 + delim + part2 + "@hub.example.com"
		if scheme != "" {
			raw = scheme + "://" + raw
		}
		_, err := normalizeBase(raw)
		if err == nil {
			rt.Fatalf("normalizeBase(%q) succeeded", raw)
		}
		msg := err.Error()
		if !utf8.ValidString(msg) || hasControlChar(msg) {
			rt.Fatalf("bad error text %q", msg)
		}
		for _, secret := range []string{user, part1, part2} {
			if strings.Contains(msg, secret) {
				rt.Fatalf("error %q leaked %q from %q", msg, secret, raw)
			}
		}

		q1 := "Q" + rapid.StringMatching(`[A-Za-z0-9]{8,12}`).Draw(rt, "q1")
		q2 := "R" + rapid.StringMatching(`[A-Za-z0-9]{8,12}`).Draw(rt, "q2")
		qraw := "https://hub.example.com/?token=" + q1 + " " + q2 + "#frag=" + q1
		_, qerr := normalizeBase(qraw)
		if qerr == nil {
			rt.Fatalf("normalizeBase(%q) succeeded", qraw)
		}
		qmsg := qerr.Error()
		if !utf8.ValidString(qmsg) || hasControlChar(qmsg) {
			rt.Fatalf("bad error text %q", qmsg)
		}
		if strings.Contains(qmsg, q1) || strings.Contains(qmsg, q2) {
			rt.Fatalf("query error %q leaked %q/%q", qmsg, q1, q2)
		}
	})
}

func TestSanitizeBadBaseRedactsObfuscatedDelimiters(t *testing.T) {
	cases := []struct {
		raw     string
		secrets []string
	}{
		{"https://alice:Pass77%4\u202e0hub.example.com", []string{"alice", "Pass77"}},
		{"https://alice:Pass77%\u200b40hub.example.com", []string{"alice", "Pass77"}},
		{"https://alice:Pass77%4 0hub.example.com", []string{"alice", "Pass77"}},
		{"https://alice:Pass77%4\t0hub.example.com", []string{"alice", "Pass77"}},
		{"https://alice:Pass77%4\u00a00hub.example.com", []string{"alice", "Pass77"}},
		{"User77:Pass88\u202e@host.example.com", []string{"User77", "Pass88"}},
		{"https://hub.example.com/?tok\u202e=Secret77", []string{"Secret77"}},
		{"https://alice:Pq77?Ss88%4\u202e0host.example.com", []string{"alice", "Pq77", "Ss88"}},
		{"https\u202e://alice:Pass77%4\u202e0hub.example.com", []string{"alice", "Pass77"}},
		{"https\u202e://alice:Pass77@hub.example.com", []string{"alice", "Pass77"}},
	}
	for _, tc := range cases {
		got := sanitizeBadBase(tc.raw)
		if !utf8.ValidString(got) || hasControlChar(got) {
			t.Errorf("sanitizeBadBase(%q) = %q has unsafe runes", tc.raw, got)
		}
		for _, secret := range tc.secrets {
			if strings.Contains(got, secret) {
				t.Errorf("sanitizeBadBase(%q) = %q leaked %q", tc.raw, got, secret)
			}
		}
	}
	for _, raw := range []string{"ftp://example.com/a", "notaurl", "https://persona.example.com:0"} {
		if got := sanitizeBadBase(raw); got != raw {
			t.Errorf("sanitizeBadBase(%q) = %q, want unchanged", raw, got)
		}
	}
}

func TestRapidBadBaseRedactionIgnoresObfuscationBreaks(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom([]string{"http", "https", "ftp", ""}).Draw(rt, "scheme")
		user := "U" + rapid.StringMatching(`[A-Za-z0-9]{8,12}`).Draw(rt, "user")
		pass := "P" + rapid.StringMatching(`[A-Za-z0-9]{8,12}`).Draw(rt, "pass")
		br := rapid.SampledFrom([]string{"", " ", "\t", "\u202e", "\u200b", "\u00a0", "\u2028", "\ufeff"}).Draw(rt, "break")
		prefix := ""
		if scheme != "" {
			prefix = scheme + "://"
		}
		raws := []string{
			prefix + user + ":" + pass + "%" + br + "4" + br + "0hub.example.com",
			"https" + br + "://" + user + ":" + pass + "@hub.example.com",
			"https" + br + "://" + user + ":" + pass + "%" + br + "40hub.example.com",
			prefix + user + ":" + pass + "%4" + br + "0hub.example.com?tok" + br + "=QSecret77",
		}
		for _, raw := range raws {
			_, err := normalizeBase(raw)
			if err == nil {
				rt.Fatalf("normalizeBase(%q) succeeded", raw)
			}
			msg := err.Error()
			if !utf8.ValidString(msg) || hasControlChar(msg) {
				rt.Fatalf("bad error text %q from %q", msg, raw)
			}
			got := sanitizeBadBase(raw)
			if !utf8.ValidString(got) || hasControlChar(got) {
				rt.Fatalf("bad sanitized text %q from %q", got, raw)
			}
			for _, secret := range []string{user, pass, "QSecret77"} {
				if strings.Contains(msg, secret) || strings.Contains(got, secret) {
					rt.Fatalf("raw %q leaked %q in msg=%q got=%q", raw, secret, msg, got)
				}
			}
		}
	})
}
