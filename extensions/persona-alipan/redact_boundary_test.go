package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRedactURLUserInfoKeepsParenInsidePassword(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{
			"https://user:sec)ret@host.example/x",
			"https://" + redactionMask + "@host.example/x",
		},
		{
			"proxy(https://u:p@h)",
			"proxy(https://" + redactionMask + "@h)",
		},
	}
	for _, tc := range cases {
		got := redactURLUserInfo(tc.in)
		if got != tc.want {
			t.Fatalf("redactURLUserInfo(%q)=%q want %q", tc.in, got, tc.want)
		}
	}
}

func TestRedactBareBasicScheme(t *testing.T) {
	secret := "dXNlcjpwYXNz"
	if got := redactOutput("Basic " + secret); strings.Contains(got, secret) {
		t.Fatalf("bare Basic credential leaked: %q", got)
	}
	// Word-boundary guard must not touch ordinary words.
	for _, in := range []string{"basically fine", "basic_auth field"} {
		if got := redactOutput(in); got != in {
			t.Fatalf("non-credential text %q changed to %q", in, got)
		}
	}
}

func TestRedactPresignedURLParameters(t *testing.T) {
	in := "https://oss.example.com/bucket/key?Signature=SIGSECRET123&OSSAccessKeyId=AKID123&security-token=TOKSECRET456"
	out := redactOutput(in)
	for _, leak := range []string{"SIGSECRET123", "AKID123", "TOKSECRET456"} {
		if strings.Contains(out, leak) {
			t.Fatalf("presigned parameter %q leaked: %s", leak, out)
		}
	}
}

func TestOfficialSessionQueryErrorIsRedacted(t *testing.T) {
	dir := t.TempDir()
	f := &fakeOfficialClient{err: errors.New(`Get "https://proxy.example:8080/?t=abcdef1234567890": proxyconnect tcp: user:proxysecret@proxy.example:8080`)}
	s := &officialLoginSession{
		client:    f,
		dataDir:   dir,
		now:       time.Now,
		status:    loginWaiting,
		qr:        &officialQR{T: "t", CK: "c"},
		tokenPath: dir + "/official-token.json",
	}
	out, err := s.poll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	msg, _ := out["message"].(string)
	for _, leak := range []string{"abcdef1234567890", "proxysecret"} {
		if strings.Contains(msg, leak) {
			t.Fatalf("session message leaked %q: %s", leak, msg)
		}
	}
}
