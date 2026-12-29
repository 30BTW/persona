package mail

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
)

const envelopeFallbackRaw = "From: Bob <bob@example.com>\r\nTo: me@example.com\r\nSubject: =?UTF-8?Q?Fallback_Subject?=\r\nDate: Mon, 02 Jan 2006 15:04:05 -0700\r\nMessage-Id: <raw1@example.com>\r\n\r\nfallback body"

func envelopeRow(uid int, subject string, size int) string {
	return fmt.Sprintf(`* %d FETCH (UID %d RFC822.SIZE %d ENVELOPE ("Mon, 02 Jan 2006 15:04:05 -0700" %q (("Alice" NIL "alice" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<m%d@example.com>"))`+"\r\n",
		uid, uid, size, subject, uid)
}

func bodyRow(uid int, raw string) string {
	return fmt.Sprintf("* %d FETCH (UID %d FLAGS () BODY[] {%d}\r\n%s)\r\n", uid, uid, len(raw), raw)
}

func newEnvelopeTestServer(t *testing.T, phase1 func(peer net.Conn, line string), phase2 func(peer net.Conn, line string)) (*IMAP, *MailAccount, *readerHost, *atomic.Int32) {
	t.Helper()
	account := &MailAccount{
		ID: "envelope-test", Email: "me@example.com", Username: "me", Password: "pw",
		IMAPHost: "example.com", IMAPPort: 143, IMAPSecurity: "none",
	}
	var mu sync.Mutex
	var peers []net.Conn
	var wg sync.WaitGroup
	var dials atomic.Int32
	dial := func(context.Context, string) (net.Conn, error) {
		client, peer := net.Pipe()
		dials.Add(1)
		mu.Lock()
		peers = append(peers, peer)
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer peer.Close()
			fmt.Fprint(peer, "* OK [CAPABILITY IMAP4rev1] ready\r\n")
			sc := bufio.NewScanner(peer)
			for sc.Scan() {
				line := sc.Text()
				fields := strings.Fields(line)
				if len(fields) < 2 {
					continue
				}
				switch fields[1] {
				case "CAPABILITY":
					fmt.Fprint(peer, "* CAPABILITY IMAP4rev1\r\n")
				case "LOGIN":
				case "EXAMINE", "SELECT":
					fmt.Fprint(peer, "* 1 EXISTS\r\n* OK [UIDVALIDITY 7] ok\r\n")
				case "UID":
					if len(fields) >= 3 && fields[2] == "FETCH" {
						if strings.Contains(line, "BODY.PEEK") {
							phase2(peer, line)
						} else {
							phase1(peer, line)
						}
					}
				}
				if _, err := fmt.Fprintf(peer, "%s OK done\r\n", fields[0]); err != nil {
					return
				}
			}
		}()
		return client, nil
	}
	host := newReaderHost(t, account)
	host.dial = func(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
		return DialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil)
	}
	s := NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: 10 * time.Minute, ProbeAfter: time.Minute, ProbeWait: time.Second})
	t.Cleanup(func() {
		closeFixture(t, host.cached.client, func() {
			mu.Lock()
			for _, peer := range peers {
				peer.Close()
			}
			mu.Unlock()
		}, &wg, "fake IMAP server", 5*time.Second)
	})
	return s, account, host, &dials
}

