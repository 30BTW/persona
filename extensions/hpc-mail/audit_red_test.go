package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// These tests pin the defects found during the hpc-mail audit on the
// unmodified main line. Each one must fail before the corresponding fix.

func TestAuditAPIKeyRejectsUnicodeFormatAndBiDi(t *testing.T) {
	valid := "hpcm_" + strings.Repeat("a", 20)
	if _, err := validateAPIKey(valid); err != nil {
		t.Fatalf("valid API key rejected: %v", err)
	}
	// U+202E RIGHT-TO-LEFT OVERRIDE and U+061C ARABIC LETTER MARK are
	// Unicode format characters (Cf), not ordinary control bytes.
	for _, bad := range []string{
		"hpcm_" + strings.Repeat("a", 20) + string(rune(0x202e)),
		"hpcm_" + strings.Repeat("a", 20) + string(rune(0x061c)),
	} {
		if _, err := validateAPIKey(bad); err == nil {
			t.Fatalf("API key accepted a Unicode format/BiDi character: %q", bad)
		}
	}
}

func TestAuditStrictArgsRejectDuplicateFoldAndBadUTF8(t *testing.T) {
	type args struct {
		MessageID int64  `json:"message_id"`
		Cursor    string `json:"cursor"`
	}
	cases := []struct {
		name string
		raw  string
	}{
		{"exact duplicate key", `{"message_id":1,"message_id":2}`},
		{"fold duplicate key", `{"message_id":1,"message_ID":2}`},
		{"invalid utf8 string", "{\"cursor\":\"" + string([]byte{0xff}) + "\"}"},
		{"trailing token", `{"message_id":1} {"message_id":2}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var in args
			err := decodeStrictArgs(json.RawMessage(tc.raw), &in)
			if err == nil {
				t.Fatalf("decodeStrictArgs accepted %s; message_id=%d cursor=%q", tc.raw, in.MessageID, in.Cursor)
			}
		})
	}
}

func auditInitParams(t *testing.T, dataDir, cfg, key string) *ext.Init {
	t.Helper()
	return &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(cfg),
			Secrets: map[string]string{"api_key": key},
			Extension: &wire.ExtensionInfo{
				ID:      "hpc-mail",
				Version: "0.1.0",
				DataDir: dataDir,
			},
		},
	}
}

func TestAuditInitRejectsDuplicateAndCaseVariantConfig(t *testing.T) {
	cases := map[string]string{
		"duplicate base_url": `{"base_url":"https://a.example","base_url":"https://b.example"}`,
		"case variant key":   `{"BASE_URL":"https://a.example"}`,
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			a := newApp(true, nil)
			if _, err := a.init(nil, auditInitParams(t, t.TempDir(), cfg, ""), nil); err == nil {
				t.Fatalf("init accepted invalid config %s", cfg)
			}
		})
	}
	// Empty and null config stay compatible.
	for _, cfg := range []string{``, `null`, `{}`} {
		a := newApp(true, nil)
		if _, err := a.init(nil, auditInitParams(t, t.TempDir(), cfg, ""), nil); err != nil {
			t.Fatalf("init rejected compatible config %q: %v", cfg, err)
		}
	}
}

func TestAuditRedactionCoversUserinfoBasicAndAssignments(t *testing.T) {
	raw := "fetch https://alice:supersecretpw@mail.example/api and " +
		"Authorization: Basic dXNlcjpwYXNz and token=tok_abcdef123456 password=hunter2"
	out := redactSecrets(raw)
	for _, leak := range []string{"supersecretpw", "dXNlcjpwYXNz", "tok_abcdef123456", "hunter2"} {
		if strings.Contains(out, leak) {
			t.Fatalf("redaction left %q in %q", leak, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("expected redaction marker in %q", out)
	}
}

type auditRoundTripper func(*http.Request) (*http.Response, error)

func (f auditRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type auditBody struct {
	data   []byte
	closed bool
}

func (b *auditBody) Read(p []byte) (int, error) {
	if len(b.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, b.data)
	b.data = b.data[n:]
	return n, nil
}

func (b *auditBody) Close() error { b.closed = true; return nil }

func TestAuditDoErrorPreservesCanceledChainAndClosesBody(t *testing.T) {
	key := "hpcm_audit_cancel_chain_0001"

	t.Run("canceled chain", func(t *testing.T) {
		rt := auditRoundTripper(func(*http.Request) (*http.Response, error) {
			return nil, context.Canceled
		})
		c := newHPCClient("https://mail.example", key, &http.Client{Transport: rt})
		_, _, err := c.getJSON(context.Background(), "/me", nil, "", &struct{}{})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("context.Canceled chain lost: %v", err)
		}
	})

	t.Run("response body closed on transport error", func(t *testing.T) {
		body := &auditBody{data: []byte(`{}`)}
		// net/http discards a RoundTripper response paired with an error before
		// it returns to the caller; the nil-safe closer still has to handle the
		// non-nil response Do can hand back on a redirect-check failure.
		closeResponseBody(&http.Response{StatusCode: 500, Body: body})
		if !body.closed {
			t.Fatal("closeResponseBody did not close the response body")
		}
		closeResponseBody(nil)
	})
}

func TestAuditAttachmentEmptyAnd204FailClosed(t *testing.T) {
	key := "hpcm_audit_empty_attachment_0001"
	for _, status := range []int{http.StatusNoContent, http.StatusOK} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				if status == http.StatusOK {
					_, _ = w.Write([]byte{})
				}
			}))
			defer srv.Close()
			c := newHPCClient(srv.URL, key, srv.Client())
			dest := filepath.Join(t.TempDir(), "att.bin")
			n, _, _, err := c.downloadAttachmentGuarded(context.Background(), 7, 9, dest, 1024, nil)
			if err == nil {
				t.Fatalf("empty attachment accepted (n=%d)", n)
			}
			if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
				t.Fatalf("destination file must not be created for empty/204 body, stat=%v", statErr)
			}
		})
	}
}

func TestAuditStateFileSymlinkAndDirSymlinkRejected(t *testing.T) {
	t.Run("state.json symlink", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "elsewhere.json")
		if err := os.WriteFile(target, []byte(`{"version":1,"scopes":{}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, "state.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := openStateStore(dir); err == nil {
			t.Fatal("openStateStore followed a symlinked state.json")
		}
	})

	t.Run("data directory symlink", func(t *testing.T) {
		real := t.TempDir()
		link := filepath.Join(t.TempDir(), "data-link")
		if err := os.Symlink(real, link); err != nil {
			t.Fatal(err)
		}
		if _, err := openStateStore(link); err == nil {
			t.Fatal("openStateStore accepted a symlinked data directory")
		}
	})
}

