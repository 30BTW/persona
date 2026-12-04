package node

import (
	"context"
	"os"
	"strings"
)

// A T3 thread on a Claude provider runs Claude Code through its SDK: its conversation is an ordinary Claude transcript on
// this machine, which T3 Code writes as the thread runs (entrypoint "t3-code"). The node lists each Claude transcript
// here that no agent runs as a session not running, so the thread was listed twice: as the thread, and as that
// transcript, "Not running". A message to the second was a Claude session for the machine's engine to take over, which
// the bridge cannot (no caps.resume), and it was refused. A thread's row now names its transcript (runtime.sessions'
// transcript, runtimetranscript.go), as Paseo's rows do: the node lists the conversation once, as the thread, and serves
// its content from the transcript as for an agent in a terminal; a message to the transcript goes to the thread
// (takeOverInRuntime).
//
// T3 Code's MCP tools and its command line do not say which Claude session a thread runs. T3 Code keeps it in its state
// database (statev2.sqlite, beside server-runtime.json): each provider thread of an app thread, with its driver, the
// native session it runs (nativeThreadRef.nativeId: the Claude session id, for the claudeAgent driver) and the last run
// ordinal it ran. The bridge reads it read-only with the system sqlite3, as the node reads the Codex App's and Cindy's
// databases. A thread's conversation is its provider thread with the latest run; a thread whose latest one is not
// Claude's (its provider changed since) names none. A database the bridge cannot read (no sqlite3, another schema, a
// server that keeps none) names none: the thread is listed as before. Only ids Claude itself uses are named (validID).
//
// The database is read again only when a thread's latest run or status changed since the last read: a thread's provider
// thread changes only as a run starts (its provider may change with it), and its native session is known once that run
// is under way.

// t3codeStateDB is the server's state database, beside its runtime state.
const t3codeStateDB = "statev2.sqlite"

// t3codeClaudeDriver is T3 Code's driver of Claude Code: its provider instances of Claude, default and custom, run it.
const t3codeClaudeDriver = "claudeAgent"

// t3codeClaudeQuery is the latest provider thread of each app thread: its driver and the native session it runs. For the
// bare columns of a group, SQLite gives the row with the largest last_run_ordinal in it.
const t3codeClaudeQuery = `SELECT thread_id AS threadId, driver, ` +
	`COALESCE(json_extract(payload_json, '$.nativeThreadRef.nativeId'), '') AS nativeId, ` +
	`MAX(COALESCE(last_run_ordinal, 0)) AS lastRun ` +
	`FROM orchestration_v2_projection_provider_threads WHERE thread_id IS NOT NULL GROUP BY thread_id`

// t3codeClaudeRead is what the bridge read from the state database last: thread → Claude session, the latest runs and
// statuses of the threads it was read for (key: a list where none changed uses it again), and the last read's failure,
// logged once.
type t3codeClaudeRead struct {
	key      string
	sessions map[string]string
	failed   string
}

// claudeSessions is the Claude session each of threads runs, by thread id; nil when none is known. Read from the state
// database only when a thread's latest run or status changed since the last read; which threads are Claude's is the
// database's to say (their driver), not the provider instance's name. A failed read keeps what was read before, and is
// tried again on the next change.
func (b *t3codeBridge) claudeSessions(ctx context.Context, threads []t3codeThreadListed) map[string]string {
	if b.stateDB == "" {
		return nil
	}
	if len(threads) == 0 {
		return nil
	}
	var key strings.Builder
	for _, th := range threads {
		key.WriteString(th.ThreadID + "\x1f" + th.LatestRunID + "\x1f" + th.Status + "\n")
	}
	k := key.String()
	if k == b.claude.key {
		return b.claude.sessions
	}
	b.claude.key = k
	m, err := t3codeClaudeSessions(ctx, b.stateDB)
	if err != nil {
		if msg := err.Error(); msg != b.claude.failed {
			b.claude.failed = msg
			b.logf("t3code bridge: reading which Claude session each thread runs: %v", err)
		}
		return b.claude.sessions
	}
	b.claude.sessions, b.claude.failed = m, ""
	return m
}

// t3codeClaudeSessions reads the Claude session each app thread runs from T3 Code's state database db: thread → session,
// for the threads whose latest provider thread is Claude's and names a session Claude uses.
func t3codeClaudeSessions(ctx context.Context, db string) (map[string]string, error) {
	if _, err := os.Stat(db); err != nil {
		return nil, err
	}
	var rows []struct {
		ThreadID string `json:"threadId"`
		Driver   string `json:"driver"`
		NativeID string `json:"nativeId"`
	}
	if err := querySQLite(ctx, db, t3codeClaudeQuery, &rows); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		if r.Driver == t3codeClaudeDriver && r.ThreadID != "" && validID(r.NativeID) {
			out[r.ThreadID] = r.NativeID
		}
	}
	return out, nil
}