func TestGetMessageEnvelopeSurvivesUnsolicitedFlagsAndEncodedSubject(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	realEnvelope := envelopeRow(1, "=?UTF-8?Q?Hello_World?=", len(envelopeFallbackRaw))
	flagsOnly := "* 1 FETCH (UID 1 FLAGS (\\Seen))\r\n"
	body := bodyRow(1, envelopeFallbackRaw)

	for _, tc := range []struct {
		name        string
		phase1      string
		wantSubject string
		wantFrom    string
		wantName    string
	}{
		{"envelope then unsolicited flags", realEnvelope + flagsOnly, "Hello World", "alice@example.com", "Alice"},
		{"unsolicited flags then envelope", flagsOnly + realEnvelope, "Fallback Subject", "bob@example.com", "Bob"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, account, _, dials := newEnvelopeTestServer(t,
				func(peer net.Conn, _ string) { fmt.Fprint(peer, tc.phase1) },
				func(peer net.Conn, _ string) { fmt.Fprint(peer, body) })
			msg, err := s.GetMessage(ctx, account.ID.String(), 1, "INBOX", 0)
			if err != nil {
				t.Fatalf("GetMessage: %v", err)
			}
			if msg.Subject != tc.wantSubject || msg.From.Email != tc.wantFrom || msg.From.Name != tc.wantName {
				t.Fatalf("summary = subject %q from %+v, want subject %q from %s %q", msg.Subject, msg.From, tc.wantSubject, tc.wantFrom, tc.wantName)
			}
			if msg.Text != "fallback body" || msg.UID != 1 {
				t.Fatalf("message = UID %d text %q", msg.UID, msg.Text)
			}
			if dials.Load() != 1 {
				t.Fatalf("dials = %d, want 1", dials.Load())
			}
		})
	}
}

func TestGetMessageMissingEnvelopeFallsBackToRawHeaders(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s, account, _, _ := newEnvelopeTestServer(t,
		func(peer net.Conn, _ string) { fmt.Fprint(peer, "* 1 FETCH (UID 1 FLAGS (\\Seen))\r\n") },
		func(peer net.Conn, _ string) { fmt.Fprint(peer, bodyRow(1, envelopeFallbackRaw)) })
	msg, err := s.GetMessage(ctx, account.ID.String(), 1, "INBOX", 0)
	if err != nil {
		t.Fatalf("GetMessage: %v", err)
	}
	if msg.Subject != "Fallback Subject" || msg.From.Email != "bob@example.com" || msg.From.Name != "Bob" {
		t.Fatalf("summary = subject %q from %+v, want raw header fallback", msg.Subject, msg.From)
	}
	if msg.Date != "2006-01-02T22:04:05Z" || msg.MessageID.String() != "raw1@example.com" {
		t.Fatalf("date=%q messageID=%q, want raw header values", msg.Date, msg.MessageID)
	}
}

func TestGetMessageMessageDeletedBetweenPhases(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s, account, _, dials := newEnvelopeTestServer(t,
		func(peer net.Conn, _ string) {
			fmt.Fprint(peer, envelopeRow(1, "Deleted Between Phases", len(envelopeFallbackRaw)))
		},
		func(peer net.Conn, _ string) {})
	msg, err := s.GetMessage(ctx, account.ID.String(), 1, "INBOX", 0)
	if err == nil || msg != nil || !strings.Contains(err.Error(), "not found in INBOX") {
		t.Fatalf("GetMessage = %+v, %v; want message not found", msg, err)
	}
	if dials.Load() != 1 {
		t.Fatalf("dials = %d, want 1", dials.Load())
	}
}

func TestGetMessagePhase2UnsolicitedFlagsDoNotShadowBody(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	realEnvelope := envelopeRow(1, "Body After Flags", len(envelopeFallbackRaw))
	var phase2Fetches atomic.Int32
	s, account, _, _ := newEnvelopeTestServer(t,
		func(peer net.Conn, _ string) { fmt.Fprint(peer, realEnvelope) },
		func(peer net.Conn, _ string) {
			if phase2Fetches.Add(1) == 1 {
				fmt.Fprint(peer, "* 1 FETCH (UID 1 FLAGS (\\Seen))\r\n")
			}
			fmt.Fprint(peer, bodyRow(1, envelopeFallbackRaw))
		})
	msg, err := s.GetMessage(ctx, account.ID.String(), 1, "INBOX", 0)
	if err != nil {
		t.Fatalf("GetMessage: %v", err)
	}
	if msg.Text != "fallback body" || msg.Subject != "Body After Flags" {
		t.Fatalf("message = subject %q text %q, want body and envelope", msg.Subject, msg.Text)
	}
}