func TestAuditReadRejectsNullObjectAndEmptyAnd204(t *testing.T) {
	key := "hpcm_audit_null_read_0001"
	reply := func(status int, body string) auditRoundTripper {
		return func(*http.Request) (*http.Response, error) {
			h := make(http.Header)
			h.Set("Content-Type", "application/json")
			return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: &http.Request{}}, nil
		}
	}
	t.Run("null object rejected", func(t *testing.T) {
		c := newHPCClient("https://mail.example", key, &http.Client{Transport: reply(200, `{"data":null}`)})
		var env apiEnvelope[meData]
		_, _, err := c.getJSON(context.Background(), "/me", nil, "", &env)
		if !errors.Is(err, errNullData) {
			t.Fatalf("want errNullData, got %v", err)
		}
	})
	t.Run("null collection accepted as empty", func(t *testing.T) {
		c := newHPCClient("https://mail.example", key, &http.Client{Transport: reply(200, `{"data":null}`)})
		var env apiEnvelope[[]mailbox]
		_, _, err := c.getJSON(context.Background(), "/mailboxes", nil, "", &env)
		if err != nil {
			t.Fatalf("null slice data must be accepted as empty: %v", err)
		}
		if len(env.Data) != 0 {
			t.Fatalf("want empty slice, got %#v", env.Data)
		}
	})
	t.Run("empty body rejected", func(t *testing.T) {
		c := newHPCClient("https://mail.example", key, &http.Client{Transport: reply(200, "   ")})
		var env apiEnvelope[meData]
		_, _, err := c.getJSON(context.Background(), "/me", nil, "", &env)
		if !errors.Is(err, errEmptyResponse) {
			t.Fatalf("want errEmptyResponse, got %v", err)
		}
	})
	t.Run("204 rejected", func(t *testing.T) {
		c := newHPCClient("https://mail.example", key, &http.Client{Transport: reply(204, "")})
		var env apiEnvelope[meData]
		_, _, err := c.getJSON(context.Background(), "/me", nil, "", &env)
		if !errors.Is(err, errNoContent) {
			t.Fatalf("want errNoContent, got %v", err)
		}
	})
}

