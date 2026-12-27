package codextakeover

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"pgregory.net/rapid"
)

func TestHomeArgvAndHasLeadingEnvArg(t *testing.T) {
	// Flag word with '=' must end the leading env block so a later CODEX_HOME= is NOT treated as env.
	argv := []string{"--model=o3", "CODEX_HOME=/other", "codex"}
	got := HomeArgv(argv, "/src/.codex", "/def/.codex")
	want := []string{"CODEX_HOME=/src/.codex", "--model=o3", "CODEX_HOME=/other", "codex"}
	if !slices.Equal(got, want) {
		t.Fatalf("HomeArgv(flag before CODEX_HOME) = %q, want %q", got, want)
	}

	// Executable path containing '=' must end the leading env block.
	pathArgv := []string{"/opt/a=b/codex", "CODEX_HOME=/other"}
	if HasLeadingEnvArg(pathArgv, "CODEX_HOME") {
		t.Fatal("HasLeadingEnvArg matched CODEX_HOME after command path containing '='")
	}
	if HasLeadingEnvArg([]string{"=bad", "CODEX_HOME=/other"}, "CODEX_HOME") {
		t.Fatal("HasLeadingEnvArg matched CODEX_HOME after empty-name assignment '=bad'")
	}
	gotPath := HomeArgv(pathArgv, "/src/.codex", "/def/.codex")
	if len(gotPath) != 3 || gotPath[0] != "CODEX_HOME=/src/.codex" {
		t.Fatalf("HomeArgv(path with =) = %q, want prepended CODEX_HOME", gotPath)
	}

	// Trailing slash / uncleaned home paths that clean to the same directory must not prepend.
	plain := []string{"codex"}
	if gotSame := HomeArgv(plain, "/home/u/.codex/", "/home/u/.codex"); !slices.Equal(gotSame, plain) {
		t.Fatalf("HomeArgv(same cleaned path) = %q, want unchanged %q", gotSame, plain)
	}

	// Real leading env assignment before command must still be recognized.
	withEnv := []string{"FOO=bar", "CODEX_HOME=/custom", "codex"}
	if !HasLeadingEnvArg(withEnv, "CODEX_HOME") {
		t.Fatal("HasLeadingEnvArg missed valid leading CODEX_HOME")
	}
	if gotEnv := HomeArgv(withEnv, "/src/.codex", "/def/.codex"); !slices.Equal(gotEnv, withEnv) {
		t.Fatalf("HomeArgv(existing leading CODEX_HOME) = %q, want unchanged", gotEnv)
	}
}

func TestComposerQuitReadyTrailingBlankRows(t *testing.T) {
	// Fixed-height terminal captures often pad trailing blank/whitespace rows below the footer.
	padded := "› Ask Codex to do anything\r\n  GPT-6.1 Sol max · Context 99% left · 475K window\r\n  ← for agents · ? for shortcuts\r\n   \r\n  \r\n"
	if !ComposerQuitReady(padded) {
		t.Fatal("ComposerQuitReady(padded trailing blank rows) = false, want true")
	}
	paddedDraft := "› Keep this draft\r\n  GPT-6.1 Sol max · Context 99% left · 475K window\r\n  ← for agents · ? for shortcuts\r\n   \r\n"
	if ComposerQuitReady(paddedDraft) {
		t.Fatal("ComposerQuitReady(padded real draft) = true, want false")
	}
}

func TestContinuationStripsLeadingUTF8BOM(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	bomLine := "\xef\xbb\xbf" + `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":"first turn after BOM"}]}}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"a1","content":[{"type":"text","text":"assistant reply"}]}}}` + "\n"
	if err := os.WriteFile(path, []byte(bomLine), 0o600); err != nil {
		t.Fatal(err)
	}
	msgs, err := Continuation(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || msgs[0].Role != "user" || msgs[0].Text != "first turn after BOM" {
		t.Fatalf("Continuation(BOM) = %+v, want 2 messages starting with 'first turn after BOM'", msgs)
	}
}

func TestCorrelateWritersDeduplicatesDuplicatePIDs(t *testing.T) {
	procs := []codexdiscovery.Process{
		{PID: 42},
		{PID: 42},
	}
	openRollouts := map[int][]string{
		42: {"/home/.codex/sessions/rollout-t1.jsonl"},
	}
	writers, blocked := CorrelateWriters(
		procs,
		openRollouts,
		"/home/.codex",
		"t1",
		func(p, root string) bool { return strings.HasPrefix(p, root) },
		func(home, p string) string { return "t1" },
		func(pid int) string { return "start-42" },
	)
	if blocked != "" || len(writers) != 1 || writers[0].PID() != 42 {
		t.Fatalf("CorrelateWriters(dup PID) = (%+v, %q), want 1 writer (PID 42) and empty blocked", writers, blocked)
	}

	// Even after a duplicate non-endpoint entry, an app-server endpoint on the same PID must still block.
	procsEndpoint := []codexdiscovery.Process{
		{PID: 42},
		{PID: 42, Endpoint: "ws://127.0.0.1:9999"},
	}
	if _, blocked := CorrelateWriters(
		procsEndpoint,
		openRollouts,
		"/home/.codex",
		"t1",
		func(p, root string) bool { return strings.HasPrefix(p, root) },
		func(home, p string) string { return "t1" },
		func(pid int) string { return "start-42" },
	); blocked != BlockedUnsupported {
		t.Fatalf("CorrelateWriters(dup PID with endpoint) blocked = %q, want %q", blocked, BlockedUnsupported)
	}
}

func TestRapidCodextakeoverArgvAndCRLFInvariance(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nEnv := rapid.IntRange(0, 3).Draw(rt, "nEnv")
		var argv []string
		for range nEnv {
			k := rapid.SampledFrom([]string{"FOO", "BAR_1", "_Z"}).Draw(rt, "k")
			argv = append(argv, k+"=val")
		}
		cmd := rapid.SampledFrom([]string{"codex", "--model=o3", "/opt/a=b/codex", "=bad"}).Draw(rt, "cmd")
		argv = append(argv, cmd, "CODEX_HOME=/after")
		if HasLeadingEnvArg(argv, "CODEX_HOME") {
			rt.Fatalf("HasLeadingEnvArg(%q, CODEX_HOME) = true after non-env %q", argv, cmd)
		}
		got := HomeArgv(argv, "/src/.codex", "/def/.codex")
		if len(got) != len(argv)+1 || got[0] != "CODEX_HOME=/src/.codex" {
			rt.Fatalf("HomeArgv(%q) = %q, want prepended CODEX_HOME", argv, got)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		draft := rapid.SampledFrom([]string{"", "Ask Codex to do anything", "Keep my unsent draft"}).Draw(rt, "draft")
		base := "› " + draft + "\n  GPT-6.1 Sol max · Context 99% left · 475K window\n  ← for agents · ? for shortcuts\n"
		pad := strings.Repeat("   \n", rapid.IntRange(0, 3).Draw(rt, "pad"))
		padded := base + pad
		if rapid.Bool().Draw(rt, "crlf") {
			padded = strings.ReplaceAll(padded, "\n", "\r\n")
		}
		if ComposerQuitReady(base) != ComposerQuitReady(padded) {
			rt.Fatalf("ComposerQuitReady base (%v) != padded (%v) for %q", ComposerQuitReady(base), ComposerQuitReady(padded), draft)
		}
	})
}