// P0: the wrapped error chain must survive while Error() never renders the
// raw transport error (which can contain the API key or URL userinfo).
func TestRound2RedactedErrorKeepsChainAndHidesRaw(t *testing.T) {
	secretKey := "hpcm_round2_leak_key_0001"
	rawURL := "https://alice:hunter2@mail.example/v1/me?token=" + secretKey
	rt := auditRoundTripper(func(*http.Request) (*http.Response, error) {
		return nil, &url.Error{Op: "Get", URL: rawURL, Err: context.Canceled}
	})
	c := newHPCClient("https://mail.example", secretKey, &http.Client{Transport: rt})

	_, _, err := c.getJSON(context.Background(), "/me", nil, "", &struct{}{})
	if err == nil {
		t.Fatal("expected transport error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("context.Canceled chain was lost: %v", err)
	}
	rendered := err.Error()
	for _, leak := range []string{secretKey, "hunter2", "alice:hunter2", "token=" + secretKey} {
		if strings.Contains(rendered, leak) {
			t.Fatalf("error text leaked %q: %q", leak, rendered)
		}
	}
}

// P1: a failed re-initialization must drop old credentials/state/generation
// and close the previous client's idle connections.
func TestRound2InitFailureResetsOldState(t *testing.T) {
	validCfg := `{"base_url":"https://mail.example","allowed_addresses":["alice@example.org"]}`
	validKey := "hpcm_round2_init_reset_0001"

	cases := map[string]func(t *testing.T) *extInitInput{
		"invalid config": func(t *testing.T) *extInitInput {
			return &extInitInput{
				dir: t.TempDir(),
				cfg: `{"base_url":"https://a.example","base_url":"https://b.example"}`,
				key: validKey,
			}
		},
		"invalid key": func(t *testing.T) *extInitInput {
			return &extInitInput{dir: t.TempDir(), cfg: validCfg, key: "not-a-valid-key"}
		},
		"symlink data dir": func(t *testing.T) *extInitInput {
			real := t.TempDir()
			link := filepath.Join(t.TempDir(), "data-link")
			if err := os.Symlink(real, link); err != nil {
				t.Fatal(err)
			}
			return &extInitInput{dir: link, cfg: validCfg, key: validKey}
		},
	}

	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			input := build(t)
			rt := &auditCloseTransport{}
			a := newApp(true, &http.Client{Transport: rt})

			if _, err := a.init(nil, auditInitParams(t, t.TempDir(), validCfg, validKey), nil); err != nil {
				t.Fatalf("first init failed: %v", err)
			}
			oldEpoch := a.snapshot().authEpoch
			closeBefore := rt.closes.Load()

			if _, err := a.init(nil, auditInitParams(t, input.dir, input.cfg, input.key), nil); err == nil {
				t.Fatal("expected the second init to fail")
			}

			snap := a.snapshot()
			if snap.client != nil {
				t.Fatal("client must be cleared after failed init")
			}
			if snap.scopeFP != "" {
				t.Fatalf("scopeFP must be cleared, got %q", snap.scopeFP)
			}
			if a.currentAuthEpoch() == oldEpoch {
				t.Fatal("auth epoch must be bumped after failed init")
			}
			if _, err := a.requireEpochSnapshot(oldEpoch); err == nil {
				t.Fatal("old generation must be rejected after failed init")
			}
			if got := rt.closes.Load(); got <= closeBefore {
				t.Fatalf("previous client idle connections not closed: before=%d after=%d", closeBefore, got)
			}
		})
	}
}

// P1: redaction boundaries for repeated scheme spaces, quoted JSON keys/values
// and query parameter separators.
func TestRound2RedactionBoundaries(t *testing.T) {
	cases := []struct {
		name  string
		in    string
		leaks []string
		keep  string
	}{
		{
			name:  "multiple spaces before basic credential",
			in:    "Authorization: Basic  dXNlcjpwYXNz",
			leaks: []string{"dXNlcjpwYXNz"},
		},
		{
			name:  "quoted json keys and values",
			in:    `{"api_key": "rawkey123456", "password": "hunter2", "authorization": "Basic dXNlcjpwYXNz"}`,
			leaks: []string{"rawkey123456", "hunter2", "dXNlcjpwYXNz"},
		},
		{
			name:  "ampersand stops query value",
			in:    "token=secretvalue123&foo=bar",
			leaks: []string{"secretvalue123"},
			keep:  "foo=bar",
		},
		{
			name:  "closing brace stops json value",
			in:    `{"password":"hunter2"}`,
			leaks: []string{"hunter2"},
			keep:  `"password"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := redactSecrets(tc.in)
			for _, leak := range tc.leaks {
				if strings.Contains(out, leak) {
					t.Fatalf("leaked %q in %q", leak, out)
				}
			}
			if tc.keep != "" && !strings.Contains(out, tc.keep) {
				t.Fatalf("expected non-secret text %q to survive in %q", tc.keep, out)
			}
		})
	}
}

type extInitInput struct {
	dir string
	cfg string
	key string
}
